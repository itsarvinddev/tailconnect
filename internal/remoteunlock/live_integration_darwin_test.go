//go:build darwin

package remoteunlock

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/capture"
	"github.com/itsarvinddev/tailconnect/internal/display"
	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

// TestLiveSignedHelperIntegration is explicitly opt-in. The caller owns the
// disposable, signed application's service registration and its OS approvals.
// This test never registers a service, locks the console, types text, moves the
// pointer, or posts key/button events. Encoded frames stay in memory and only a
// process-owned virtual display is selected for capture.
func TestLiveSignedHelperIntegration(t *testing.T) {
	if os.Getenv("TAILASSIST_TEST_LIVE_HELPER") != "1" {
		t.Skip("requires explicit live-helper opt-in and an approved signed fixture")
	}
	bundle, err := filepath.EvalSymlinks(os.Getenv("TAILASSIST_TEST_SIGNED_APP_BUNDLE"))
	if err != nil || !filepath.IsAbs(bundle) || filepath.Ext(bundle) != ".app" {
		t.Fatal("live helper requires an absolute signed fixture application path")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil || executable != filepath.Join(bundle, "Contents", "MacOS", "tailassist-test-host") {
		t.Fatal("live test host must execute inside the specified signed fixture")
	}
	captureSocket := liveHelperCaptureSocket(t, bundle)
	ctx, cancel := context.WithTimeout(context.Background(), 78*time.Second)
	defer cancel()
	started := time.Now()

	displays := display.NewManager()
	before, err := displays.Status(ctx)
	if err != nil {
		t.Fatalf("snapshot preexisting display modes: %v", err)
	}
	ownedID := ""
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 6*time.Second)
		defer stop()
		if ownedID != "" {
			if err := displays.Remove(cleanup, ownedID); err != nil {
				t.Errorf("remove owned virtual display: %v", err)
			}
		}
		if err := displays.Close(); err != nil {
			t.Errorf("close virtual display owners: %v", err)
		}
		var after display.Status
		for {
			var err error
			after, err = displays.Status(cleanup)
			if err != nil {
				t.Errorf("verify display cleanup: %v", err)
				return
			}
			found := false
			for _, d := range after.Displays {
				found = found || ownedID != "" && d.ID == ownedID
			}
			if !found {
				break
			}
			if !liveHelperPause(cleanup, 100*time.Millisecond) {
				t.Error("owned virtual display remained after cleanup")
				return
			}
		}
		for _, original := range before.Displays {
			found := false
			for _, current := range after.Displays {
				if current.ID == original.ID {
					found = true
					a, b := original.Current, current.Current
					if a.Width != b.Width || a.Height != b.Height || a.Scale != b.Scale || math.Abs(a.RefreshHz-b.RefreshHz) >= 0.1 {
						t.Errorf("preexisting display %s mode changed", original.ID)
					}
				}
			}
			if !found {
				t.Errorf("preexisting display %s disappeared", original.ID)
			}
		}
	})
	owned, err := displays.Create(ctx, display.Mode{Width: 1280, Height: 720, Scale: 1, RefreshHz: 60})
	if err != nil {
		t.Fatalf("create owned virtual display: %v", err)
	}
	ownedID = owned.ID
	if !owned.Virtual {
		t.Fatal("display backend did not identify the created output as owned and virtual")
	}
	target := liveHelperDisplayID(t, ctx, ownedID)
	if target != owned.CaptureID {
		t.Fatal("virtual output no longer matches the nonmirrored display created by this process")
	}

	m := NewManager()
	t.Cleanup(func() { _ = m.Close() })
	readyCtx, stopReady := context.WithTimeout(ctx, 12*time.Second)
	var status Status
	for {
		status = liveHelperRawStatus(t, readyCtx, m)
		if status.Supported && status.Signed && status.Connected && status.LockStateKnown && status.InputReady {
			break
		}
		if !liveHelperPause(readyCtx, 200*time.Millisecond) {
			stopReady()
			t.Fatalf("approved native helper not ready: connected=%t lock_known=%t input=%t capture=%t hint=%s", status.Connected, status.LockStateKnown, status.InputReady, status.CaptureReady, status.Hint)
		}
	}
	stopReady()
	if status.LeaseActive || status.Streaming {
		t.Fatal("refusing to disturb an existing native helper lease or capture")
	}
	if err := m.Acquire(ctx); err != nil {
		t.Fatalf("acquire approved native lease: %v", err)
	}
	acquired := time.Now()
	m.mu.Lock()
	token := m.token // Never include lease credentials or frame bytes in output.
	m.mu.Unlock()
	if !m.Active() || !liveHelperRawStatus(t, ctx, m).LeaseActive {
		t.Fatal("acquired lease was not active in both manager and daemon")
	}
	competitor := NewManager()
	t.Cleanup(func() { _ = competitor.Close() })
	if err := competitor.Acquire(ctx); err == nil || !strings.Contains(err.Error(), "another control lease is active") {
		t.Fatal("competing connection did not receive the native occupied-lease rejection")
	}
	liveHelperDenied(t, ctx, competitor, request{Operation: "input", Token: token, Event: map[string]any{"kind": "release_all"}})
	liveHelperDenied(t, ctx, m, request{Operation: "input", Token: strings.Repeat("x", 44), Event: map[string]any{"kind": "release_all"}})
	if err := m.Inject(ctx, protocol.InputEvent{Kind: protocol.InputReleaseAll}); err != nil {
		t.Fatalf("authenticated empty release_all: %v", err)
	}
	_ = competitor.Close()

	// Screen capture belongs to the approved GUI application's WindowServer
	// session. The root helper supplies only the separately authorized HID lease.
	base := capture.NewPlatformCapturer()
	t.Cleanup(func() { _ = base.Stop() })
	showCursor := false
	opts := capture.CaptureOptions{DisplayID: target, TargetFPS: 30, MaxWidth: 1280, MaxHeight: 720, BitrateKbps: 2000, Codec: "h264", ShowCursor: &showCursor, RequireNative: true}
	frames, bytes := 0, 0
	startCapture := func() {
		t.Helper()
		// Confirm the exact virtual output is still active and secondary.
		if resolved := liveHelperDisplayID(t, ctx, ownedID); resolved != target {
			t.Fatal("display topology changed during the isolated native test")
		}
		liveHelperGUIOutput(t, captureSocket, target)
		incoming := make(chan capture.VideoFrame, 2)
		opts.OnVideoFrame = func(frame capture.VideoFrame) {
			select {
			case incoming <- frame:
			default:
			}
		}
		if err := base.Start(ctx, opts); err != nil {
			t.Fatalf("start owned virtual display capture: %v", err)
		}
		keyframes, ok := base.(capture.KeyframeRequester)
		if !ok {
			t.Fatal("GUI capture does not expose native keyframe requests")
		}
		if err := keyframes.RequestKeyframe(); err != nil {
			t.Fatalf("request native keyframe: %v", err)
		}
		frameCtx, endFrame := context.WithTimeout(ctx, 6*time.Second)
		defer endFrame()
		for {
			select {
			case <-frameCtx.Done():
				t.Fatal("no actual H.264 SPS/PPS/IDR keyframe arrived from the owned display")
			case frame := <-incoming:
				frames++
				bytes += len(frame.Data)
				if frame.DisplayID != target || frame.Codec != "h264" || frame.Duration <= 0 || frame.Duration > time.Second || len(frame.Data) > 8*1024*1024 {
					t.Fatal("native frame metadata did not match the isolated capture")
				}
				if frame.KeyFrame && liveHelperH264ParameterSets(frame.Data) {
					if !base.IsRunning() {
						t.Fatal("actual encoded frame did not leave the GUI capture running")
					}
					return
				}
			}
		}
	}
	stopCapture := func() {
		t.Helper()
		if err := base.Stop(); err != nil {
			t.Fatalf("stop native capture: %v", err)
		}
		if base.IsRunning() {
			t.Fatal("GUI capture remained running after stop")
		}
	}
	startCapture()
	stopCapture()
	startCapture()
	stopCapture()

	// The daemon's initial lease lasts at most 15 seconds. Successful native
	// input after that boundary proves the manager's automatic renewal ran.
	for time.Since(acquired) < 16*time.Second {
		if !m.Active() || !liveHelperRawStatus(t, ctx, m).LeaseActive {
			t.Fatal("native lease was lost before the renewal boundary")
		}
		if !liveHelperPause(ctx, 200*time.Millisecond) {
			t.Fatal("timed out verifying native lease renewal")
		}
	}
	if err := m.Inject(ctx, protocol.InputEvent{Kind: protocol.InputReleaseAll}); err != nil {
		t.Fatalf("renewed lease failed harmless authenticated input: %v", err)
	}
	startCapture()
	if err := m.Revoke(ctx); err != nil {
		t.Fatalf("revoke native input lease during GUI capture: %v", err)
	}
	status = liveHelperRawStatus(t, ctx, m)
	if m.Active() || status.LeaseActive || status.Streaming {
		t.Fatal("revocation retained manager authority, native lease, or streaming")
	}
	if !base.IsRunning() {
		t.Fatal("revoking input authority interrupted independently authorized GUI capture")
	}
	stopCapture()
	if err := m.Inject(ctx, protocol.InputEvent{Kind: protocol.InputReleaseAll}); !errors.Is(err, ErrNoLease) {
		t.Fatal("manager did not reject input after revocation")
	}
	for _, stale := range []request{
		{Operation: "renew", Token: token, TTLMS: 15000},
		{Operation: "input", Token: token, Event: map[string]any{"kind": "release_all"}},
	} {
		liveHelperDenied(t, ctx, m, stale)
	}

	// Acquire through raw RPC so no Go renewal goroutine or explicit Revoke
	// hides what disconnect and native expiry actually do.
	disconnected := NewManager()
	t.Cleanup(func() { _ = disconnected.Close() })
	liveHelperRawAcquire(t, ctx, disconnected)
	if err := disconnected.rpc.Close(); err != nil {
		t.Fatalf("close lease-owning connection: %v", err)
	}
	liveHelperAwaitInactive(t, ctx, m, 3*time.Second)

	expiring := NewManager()
	t.Cleanup(func() { _ = expiring.Close() })
	grant := liveHelperRawAcquire(t, ctx, expiring)
	expiryStarted := time.Now()
	if !liveHelperRawStatus(t, ctx, m).LeaseActive {
		t.Fatal("unrenewed native lease was not initially active")
	}
	liveHelperAwaitInactive(t, ctx, m, time.Duration(grant.TTLMS)*time.Millisecond+time.Second)
	if time.Since(expiryStarted) < time.Duration(grant.TTLMS)*time.Millisecond-500*time.Millisecond {
		t.Fatal("unrenewed native lease disappeared before its advertised expiry")
	}
	liveHelperDenied(t, ctx, expiring, request{Operation: "renew", Token: grant.Token, TTLMS: 15000})
	liveHelperDenied(t, ctx, expiring, request{Operation: "input", Token: grant.Token, Event: map[string]any{"kind": "release_all"}})
	t.Logf("native input helper and GUI capture verified: owned_display=%s keyframe_phases=3 frames=%d encoded_bytes=%d renewed_revoked_disconnected_expired=true elapsed=%s", target, frames, bytes, time.Since(started).Round(time.Millisecond))
}

