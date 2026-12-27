//go:build linux

package main

import (
	"bytes"
	_ "embed"
	"image/png"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"

	"github.com/itsarvinddev/tailconnect/internal/appname"
	"github.com/itsarvinddev/tailconnect/internal/config"
)

//go:embed build/icons/tailconnect-256.png
var trayIconPNG []byte

const (
	trayItemPath     = dbus.ObjectPath("/StatusNotifierItem")
	trayMenuPath     = dbus.ObjectPath("/MenuBar")
	trayItemIface    = "org.kde.StatusNotifierItem"
	trayMenuIface    = "com.canonical.dbusmenu"
	trayWatcherName  = "org.kde.StatusNotifierWatcher"
	trayWatcherPath  = dbus.ObjectPath("/StatusNotifierWatcher")
	trayIconEdge     = 64
	trayMenuOpenID   = int32(1)
	trayMenuQuitID   = int32(3)
	trayMenuRevision = uint32(1)
)

type trayPixmap struct {
	Width  int32
	Height int32
	Data   []byte
}

type trayToolTip struct {
	IconName string
	Icon     []trayPixmap
	Title    string
	Body     string
}

type trayMenuNode struct {
	ID         int32
	Properties map[string]dbus.Variant
	Children   []dbus.Variant
}

type trayMenuEvent struct {
	ID        int32
	EventID   string
	Data      dbus.Variant
	Timestamp uint32
}

type trayMenuProperties struct {
	ID         int32
	Properties map[string]dbus.Variant
}

type linuxTray struct {
	conn   *dbus.Conn
	open   func()
	quit   func()
	closer sync.Once
}

func trayIconPixmaps(encoded []byte, edge int) []trayPixmap {
	src, err := png.Decode(bytes.NewReader(encoded))
	if err != nil {
		return nil
	}
	bounds := src.Bounds()
	if bounds.Dx() < edge || bounds.Dy() < edge {
		return nil
	}
	stepX, stepY := bounds.Dx()/edge, bounds.Dy()/edge
	data := make([]byte, 0, edge*edge*4)
	for y := range edge {
		for x := range edge {
			var r, g, b, a, n uint32
			for sy := range stepY {
				for sx := range stepX {
					pr, pg, pb, pa := src.At(bounds.Min.X+x*stepX+sx, bounds.Min.Y+y*stepY+sy).RGBA()
					r, g, b, a, n = r+pr, g+pg, b+pb, a+pa, n+1
				}
			}
			if a == 0 {
				data = append(data, 0, 0, 0, 0)
				continue
			}
			// StatusNotifierItem pixmaps are ARGB32 in network byte order with straight alpha, while Go's image colours are premultiplied.
			data = append(data, byte(a/n>>8), byte((r*0xff+a/2)/a), byte((g*0xff+a/2)/a), byte((b*0xff+a/2)/a))
		}
	}
	return []trayPixmap{{Width: int32(edge), Height: int32(edge), Data: data}}
}

func trayMenuLayout() trayMenuNode {
	item := func(id int32, props map[string]dbus.Variant) dbus.Variant {
		return dbus.MakeVariant(trayMenuNode{ID: id, Properties: props, Children: []dbus.Variant{}})
	}
	label := func(text string) map[string]dbus.Variant {
		return map[string]dbus.Variant{
			"label":   dbus.MakeVariant(text),
			"enabled": dbus.MakeVariant(true),
			"visible": dbus.MakeVariant(true),
		}
	}
	return trayMenuNode{
		ID:         0,
		Properties: map[string]dbus.Variant{"children-display": dbus.MakeVariant("submenu")},
		Children: []dbus.Variant{
			item(trayMenuOpenID, label("Open TailConnect")),
			item(2, map[string]dbus.Variant{"type": dbus.MakeVariant("separator")}),
			item(trayMenuQuitID, label("Quit TailConnect")),
		},
	}
}

