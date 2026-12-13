//go:build linux || darwin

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

func TestMacDisplayProbe(t *testing.T) {
	// Synthetic one-request socket, never use a desktop, a helper or a grant.
	path := filepath.Join(t.TempDir(), "s")
	server, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	for _, tc := range []struct{ response, state string }{
		{`{"state":"ready","displays":[{"id":"cg-3-0","width":800,"height":600,"primary":true}]}`, "ready"},
		{`{"state":"no_display","displays":[]}`, MacNoDisplay},
		{`{"state":"session_unavailable","displays":[]}`, "session_unavailable"},
		{`{"state":"permission_required","displays":[]}`, "permission_required"},
		{`{"state":"ready","displays":[]}`, "probe_failed"},
		{`{"displays":[]}`, "probe_failed"},
		{`{"state":"no_display"}`, "probe_failed"},
		{`{"state":"no_display","displays":[{"id":"cg-42-1"}]}`, "probe_failed"},
		{`{"state":"ready","displays":[{"id":"display-0","width":800,"height":600}]}`, "probe_failed"},
		{"bad json", "probe_failed"},
	} {
		done := make(chan error, 1)
		go func() {
			conn, err := server.Accept()
			if err != nil {
				done <- err
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
			line, err := bufio.NewReader(conn).ReadString('\n')
			if err != nil || strings.TrimSpace(line) != `{"kind":"list_displays"}` {
				done <- fmt.Errorf("unexpected metadata request %q: %v", line, err)
				return
			}
			_, err = fmt.Fprintln(conn, tc.response)
			done <- err
		}()
		s := queryMacDisplays(t.Context(), path)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if s.State != tc.state || (s.hint() == "") != (tc.state == "ready") {
			t.Fatalf("snapshot %q = %+v", tc.response, s)
		}
		if _, err := s.resolve("display-0"); (err == nil) != (tc.state == "ready") {
			t.Fatalf("unexpected resolution %s: %v", tc.state, err)
		}
	}
}

func TestMacDisplaySelectionNeverRetargets(t *testing.T) {
	initial := macDisplaySnapshot{State: "ready", Displays: []DisplayInfo{{ID: "cg-10-90", Primary: true}, {ID: "cg-1-321"}}}
	id, err := initial.resolve("display-0")
	if err != nil || id != "cg-10-90" {
		t.Fatal(id, err)
	}
	closed := macDisplaySnapshot{State: "ready", Displays: []DisplayInfo{{ID: "cg-1-321", Primary: true}, {ID: "cg-10-91"}}}
	for _, missing := range []string{id, "display-1", "cg-10", "deleted"} {
		if _, err := closed.resolve(missing); err == nil {
			t.Fatalf("%q silently retargeted", missing)
		}
	}
	if target, err := closed.resolve("cg-1-321"); err != nil || target != "cg-1-321" {
		t.Fatal(target, err)
	}
	closed.Displays[0].Primary = false
	if _, err := closed.resolve("primary"); err == nil {
		t.Fatal("promoted an unselected secondary screen")
	}
	if initial.onlyPrimary(id) || closed.onlyPrimary(id) {
		t.Fatal("ambiguous AVFoundation mapping")
	}
	initial.Displays = initial.Displays[:1]
	if !initial.onlyPrimary(id) || initial.onlyPrimary("cg-10-91") {
		t.Fatal("incorrect AVFoundation display identity")
	}
	if !MacDisplayMatches("cg-1-321", "1") || MacDisplayMatches("cg-10-321", "1") || MacDisplayMatches("cg-1-321", "10") || MacDisplayMatches("cg-0-0", "0") {
		t.Fatal("wrong native display identity")
	}
}
