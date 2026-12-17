//go:build darwin

package notify

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

type darwinNotifier struct{}

func NewPlatformNotifier() Notifier {
	return NewThrottled(darwinNotifier{}, 3*time.Second)
}

func (darwinNotifier) Notify(ctx context.Context, msg Message) error {
	osascript, err := exec.LookPath("osascript")
	if err != nil {
		return nil
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	script := fmt.Sprintf(
		`display notification %q with title %q`,
		escapeAppleScript(msg.Body),
		escapeAppleScript(msg.Title),
	)
	return exec.CommandContext(cmdCtx, osascript, "-e", script).Run()
}

func escapeAppleScript(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}
