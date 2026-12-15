//go:build linux

package notify

import (
	"context"
	"os/exec"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	dbusNotifyDest  = "org.freedesktop.Notifications"
	dbusNotifyPath  = dbus.ObjectPath("/org/freedesktop/Notifications")
	dbusNotifyIface = "org.freedesktop.Notifications"
)

type linuxNotifier struct{}

// NewPlatformNotifier returns a pure-Go Linux desktop notifier using
// org.freedesktop.Notifications over the session D-Bus (with notify-send fallback).
func NewPlatformNotifier() Notifier {
	return NewThrottled(linuxNotifier{}, 3*time.Second)
}

func (linuxNotifier) Notify(ctx context.Context, msg Message) error {
	if err := notifyViaDBus(msg); err == nil {
		return nil
	}
	notifySend, err := exec.LookPath("notify-send")
	if err != nil {
		return nil
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	urgency := "normal"
	switch msg.Urgency {
	case UrgencyLow:
		urgency = "low"
	case UrgencyCritical:
		urgency = "critical"
	}
	return exec.CommandContext(cmdCtx, notifySend,
		"--app-name=TailConnect",
		"--icon=tailassist",
		"--urgency="+urgency,
		msg.Title,
		msg.Body,
	).Run()
}

func notifyViaDBus(msg Message) error {
	conn, err := dbus.SessionBusPrivate()
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.Auth(nil); err != nil {
		return err
	}
	if err := conn.Hello(); err != nil {
		return err
	}

	var urgency byte = 1
	switch msg.Urgency {
	case UrgencyLow:
		urgency = 0
	case UrgencyCritical:
		urgency = 2
	}
	hints := map[string]dbus.Variant{
		"urgency":       dbus.MakeVariant(urgency),
		"desktop-entry": dbus.MakeVariant("tailassist"),
	}
	obj := conn.Object(dbusNotifyDest, dbusNotifyPath)
	call := obj.Call(
		dbusNotifyIface+".Notify",
		0,
		"TailConnect", // app_name
		uint32(0),     // replaces_id
		"tailassist",  // app_icon
		msg.Title,
		msg.Body,
		[]string{}, // actions
		hints,
		int32(5000), // expire_timeout ms
	)
	return call.Err
}
