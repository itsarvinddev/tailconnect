//go:build !windows

package updater

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNativeUpdateShutdownRequiresParentNonceAndAcknowledgement(t *testing.T) {
	t.Setenv("TAILCONNECT_DARWIN_OVERLAY_SOCK", "")
	if err := RequestNativeShutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAILCONNECT_DARWIN_OVERLAY_SOCK", "missing.sock")
	t.Setenv("TAILCONNECT_NATIVE_UPDATE_NONCE", "")
	if err := RequestNativeShutdown(context.Background()); err == nil {
		t.Fatal("old native shell accepted")
	}
	dir, err := os.MkdirTemp("", "ta-ns-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "ipc")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	t.Setenv("TAILCONNECT_DARWIN_OVERLAY_SOCK", path)
	nonce := strings.Repeat("a", 64)
	t.Setenv("TAILCONNECT_NATIVE_UPDATE_NONCE", nonce)
	for _, ack := range []string{"update-shutdown-ready", "rejected"} {
		done := make(chan error, 1)
		go func() {
			conn, err := listener.Accept()
			if err != nil {
				done <- err
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(time.Second))
			var request map[string]string
			if err = json.NewDecoder(conn).Decode(&request); err != nil {
				done <- err
				return
			}
			if request["kind"] != "quit_for_update" || request["nonce"] != nonce {
				done <- fmt.Errorf("invalid authenticated shutdown message: %v", request)
				return
			}
			_, err = fmt.Fprintln(conn, ack)
			done <- err
		}()
		err := RequestNativeShutdown(context.Background())
		if (err == nil) != (ack == "update-shutdown-ready") {
			t.Fatalf("ack %q: %v", ack, err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}
