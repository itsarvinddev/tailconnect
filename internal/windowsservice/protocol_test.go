package windowsservice

import (
	"bytes"
	"encoding/binary"
	"errors"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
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
	for _, r := range []request{{Command: "exec"}, {Command: "capture", Width: 8192, Height: 8192}, {Command: "input", Event: &protocol.InputEvent{Kind: protocol.InputTypeText, Text: "secret"}}, {Command: "grant", Width: 1}, {Command: "grant"}, {Command: "grant", Mode: "admin"}, {Command: "status", Mode: ModeFull}, {Command: "sas", Mode: ModeFull}, {Command: "sas", Width: 1}, {Command: "input", Event: &protocol.InputEvent{Kind: protocol.InputSecureAttention}}} {
		if r.validate() == nil {
			t.Fatalf("accepted %+v", r)
		}
	}
	for _, r := range []request{{Command: "grant", Mode: ModePointer}, {Command: "grant", Mode: ModeFull}, {Command: "sas"}, {Command: "capture", Width: 1920, Height: 1080}, {Command: "input", Event: &protocol.InputEvent{Kind: protocol.InputReleaseAll}}} {
		if err := r.validate(); err != nil {
			t.Fatal(err)
		}
	}
}
func grantErr(_ uint64, err error) error { return err }

func TestLeaseModeRenewal(t *testing.T) {
	var l lease
	n := time.Now()
	if _, err := l.grant(7, 1, n, "admin"); err == nil {
		t.Fatal("accepted unknown lease mode")
	}
	first, err := l.grant(7, 1, n, ModeFull, 5)
	if err != nil {
		t.Fatalf("first grant: %v", err)
	}
	if mode, epoch, ok := l.heldMode(7, 1, n, 5); !ok || mode != ModeFull || epoch != first {
		t.Fatal("full lease not held")
	}
	if renewed, err := l.grant(7, 1, n, ModePointer, 5); err != nil || renewed != first {
		t.Fatalf("a renewal must keep the lease epoch: %d %v", renewed, err)
	}
	if mode, _, _ := l.heldMode(7, 1, n, 5); mode != ModePointer {
		t.Fatal("downgrade not applied")
	}
	if _, _, ok := l.heldMode(8, 1, n, 5); ok {
		t.Fatal("another process inherited the lease")
	}
	if _, _, ok := l.heldMode(7, 1, n.Add(LeaseDuration), 5); ok {
		t.Fatal("expired lease still held")
	}
	if again, _ := l.grant(7, 1, n.Add(2*LeaseDuration), ModeFull, 5); again == first {
		t.Fatal("a lease opened after expiry kept the old epoch")
	}
	l.revoke(7, 5)
	if _, _, ok := l.heldMode(7, 1, n, 5); ok {
		t.Fatal("revoked lease still held")
	}
}

// workerSim stands in for the broker's reused worker: it holds input pressed
// under a full lease until released.
type workerSim struct {
	running  bool
	owner    inputOwner
	held     bool
	failNext bool
	releases int
	stopped  bool
}

func (w *workerSim) release() error {
	w.releases++
	if w.failNext {
		w.failNext = false
		return errors.New("release failed")
	}
	w.held = false
	return nil
}

// serve mirrors the broker's grant path: the lease decides the epoch, then
// the reused worker is prepared, and a failed release stops the worker and
// revokes the lease.
func (w *workerSim) serve(l *lease, pid uint32, now time.Time, mode string) error {
	epoch, err := l.grant(pid, 1, now, mode, 9)
	if err != nil {
		return err
	}
	if !w.running {
		// A fresh worker holds nothing.
		w.running, w.owner = true, inputOwner{epoch: epoch, mode: mode}
	} else {
		owner, err := reuseWorker(w.owner, epoch, mode, w.release)
		if err != nil {
			w.running, w.stopped, w.held = false, true, false
			l.revoke(pid, 9)
			return err
		}
		w.owner = owner
	}
	if mode == ModeFull {
		w.held = true // keys and buttons pressed under this lease
	}
	return nil
}

func TestReusedWorkerReleasesInputFromEarlierLease(t *testing.T) {
	n := time.Now()
	cases := []struct {
		name  string
		end   func(*lease)
		later time.Duration
		pid   uint32
		mode  string
	}{
		{"expired, same host regrants pointer", func(*lease) {}, LeaseDuration, 7, ModePointer},
		{"expired, same host regrants full", func(*lease) {}, LeaseDuration, 7, ModeFull},
		{"expired, another host grants", func(*lease) {}, LeaseDuration, 8, ModePointer},
		{"revoked, regranted before the worker stopped", func(l *lease) { l.revoke(7, 9) }, 0, 7, ModePointer},
		{"revoked, regranted full before the worker stopped", func(l *lease) { l.revoke(7, 9) }, 0, 7, ModeFull},
	}
	for _, c := range cases {
		var l lease
		var w workerSim
		if err := w.serve(&l, 7, n, ModeFull); err != nil || !w.held {
			t.Fatalf("%s: setup: %v", c.name, err)
		}
		c.end(&l)
		pid := c.pid
		if err := w.serve(&l, pid, n.Add(c.later), c.mode); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if w.releases != 1 {
			t.Fatalf("%s: reused worker kept input from the earlier lease (releases=%d)", c.name, w.releases)
		}
	}
}

