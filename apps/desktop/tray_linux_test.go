//go:build linux

package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/godbus/dbus/v5"
)

func TestTrayIconIsStraightAlphaARGB(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 8, 8))
	for y := range 8 {
		for x := range 8 {
			if x < 4 {
				src.SetNRGBA(x, y, color.NRGBA{R: 0x20, G: 0x40, B: 0x80, A: 0x80})
			}
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, src); err != nil {
		t.Fatal(err)
	}
	pixmaps := trayIconPixmaps(encoded.Bytes(), 2)
	if len(pixmaps) != 1 || pixmaps[0].Width != 2 || pixmaps[0].Height != 2 || len(pixmaps[0].Data) != 16 {
		t.Fatalf("pixmaps = %+v", pixmaps)
	}
	if got := pixmaps[0].Data[:8]; !bytes.Equal(got, []byte{0x80, 0x20, 0x40, 0x80, 0, 0, 0, 0}) {
		t.Fatalf("first row = % x, want half-transparent ARGB then a clear pixel", got)
	}
	if trayIconPixmaps([]byte("not a png"), 2) != nil || trayIconPixmaps(encoded.Bytes(), 64) != nil {
		t.Fatal("an unusable icon must fall back to the themed icon name")
	}
	if icon := trayIconPixmaps(trayIconPNG, trayIconEdge); len(icon) != 1 || len(icon[0].Data) != trayIconEdge*trayIconEdge*4 {
		t.Fatal("the bundled icon did not decode")
	}
}

func TestTrayMenuOpensAndQuits(t *testing.T) {
	var wg sync.WaitGroup
	var opened, quit atomic.Int32
	tray := &linuxTray{open: func() { opened.Add(1); wg.Done() }, quit: func() { quit.Add(1); wg.Done() }}
	menu := linuxTrayMenu{tray}

	revision, layout, dbusErr := menu.GetLayout(0, -1, nil)
	if dbusErr != nil || revision != trayMenuRevision || len(layout.Children) != 3 {
		t.Fatalf("layout = %d %+v %v", revision, layout, dbusErr)
	}
	labels := map[int32]string{}
	for _, child := range layout.Children {
		node := child.Value().(trayMenuNode)
		if label, ok := node.Properties["label"]; ok {
			labels[node.ID] = label.Value().(string)
		}
	}
	if labels[trayMenuOpenID] != "Open TailConnect" || labels[trayMenuQuitID] != "Quit TailConnect" {
		t.Fatalf("menu labels = %v", labels)
	}
	if got := dbus.SignatureOf(layout).String(); got != "(ia{sv}av)" {
		t.Fatalf("layout signature = %s", got)
	}
	if got := dbus.SignatureOf(trayToolTip{}).String(); got != "(sa(iiay)ss)" {
		t.Fatalf("tooltip signature = %s", got)
	}

	wg.Add(3)
	_ = menu.Event(trayMenuOpenID, "clicked", dbus.MakeVariant(""), 0)
	_ = menu.Event(trayMenuQuitID, "hovered", dbus.MakeVariant(""), 0)
	_, _ = menu.EventGroup([]trayMenuEvent{{ID: trayMenuQuitID, EventID: "clicked"}})
	_ = tray.Activate(0, 0)
	wg.Wait()
	if opened.Load() != 2 || quit.Load() != 1 {
		t.Fatalf("opened %d times and quit %d times, want 2 and 1", opened.Load(), quit.Load())
	}
	if value, dbusErr := menu.GetProperty(trayMenuQuitID, "label"); dbusErr != nil || value.Value() != "Quit TailConnect" {
		t.Fatalf("GetProperty = %v %v", value, dbusErr)
	}
	if props, _ := menu.GetGroupProperties([]int32{trayMenuOpenID}, nil); len(props) != 1 || props[0].ID != trayMenuOpenID {
		t.Fatalf("GetGroupProperties = %+v", props)
	}
}
