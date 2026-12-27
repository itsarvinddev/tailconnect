//go:build linux

package sessionenv

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func testConsoleProps() map[string]dbus.Variant {
	return map[string]dbus.Variant{
		"Id":         dbus.MakeVariant("4"),
		"User":       dbus.MakeVariant(logindUser{1000, "/org/freedesktop/login1/user/_1000"}),
		"Seat":       dbus.MakeVariant(logindRef{"seat0", seat0Path}),
		"Type":       dbus.MakeVariant("wayland"),
		"Class":      dbus.MakeVariant("user"),
		"Active":     dbus.MakeVariant(true),
		"State":      dbus.MakeVariant("active"),
		"Remote":     dbus.MakeVariant(false),
		"LockedHint": dbus.MakeVariant(false),
	}
}

func testConsole(t *testing.T, props map[string]dbus.Variant) (Console, error) {
	t.Helper()
	seatSession := logindRef{"4", sessionPrefix + "_34"}
	return readConsole(1000, dbus.MakeVariant("4"), dbus.MakeVariant(seatSession), func(path dbus.ObjectPath) (map[string]dbus.Variant, error) {
		if path != seatSession.Path {
			t.Fatalf("incorrect session path %v", path)
		}
		return props, nil
	})
}

func TestConsoleGraphicalSessions(t *testing.T) {
	for _, kind := range []string{"wayland", "x11"} {
		for _, locked := range []bool{false, true} {
			props := testConsoleProps()
			props["Type"] = dbus.MakeVariant(kind)
			props["LockedHint"] = dbus.MakeVariant(locked)
			want := Console{SessionID: "4", Type: kind, Locked: locked}
			if got, err := testConsole(t, props); err != nil || got != want {
				t.Fatalf("got %+v, %v, want %+v", got, err, want)
			}
		}
	}
}

func TestConsoleRejectsMissingOrIneligibleProperties(t *testing.T) {
	for name := range testConsoleProps() {
		props := testConsoleProps()
		delete(props, name)
		if got, err := testConsole(t, props); !errors.Is(err, errNoConsole) || got != (Console{}) {
			t.Errorf("accepted missing %s", name)
		}
	}
	for name, value := range map[string]any{
		"Id":         "5",
		"User":       logindUser{1001, "/org/freedesktop/login1/user/_1001"},
		"Seat":       logindRef{"seat0", "/org/freedesktop/login1/seat/seat1"},
		"Type":       "tty",
		"Class":      "greeter",
		"Active":     false,
		"State":      "closing",
		"Remote":     true,
		"LockedHint": "false",
		"CanLock":    false,
	} {
		props := testConsoleProps()
		props[name] = dbus.MakeVariant(value)
		if got, err := testConsole(t, props); !errors.Is(err, errNoConsole) || got != (Console{}) {
			t.Errorf("accepted incorrect %s", name)
		}
	}
}

func TestConsoleRejectsMismatchedAndVanishedSessions(t *testing.T) {
	caller := dbus.MakeVariant("4")
	for _, seat := range []dbus.Variant{
		{}, dbus.MakeVariant("4"), dbus.MakeVariant(logindRef{"", "/"}),
		dbus.MakeVariant(logindRef{"5", sessionPrefix + "_35"}),
		dbus.MakeVariant(logindRef{"4", seat0Path}),
	} {
		got, err := readConsole(1000, caller, seat, func(dbus.ObjectPath) (map[string]dbus.Variant, error) {
			t.Fatal("read another session")
			return nil, nil
		})
		if !errors.Is(err, errNoConsole) || got != (Console{}) {
			t.Errorf("allowed invalid active session")
		}
	}
	seat := dbus.MakeVariant(logindRef{"4", sessionPrefix + "_34"})
	got, err := readConsole(1000, caller, seat, func(dbus.ObjectPath) (map[string]dbus.Variant, error) {
		return nil, context.DeadlineExceeded
	})
	if !errors.Is(err, context.DeadlineExceeded) || got != (Console{}) {
		t.Fatal("did not propagate read failure")
	}
}

func TestConsoleLive(t *testing.T) {
	if os.Getenv("TAILCONNECT_TEST_LIVE_CONSOLE") != "1" {
		t.Skip("requires a local graphical console")
	}
	t.Setenv("XDG_SESSION_ID", "invalid")
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", "unix:path=/nonexistent")
	var reader ConsoleReader
	defer reader.Close()
	c, err := reader.Read(t.Context())
	if err != nil || c.SessionID == "" {
		t.Fatalf("probe failed: %v", err)
	}
	first := reader.bus
	start := time.Now()
	for range 30 {
		current, err := reader.Read(t.Context())
		if err != nil || current.SessionID != c.SessionID || reader.bus != first {
			t.Fatalf("lost console connection: %v", err)
		}
	}
	t.Logf("detected local %s session, locked=%v, mean read %v", c.Type, c.Locked, time.Since(start)/30)
	reader.Close()
	if _, err := reader.Read(t.Context()); err != nil || reader.bus == first {
		t.Fatalf("reconnect failed: %v", err)
	}
}

func TestConsoleReaderSerializesReadAndClose(t *testing.T) {
	var reader ConsoleReader
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = reader.Read(ctx)
		}()
		go func() {
			defer wg.Done()
			reader.Close()
		}()
	}
	wg.Wait()
}
