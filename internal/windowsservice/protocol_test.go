package windowsservice

import (
	"bytes"
	"encoding/binary"
	"errors"
	"github.com/itsarvinddev/tailassist/internal/protocol"
	"strings"
	"testing"
	"time"
)

func TestBoundedMessages(t *testing.T) {
	var b bytes.Buffer
	binary.Write(&b, binary.LittleEndian, uint32(MaxMessage+1))
	if readMessage(&b, new(request)) == nil {
		t.Fatal("accepted oversized message")
	}
	for _, s := range []string{`{"command":"grant","path":"cmd.exe"}`, `{"command":"grant"}{}`} {
		b.Reset()
		binary.Write(&b, binary.LittleEndian, uint32(len(s)))
		b.WriteString(s)
		if readMessage(&b, new(request)) == nil {
			t.Fatal("accepted extra/trailing fields")
		}
	}
}
func TestRequestPolicy(t *testing.T) {
	for _, r := range []request{{Command: "exec"}, {Command: "capture", Width: 8192, Height: 8192}, {Command: "input", Event: &protocol.InputEvent{Kind: protocol.InputTypeText, Text: "secret"}}, {Command: "grant", Width: 1}} {
		if r.validate() == nil {
			t.Fatalf("accepted %+v", r)
		}
	}
	for _, r := range []request{{Command: "grant"}, {Command: "capture", Width: 1920, Height: 1080}, {Command: "input", Event: &protocol.InputEvent{Kind: protocol.InputReleaseAll}}} {
		if err := r.validate(); err != nil {
			t.Fatal(err)
		}
	}
}
func TestLeaseExpiryAndIdentity(t *testing.T) {
	var l lease
	n := time.Now()
	if err := l.grant(12, 1, n); err != nil {
		t.Fatal(err)
	}
	if l.valid(13, 1, n) || l.valid(12, 2, n) || l.valid(12, 1, n.Add(LeaseDuration)) {
		t.Fatal("lease identity/expiry not enforced")
	}
	if l.grant(13, 1, n) == nil {
		t.Fatal("allowed takeover")
	}
	if l.revoke(13) {
		t.Fatal("wrong process revoked")
	}
	if !l.valid(12, 1, n) {
		t.Fatal("owner lease lost")
	}
	l.revoke(12)
	if l.valid(12, 1, n) {
		t.Fatal("revoked lease valid")
	}
}
func TestRejectMalformedFrame(t *testing.T) {
	for _, r := range []response{{Width: 1920, Height: 1080, Bytes: 1}, {Width: 100000, Height: 100000, Bytes: 1}, {Width: 320, Height: 200}} {
		var b bytes.Buffer
		writeMessage(&b, r)
		if _, _, err := readResponse(&b); err == nil {
			t.Fatal("accepted malformed frame")
		}
	}
}

func TestLeaseProcessBirthIdentity(t *testing.T) {
	var l lease
	n := time.Now()
	if e := l.grant(12, 1, n, 123); e != nil {
		t.Fatal(e)
	}
	if l.valid(12, 1, n, 456) {
		t.Fatal("PID reuse inherited lease")
	}
	if l.grant(12, 1, n, 456) == nil {
		t.Fatal("PID reuse took over live lease")
	}
	if !l.valid(12, 1, n, 123) {
		t.Fatal("original process lost lease")
	}
}
func TestMonitorBoundsPolicy(t *testing.T) {
	for _, index := range []int{-1, 16, 1000} {
		if (request{Command: "capture", Width: 1920, Height: 1080, MonitorIndex: index}).validate() == nil {
			t.Fatal("accepted invalid monitor")
		}
	}
	if e := (request{Command: "capture", Width: 1920, Height: 1080, MonitorIndex: 15}).validate(); e != nil {
		t.Fatal(e)
	}
}