func (t *linuxTray) menuAction(id int32, event string) {
	if event != "clicked" {
		return
	}
	switch id {
	case trayMenuOpenID:
		go t.open()
	case trayMenuQuitID:
		go t.quit()
	}
}

func (t *linuxTray) Activate(_, _ int32) *dbus.Error {
	go t.open()
	return nil
}

func (t *linuxTray) SecondaryActivate(_, _ int32) *dbus.Error {
	go t.open()
	return nil
}

func (t *linuxTray) ContextMenu(_, _ int32) *dbus.Error { return nil }

func (t *linuxTray) Scroll(_ int32, _ string) *dbus.Error { return nil }

type linuxTrayMenu struct{ tray *linuxTray }

func (m linuxTrayMenu) GetLayout(_ int32, _ int32, _ []string) (uint32, trayMenuNode, *dbus.Error) {
	return trayMenuRevision, trayMenuLayout(), nil
}

func (m linuxTrayMenu) GetGroupProperties(ids []int32, _ []string) ([]trayMenuProperties, *dbus.Error) {
	wanted := make(map[int32]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	root := trayMenuLayout()
	out := []trayMenuProperties{}
	if len(ids) == 0 || wanted[root.ID] {
		out = append(out, trayMenuProperties{root.ID, root.Properties})
	}
	for _, child := range root.Children {
		node := child.Value().(trayMenuNode)
		if len(ids) == 0 || wanted[node.ID] {
			out = append(out, trayMenuProperties{node.ID, node.Properties})
		}
	}
	return out, nil
}

func (m linuxTrayMenu) GetProperty(id int32, name string) (dbus.Variant, *dbus.Error) {
	root := trayMenuLayout()
	nodes := []trayMenuNode{root}
	for _, child := range root.Children {
		nodes = append(nodes, child.Value().(trayMenuNode))
	}
	for _, node := range nodes {
		if node.ID == id {
			if value, ok := node.Properties[name]; ok {
				return value, nil
			}
		}
	}
	return dbus.Variant{}, dbus.MakeFailedError(os.ErrNotExist)
}

func (m linuxTrayMenu) Event(id int32, event string, _ dbus.Variant, _ uint32) *dbus.Error {
	m.tray.menuAction(id, event)
	return nil
}

func (m linuxTrayMenu) EventGroup(events []trayMenuEvent) ([]int32, *dbus.Error) {
	for _, event := range events {
		m.tray.menuAction(event.ID, event.EventID)
	}
	return []int32{}, nil
}

func (m linuxTrayMenu) AboutToShow(_ int32) (bool, *dbus.Error) { return false, nil }

func (m linuxTrayMenu) AboutToShowGroup(_ []int32) ([]int32, []int32, *dbus.Error) {
	return []int32{}, []int32{}, nil
}

func trayItemProperties(icon []trayPixmap) map[string]*prop.Prop {
	constant := func(value any) *prop.Prop {
		return &prop.Prop{Value: value, Emit: prop.EmitConst}
	}
	none := []trayPixmap{}
	if icon == nil {
		icon = none
	}
	return map[string]*prop.Prop{
		"Category":            constant("ApplicationStatus"),
		"Id":                  constant("tailconnect"),
		"Title":               constant("TailConnect"),
		"Status":              constant("Active"),
		"WindowId":            constant(uint32(0)),
		"IconName":            constant(appname.DesktopID()),
		"IconPixmap":          constant(icon),
		"IconThemePath":       constant(""),
		"OverlayIconName":     constant(""),
		"OverlayIconPixmap":   constant(none),
		"AttentionIconName":   constant(""),
		"AttentionIconPixmap": constant(none),
		"AttentionMovieName":  constant(""),
		"ToolTip":             constant(trayToolTip{Icon: none, Title: "TailConnect", Body: "TailConnect is running on this computer."}),
		"ItemIsMenu":          constant(false),
		"Menu":                constant(trayMenuPath),
	}
}

func startTray(logger *slog.Logger, open, quit func()) func() {
	if strings.TrimSpace(os.Getenv("TAILCONNECT_NO_TRAY")) == "1" {
		return func() {}
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		logger.Info("tray item unavailable", "reason", err)
		return func() {}
	}
	tray := &linuxTray{conn: conn, open: open, quit: quit}
	stop := func() { tray.closer.Do(func() { _ = conn.Close() }) }

	properties, err := prop.Export(conn, trayItemPath, prop.Map{trayItemIface: trayItemProperties(trayIconPixmaps(trayIconPNG, trayIconEdge))})
	if err == nil {
		err = conn.Export(tray, trayItemPath, trayItemIface)
	}
	var menuProperties *prop.Properties
	if err == nil {
		menuProperties, err = prop.Export(conn, trayMenuPath, prop.Map{trayMenuIface: {
			"Version":       {Value: uint32(3), Emit: prop.EmitConst},
			"TextDirection": {Value: "ltr", Emit: prop.EmitConst},
			"Status":        {Value: "normal", Emit: prop.EmitConst},
			"IconThemePath": {Value: []string{}, Emit: prop.EmitConst},
		}})
	}
	if err == nil {
		err = conn.Export(linuxTrayMenu{tray}, trayMenuPath, trayMenuIface)
	}
	if err == nil {
		err = conn.Export(introspect.NewIntrospectable(&introspect.Node{
			Name: string(trayItemPath),
			Interfaces: []introspect.Interface{
				introspect.IntrospectData, prop.IntrospectData,
				{Name: trayItemIface, Methods: introspect.Methods(tray), Properties: properties.Introspection(trayItemIface)},
			},
		}), trayItemPath, "org.freedesktop.DBus.Introspectable")
	}
	if err == nil {
		err = conn.Export(introspect.NewIntrospectable(&introspect.Node{
			Name: string(trayMenuPath),
			Interfaces: []introspect.Interface{
				introspect.IntrospectData, prop.IntrospectData,
				{Name: trayMenuIface, Methods: introspect.Methods(linuxTrayMenu{tray}), Properties: menuProperties.Introspection(trayMenuIface)},
			},
		}), trayMenuPath, "org.freedesktop.DBus.Introspectable")
	}
	name := "org.kde.StatusNotifierItem-" + strconv.Itoa(os.Getpid()) + "-1"
	if err == nil {
		_, err = conn.RequestName(name, dbus.NameFlagDoNotQueue)
	}
	if err != nil {
		logger.Info("tray item unavailable", "reason", err)
		stop()
		return func() {}
	}

	register := func() {
		call := conn.Object(trayWatcherName, trayWatcherPath).Call(trayWatcherName+".RegisterStatusNotifierItem", 0, name)
		if call.Err != nil {
			logger.Info("this desktop shows no tray items", "reason", call.Err)
			return
		}
		logger.Info("tray item registered", "name", name)
	}
	register()

	// A desktop shell that restarts loses its StatusNotifierItem list, so every new D-Bus owner of the watcher name needs the item again.
	signals := make(chan *dbus.Signal, 4)
	conn.Signal(signals)
	_ = conn.AddMatchSignal(
		dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchArg(0, trayWatcherName),
	)
	go func() {
		for signal := range signals {
			if len(signal.Body) == 3 {
				if owner, _ := signal.Body[2].(string); owner != "" {
					register()
				}
			}
		}
	}()
	return stop
}

func closeAppWindows(logger *slog.Logger) {
	profileDir := appWindowProfilePath(config.DataDirOverride(), os.UserConfigDir)
	if profileDir == "" {
		return
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err != nil || !isAppWindowBrowserProcess(string(raw), profileDir) {
			continue
		}
		if err := syscall.Kill(pid, syscall.SIGTERM); err == nil {
			logger.Info("closed the app window", "pid", pid)
		}
	}
}