// An explicit private fixture socket prevents accidentally reaching the live
// installation. CaptureOptions.RequireNative separately prevents backend fallback.
func liveHelperCaptureSocket(t *testing.T, bundle string) string {
	t.Helper()
	slot := filepath.Dir(bundle)
	for slot != filepath.Dir(slot) {
		base := filepath.Base(slot)
		project := filepath.Base(filepath.Dir(slot))
		if (base == "slot-1" || base == "slot-2" || base == "slot-3") && (project == "tailconnect" || project == "tailassist") {
			break
		}
		slot = filepath.Dir(slot)
	}
	if slot == filepath.Dir(slot) {
		t.Fatal("signed fixture is outside a managed TailConnect build slot")
	}
	socket := os.Getenv("TAILASSIST_DARWIN_CAPTURE_SOCK")
	if !filepath.IsAbs(socket) || filepath.Base(socket) != "capture.sock" || filepath.Base(filepath.Dir(socket)) != "native" {
		t.Fatal("an explicit owned fixture native capture socket is required")
	}
	info, err := os.Lstat(socket)
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&0077 != 0 {
		t.Fatal("fixture capture socket must exist and be private")
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != uint32(os.Getuid()) {
		t.Fatal("fixture capture socket must belong to the test user")
	}
	resolved, err := filepath.EvalSymlinks(socket)
	if err != nil {
		t.Fatal("cannot resolve fixture capture socket")
	}
	rel, err := filepath.Rel(slot, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		t.Fatal("capture socket is outside the signed fixture's owned build slot")
	}
	return socket
}

func liveHelperGUIOutput(t *testing.T, socket, target string) {
	t.Helper()
	conn, err := net.DialTimeout("unix", socket, time.Second)
	if err != nil {
		t.Fatalf("connect to isolated GUI capture metadata service: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	if _, err := conn.Write([]byte("{\"kind\":\"list_displays\"}\n")); err != nil {
		t.Fatalf("query isolated GUI display metadata: %v", err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil || len(line) > 64*1024 {
		t.Fatal("isolated GUI display service returned invalid metadata")
	}
	var response struct {
		Displays []capture.DisplayInfo `json:"displays"`
	}
	if err := json.Unmarshal(line, &response); err != nil {
		t.Fatal("isolated GUI display service returned malformed metadata")
	}
	for _, d := range response.Displays {
		if d.ID == target && !d.Primary && d.Width == 1280 && d.Height == 720 && d.Scale == 1 {
			return
		}
	}
	t.Fatal("owned virtual display is absent from isolated GUI capture metadata")
}

func liveHelperPause(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func liveHelperRawStatus(t *testing.T, ctx context.Context, m *Manager) Status {
	t.Helper()
	out, err := m.call(ctx, request{Operation: "status"})
	if err != nil {
		t.Fatalf("read native helper status: %v", err)
	}
	if !out.Status.Supported || !out.Status.Signed || !out.Status.Connected {
		t.Fatal("native helper status did not come from a connected signed service")
	}
	if out.Status.Streaming {
		t.Fatal("input-only system daemon incorrectly advertised a privileged capture stream")
	}
	return out.Status
}

func liveHelperDenied(t *testing.T, ctx context.Context, m *Manager, req request) {
	t.Helper()
	out, err := m.rpc.Call(ctx, req)
	if err != nil {
		t.Fatalf("native rejection for %s was a transport failure: %v", req.Operation, err)
	}
	if out.OK || !strings.Contains(out.Error, "control lease is absent, expired, or belongs to another connection") {
		t.Fatalf("native helper did not reject unauthorized %s", req.Operation)
	}
}

func liveHelperRawAcquire(t *testing.T, ctx context.Context, m *Manager) response {
	t.Helper()
	out, err := m.call(ctx, request{Operation: "acquire", TTLMS: 15000})
	if err != nil {
		t.Fatalf("acquire unrenewed native lease: %v", err)
	}
	if len(out.Token) < 32 || out.TTLMS < 1000 || out.TTLMS > 15000 {
		t.Fatal("native helper returned invalid unrenewed lease metadata")
	}
	return out
}

func liveHelperAwaitInactive(t *testing.T, ctx context.Context, observer *Manager, timeout time.Duration) {
	t.Helper()
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		s := liveHelperRawStatus(t, bounded, observer)
		if !s.LeaseActive && !s.Streaming {
			return
		}
		if !liveHelperPause(bounded, 100*time.Millisecond) {
			t.Fatal("native lease or stream survived disconnect/expiry")
		}
	}
}

// Resolve the GUI bridge ID with the native number and serial. Verify the
// caller's virtual display is still present and secondary.
func liveHelperDisplayID(t *testing.T, ctx context.Context, owned string) string {
	t.Helper()
	const script = `import ctypes, json, sys
cg = ctypes.CDLL('/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics')
cg.CGGetOnlineDisplayList.argtypes = [ctypes.c_uint32, ctypes.POINTER(ctypes.c_uint32), ctypes.POINTER(ctypes.c_uint32)]
cg.CGGetOnlineDisplayList.restype = ctypes.c_int32
cg.CGMainDisplayID.argtypes = []
cg.CGMainDisplayID.restype = ctypes.c_uint32
cg.CGDisplayIsActive.argtypes = [ctypes.c_uint32]
cg.CGDisplayIsActive.restype = ctypes.c_uint32
count = ctypes.c_uint32()
if cg.CGGetOnlineDisplayList(0, None, ctypes.byref(count)) != 0 or not 0 < count.value <= 128:
    raise RuntimeError('cannot enumerate bounded display topology')
ids = (ctypes.c_uint32 * 128)()
if cg.CGGetOnlineDisplayList(128, ids, ctypes.byref(count)) != 0:
    raise RuntimeError('display topology enumeration failed')
main = cg.CGMainDisplayID()
cg.CGDisplaySerialNumber.argtypes = [ctypes.c_uint32]
cg.CGDisplaySerialNumber.restype = ctypes.c_uint32
active = {int(d) for d in ids[:count.value] if cg.CGDisplayIsActive(d)}
owned = int(sys.argv[1])
if owned == main or owned not in active:
    raise RuntimeError('owned virtual output is not a secondary active display')
print(json.dumps({'id': f'cg-{owned}-{cg.CGDisplaySerialNumber(owned)}'}))
`
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		out, err := exec.CommandContext(bounded, "/usr/bin/python3", "-c", script, owned).Output()
		if err == nil {
			var result struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(out, &result); err != nil || !capture.MacDisplayMatches(result.ID, owned) {
				t.Fatal("invalid owned virtual display topology metadata")
			}
			return result.ID
		}
		if !liveHelperPause(bounded, 100*time.Millisecond) {
			t.Fatal("could not resolve the owned virtual display without selecting a physical output")
		}
	}
}

func liveHelperH264ParameterSets(data []byte) bool {
	var sps, pps, idr bool
	for at := 0; at+3 < len(data); at++ {
		if data[at] != 0 || data[at+1] != 0 {
			continue
		}
		start := at + 3
		if data[at+2] == 0 && at+4 < len(data) && data[at+3] == 1 {
			start++
		} else if data[at+2] != 1 {
			continue
		}
		switch data[start] & 31 {
		case 7:
			sps = true
		case 8:
			pps = true
		case 5:
			idr = true
		}
	}
	return sps && pps && idr
}
