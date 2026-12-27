//go:build darwin

package capture

import (
	"bufio"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMacLid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	server, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	t.Setenv("TAILCONNECT_DARWIN_CAPTURE_SOCK", path)
	c := NewPlatformCapturer().(*DarwinCapturer)
	defer c.Stop()
	ready := `{"state":"ready","displays":[{"id":"cg-15-892","width":1280,"height":720,"primary":true,"scale":1}]}`
	for _, response := range []string{ready, `{"state":"no_display","displays":[]}`, `{"state":"permission_required","displays":[]}`, `{"state":"session_unavailable","displays":[]}`, ready} {
		c.InvalidateDisplayCache()
		done := make(chan error, 1)
		go func() {
			conn, err := server.Accept()
			if err != nil {
				done <- err
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(time.Second))
			line, err := bufio.NewReader(conn).ReadString('\n')
			if err != nil || strings.TrimSpace(line) != `{"kind":"list_displays"}` {
				done <- fmt.Errorf("unexpected query: %q (%v)", line, err)
				return
			}
			_, err = fmt.Fprintln(conn, response)
			done <- err
		}()
		caps := c.Capabilities(t.Context())
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if caps.CaptureReady != (response == ready) {
			t.Fatalf("wrong readiness: %+v", caps)
		}
		displays, err := c.ListDisplays(t.Context())
		if response == ready {
			if err != nil || len(displays) != 1 || displays[0].ID != "cg-15-892" {
				t.Fatalf("missing virtual display: %+v, %v", displays, err)
			}
		} else {
			if err == nil || len(displays) != 0 || caps.PermissionsHint == "" {
				t.Fatalf("invented a display: %+v, %v", displays, err)
			}
			if err := c.Start(t.Context(), CaptureOptions{Codec: "h264", DisplayID: "display-0"}); err == nil || c.IsRunning() {
				t.Fatal("captured without a verified screen")
			}
		}
	}
}