func TestPrivateWorkerPipeConfinement(t *testing.T) {
	if !validWorkerPipe(workerPipePrefix + strings.Repeat("a", 64)) {
		t.Fatal("valid private pipe refused")
	}
	for _, s := range []string{`\\remote\pipe\x`, PipeName, workerPipePrefix + "..", workerPipePrefix + strings.Repeat("g", 64)} {
		if validWorkerPipe(s) {
			t.Fatal("accepted untrusted worker pipe name")
		}
	}
}

func TestReadResponseAppVsTransportError(t *testing.T) {
	var b bytes.Buffer
	if err := writeMessage(&b, response{Error: "OpenInputDesktop transient failure"}); err != nil {
		t.Fatal(err)
	}
	_, _, err := readResponse(&b)
	if err == nil {
		t.Fatal("expected error")
	}
	var appErr remoteError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected remoteError for framed application error, got %T: %v", err, err)
	}
	if appErr.Error() != "OpenInputDesktop transient failure" {
		t.Fatalf("unexpected error text: %q", appErr.Error())
	}

	b.Reset()
	if err := writeMessage(&b, response{Error: "bad", Bytes: 16}); err != nil {
		t.Fatal(err)
	}
	_, _, err = readResponse(&b)
	if err == nil {
		t.Fatal("expected malformed error response failure")
	}
	if errors.As(err, &appErr) {
		t.Fatal("malformed error response must be treated as transport/framing error")
	}

	// Truncated transport error must not be treated as remoteError.
	b.Reset()
	binary.Write(&b, binary.LittleEndian, uint32(10))
	b.WriteString("{}")
	_, _, err = readResponse(&b)
	if err == nil || errors.As(err, &appErr) {
		t.Fatalf("expected transport error, got %T: %v", err, err)
	}
}

func TestLeaseActive(t *testing.T) {
	var l lease
	now := time.Now()
	if l.active(now) {
		t.Fatal("fresh lease reported active")
	}
	if err := l.grant(42, 1, now, 999); err != nil {
		t.Fatal(err)
	}
	if !l.active(now) || !l.active(now.Add(LeaseDuration-time.Millisecond)) {
		t.Fatal("granted lease should be active")
	}
	if l.active(now.Add(LeaseDuration)) {
		t.Fatal("expired lease reported active")
	}
	if !l.revoke(42, 999) {
		t.Fatal("failed to revoke own lease")
	}
	if l.active(now) {
		t.Fatal("revoked lease reported active")
	}
}

func TestBrokerPipeSDDL(t *testing.T) {
	sid := "S-1-5-21-1-2-3-1001"
	sddl := brokerPipeSDDL(sid)
	if strings.Contains(sddl, "GRGW") {
		t.Fatalf("broker pipe SDDL must not grant GRGW (includes FILE_CREATE_PIPE_INSTANCE): %s", sddl)
	}
	want := "O:SYD:P(D;;GA;;;NU)(A;;GA;;;SY)(A;;0x0012019b;;;" + sid + ")"
	if sddl != want {
		t.Fatalf("got SDDL %q, want %q", sddl, want)
	}
}

func TestMatchServiceBinaryPath(t *testing.T) {
	svc := `C:\Program Files\TailAssist\tailassist-windows-service.exe`
	for _, ok := range []string{
		`"` + svc + `"`,
		`"` + strings.ToLower(svc) + `"`,
		`  "` + svc + `"  `,
	} {
		if !matchServiceBinaryPath(ok, svc) {
			t.Fatalf("expected %q to match %q", ok, svc)
		}
	}
	noSpace := `C:\TailAssist\tailassist-windows-service.exe`
	if !matchServiceBinaryPath(noSpace, noSpace) {
		t.Fatalf("expected unquoted spaceless path %q to match", noSpace)
	}
	for _, bad := range []string{
		"",
		svc, // unquoted path with spaces (CWE-428)
		`"` + svc + `" --extra`,
		`"` + svc + `" "extra"`,
		`"C:\Program Files\Other\tailassist-windows-service.exe"`,
		noSpace + " --arg",
	} {
		if matchServiceBinaryPath(bad, svc) {
			t.Fatalf("expected %q to be rejected for %q", bad, svc)
		}
	}
}
