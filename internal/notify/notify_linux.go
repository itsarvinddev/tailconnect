//go:build linux

package notify

import (
	"context"
	"os/exec"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/itsarvinddev/tailconnect/internal/appname"
)

const (
	dbusNotifyDest  = "org.freedesktop.Notifications"
	dbusNotifyPath  = dbus.ObjectPath("/org/freedesktop/Notifications")
	dbusNotifyIface = "org.freedesktop.Notifications"

	notifyAppName         = "TailConnect"
	notifyReplacesNone    = uint32(0)
	notifyExpireTimeoutMs = int32(5000)

	dbusUrgencyLow      byte = 0
	dbusUrgencyNormal   byte = 1
	dbusUrgencyCritical byte = 2
)

type linuxNotifier struct{}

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
		"--icon="+appname.DesktopID(),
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

	urgency := dbusUrgencyNormal
	switch msg.Urgency {
	case UrgencyLow:
		urgency = dbusUrgencyLow
	case UrgencyCritical:
		urgency = dbusUrgencyCritical
	}
	appIcon := appname.DesktopID()
	hints := map[string]dbus.Variant{
		"urgency":       dbus.MakeVariant(urgency),
		"desktop-entry": dbus.MakeVariant(appIcon),
	}
	noActions := []string{}
	obj := conn.Object(dbusNotifyDest, dbusNotifyPath)
	call := obj.Call(
		dbusNotifyIface+".Notify",
		0,
		notifyAppName,
		notifyReplacesNone,
		appIcon,
		msg.Title,
		msg.Body,
		noActions,
		hints,
		notifyExpireTimeoutMs,
	)
	return call.Err
}
