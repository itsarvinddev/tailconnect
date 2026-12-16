//go:build windows

package notify

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

type windowsNotifier struct{}

// NewPlatformNotifier returns a Windows toast notifier using PowerShell WinRT.
func NewPlatformNotifier() Notifier {
	return NewThrottled(windowsNotifier{}, 3*time.Second)
}

func (windowsNotifier) Notify(ctx context.Context, msg Message) error {
	ps, err := exec.LookPath("powershell.exe")
	if err != nil {
		return nil
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	title := escapePSXML(msg.Title)
	body := escapePSXML(msg.Body)
	script := fmt.Sprintf(`
[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] > $null
$xml = New-Object Windows.Data.Xml.Dom.XmlDocument
$xml.LoadXml("<toast><visual><binding template='ToastText02'><text id='1'>%s</text><text id='2'>%s</text></binding></visual></toast>")
$toast = [Windows.UI.Notifications.ToastNotification]::new($xml)
[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier("TailConnect").Show($toast)
`, title, body)
	return exec.CommandContext(cmdCtx, ps, "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", script).Run()
}

func escapePSXML(s string) string {
	r := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		"'", "&apos;",
		`"`, "&quot;",
	)
	return r.Replace(s)
}