func TestReusedWorkerReleaseRules(t *testing.T) {
	n := time.Now()
	var l lease
	var w workerSim
	if err := w.serve(&l, 7, n, ModePointer); err != nil {
		t.Fatal(err)
	}
	if err := w.serve(&l, 7, n, ModeFull); err != nil || w.releases != 0 {
		t.Fatalf("an upgrade needs no release: %v %d", err, w.releases)
	}
	if err := w.serve(&l, 7, n, ModeFull); err != nil || w.releases != 0 {
		t.Fatalf("a renewal needs no release: %v %d", err, w.releases)
	}
	if err := w.serve(&l, 7, n, ModePointer); err != nil || w.releases != 1 || w.held {
		t.Fatalf("a downgrade must release: %v %d", err, w.releases)
	}
	if err := w.serve(&l, 7, n, ModePointer); err != nil || w.releases != 1 {
		t.Fatalf("a pointer renewal needs no release: %v %d", err, w.releases)
	}
}

func TestFailedReleaseLeavesNoActiveLease(t *testing.T) {
	n := time.Now()
	var l lease
	var w workerSim
	if err := w.serve(&l, 7, n, ModeFull); err != nil {
		t.Fatal(err)
	}
	w.failNext = true
	if err := w.serve(&l, 7, n, ModePointer); err == nil {
		t.Fatal("a failed release on downgrade was reported as success")
	}
	if l.active(n) {
		t.Fatal("a failed release left the lease active")
	}
	if !w.stopped {
		t.Fatal("a failed release left the worker running")
	}
	// A failed release keeps the old owner, so the next lease releases again.
	if o, err := reuseWorker(inputOwner{epoch: 3, mode: ModeFull}, 3, ModePointer, func() error { return errors.New("x") }); err == nil || o.mode != ModeFull {
		t.Fatal("reuseWorker hid a failed release")
	}
}

func TestLeaseExpiryAndIdentity(t *testing.T) {
	var l lease
	n := time.Now()
	if err := grantErr(l.grant(12, 1, n, ModeFull)); err != nil {
		t.Fatal(err)
	}
	if l.valid(13, 1, n) || l.valid(12, 2, n) || l.valid(12, 1, n.Add(LeaseDuration)) {
		t.Fatal("lease identity/expiry not enforced")
	}
	if grantErr(l.grant(13, 1, n, ModeFull)) == nil {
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
	if e := grantErr(l.grant(12, 1, n, ModeFull, 123)); e != nil {
		t.Fatal(e)
	}
	if l.valid(12, 1, n, 456) {
		t.Fatal("PID reuse inherited lease")
	}
	if grantErr(l.grant(12, 1, n, ModeFull, 456)) == nil {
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
	if err := grantErr(l.grant(42, 1, now, ModePointer, 999)); err != nil {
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

func TestSendSASRechecksConsoleAfterRelease(t *testing.T) {
	active := uint32(2)
	sent := 0
	send := func() { sent++ }
	// The console switches to another session while held input is released.
	err := sendSASToSession(2, func() uint32 { return active }, func() { active = 3 }, send)
	if !errors.Is(err, errNotConsole) || sent != 0 {
		t.Fatalf("sent to a console that changed during release: %v sent=%d", err, sent)
	}
	active = 3
	if err := sendSASToSession(2, func() uint32 { return active }, func() {}, send); !errors.Is(err, errNotConsole) || sent != 0 {
		t.Fatalf("sent to another session's console: %v", err)
	}
	active = 2
	if err := sendSASToSession(2, func() uint32 { return active }, func() {}, send); err != nil || sent != 1 {
		t.Fatalf("refused the active console: %v sent=%d", err, sent)
	}
}

// countingReader reports how much was read and never ends.
type countingReader struct{ n int }

func (r *countingReader) Read(p []byte) (int, error) {
	r.n += len(p)
	return len(p), nil
}

func TestReadBoundedStopsAtLimit(t *testing.T) {
	r := &countingReader{}
	if _, err := readBounded(r, MaxMessage); err == nil {
		t.Fatal("accepted an oversized file")
	}
	if r.n > 2*MaxMessage {
		t.Fatalf("read %d bytes past a %d byte limit", r.n, MaxMessage)
	}
	b, err := readBounded(strings.NewReader("{}"), MaxMessage)
	if err != nil || string(b) != "{}" {
		t.Fatalf("refused a small file: %q %v", b, err)
	}
	if _, err := readBounded(strings.NewReader(strings.Repeat("x", 8)), 8); err != nil {
		t.Fatalf("refused a file at the limit: %v", err)
	}
}
