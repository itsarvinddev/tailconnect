//go:build linux

package sessionenv

import (
	"context"
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// Console describes the process owner's active graphical session on seat0.
// Locked is logind's LockedHint, which is supplied by the session manager.
// It says nothing about whether that desktop permits lock screen capture.
type Console struct {
	SessionID string
	Type      string
	Locked    bool
}

const (
	logindService = "org.freedesktop.login1"
	seat0Path     = "/org/freedesktop/login1/seat/seat0"
	sessionPrefix = "/org/freedesktop/login1/session/"
	properties    = "org.freedesktop.DBus.Properties."
)

var errNoConsole = errors.New("no verified local graphical console")

// ConsoleReader reuses only the bus connection. Every Read obtains fresh
// session and lock information. Callers serialize Read and Close.
type ConsoleReader struct {
	bus *dbus.Conn
}

func (r *ConsoleReader) Close() {
	if r.bus != nil {
		_ = r.bus.Close()
		r.bus = nil
	}
}

// Read takes a read-only snapshot. An error means the console is unknown.
func (r *ConsoleReader) Read(ctx context.Context) (Console, error) {
	uid := os.Getuid()
	if uid == 0 || uid != os.Geteuid() {
		return Console{}, errNoConsole
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if r.bus == nil || !r.bus.Connected() {
		r.Close()
		// Neither an environment-supplied bus nor XDG_SESSION_ID identifies
		// the physical console. Bound the initial handshake independently
		// of the lifetime of the connection.
		socket, err := (&net.Dialer{}).DialContext(ctx, "unix", "/run/dbus/system_bus_socket")
		if err != nil {
			return Console{}, err
		}
		stop := context.AfterFunc(ctx, func() { _ = socket.Close() })
		bus, err := dbus.ConnectUnix(socket.(*net.UnixConn), dbus.WithAuth(dbus.AuthExternal(strconv.Itoa(uid))))
		stop()
		if err != nil {
			_ = socket.Close()
			return Console{}, err
		}
		r.bus = bus
	}
	bus := r.bus
	// "auto" is resolved by logind from the caller's credentials. This also
	// covers desktop apps started by the user manager outside a session scope.
	get := func(path dbus.ObjectPath, iface, name string, dest *dbus.Variant) error {
		return bus.Object(logindService, path).
			CallWithContext(ctx, properties+"Get", 0, logindService+"."+iface, name).Store(dest)
	}
	var caller, active dbus.Variant
	if err := get(sessionPrefix+"auto", "Session", "Id", &caller); err != nil {
		return Console{}, err
	}
	if err := get(seat0Path, "Seat", "ActiveSession", &active); err != nil {
		return Console{}, err
	}
	return readConsole(uint32(uid), caller, active, func(path dbus.ObjectPath) (map[string]dbus.Variant, error) {
		// Call.Store on a map reconstructs variants from Go slices, losing
		// the D-Bus signatures of the User and Seat tuples.
		call := bus.Object(logindService, path).CallWithContext(ctx, properties+"GetAll", 0, logindService+".Session")
		if call.Err != nil {
			return nil, call.Err
		}
		if len(call.Body) != 1 || ctx.Err() != nil {
			return nil, errNoConsole
		}
		props, ok := call.Body[0].(map[string]dbus.Variant)
		if !ok {
			return nil, errNoConsole
		}
		return props, nil
	})
}

type logindRef struct {
	ID   string
	Path dbus.ObjectPath
}

type logindUser struct {
	UID  uint32
	Path dbus.ObjectPath
}

func readConsole(uid uint32, caller, active dbus.Variant, read func(dbus.ObjectPath) (map[string]dbus.Variant, error)) (Console, error) {
	var session logindRef
	if active.Signature().String() != "(so)" || active.Store(&session) != nil ||
		session.ID == "" || session.ID != caller.Value() || !session.Path.IsValid() ||
		!strings.HasPrefix(string(session.Path), sessionPrefix) {
		return Console{}, errNoConsole
	}
	props, err := read(session.Path)
	if err != nil {
		return Console{}, err
	}
	// Check both halves of the seat/session link in case the foreground
	// user changed between queries. Missing boolean properties must fail.
	var user logindUser
	var seat logindRef
	kind, _ := props["Type"].Value().(string)
	locked, known := props["LockedHint"].Value().(bool)
	if props["User"].Signature().String() != "(uo)" || props["User"].Store(&user) != nil ||
		user.UID != uid || string(user.Path) != "/org/freedesktop/login1/user/_"+strconv.FormatUint(uint64(uid), 10) {
		return Console{}, errNoConsole
	}
	if props["Seat"].Signature().String() != "(so)" || props["Seat"].Store(&seat) != nil ||
		seat.ID != "seat0" || seat.Path != seat0Path {
		return Console{}, errNoConsole
	}
	// Older systemd releases lack CanLock. Respect an explicit refusal.
	if canLock, exists := props["CanLock"]; exists && canLock.Value() != true {
		return Console{}, errNoConsole
	}
	if !known || props["Id"].Value() != session.ID ||
		props["Class"].Value() != "user" || props["Remote"].Value() != false ||
		props["Active"].Value() != true || props["State"].Value() != "active" ||
		(kind != "wayland" && kind != "x11") {
		return Console{}, errNoConsole
	}
	return Console{SessionID: session.ID, Type: kind, Locked: locked}, nil
}
