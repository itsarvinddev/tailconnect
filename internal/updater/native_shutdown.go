package updater

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"time"
)

// RequestNativeShutdown prevents the enclosing macOS UI from respawning its Go
// engine during an app-bundle replacement. The private socket and per-launch
// nonce are supplied by the native parent, never by the update HTTP request.
func RequestNativeShutdown(ctx context.Context) error {
	path := os.Getenv("TAILASSIST_DARWIN_OVERLAY_SOCK")
	if path == "" {
		return nil
	}
	nonce := os.Getenv("TAILASSIST_NATIVE_UPDATE_NONCE")
	if len(nonce) < 32 || len(nonce) > 128 {
		return errors.New("native application does not support update shutdown; restart the current app")
	}
	d := net.Dialer{Timeout: time.Second}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline := time.Now().Add(2 * time.Second)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	if err := json.NewEncoder(conn).Encode(map[string]string{"kind": "quit_for_update", "nonce": nonce}); err != nil {
		return err
	}
	line, _, err := bufio.NewReaderSize(conn, 256).ReadLine()
	if err != nil {
		return err
	}
	if string(line) != "update-shutdown-ready" {
		return errors.New("native application rejected update shutdown")
	}
	return nil
}
