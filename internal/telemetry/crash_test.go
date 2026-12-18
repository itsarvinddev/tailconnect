package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseGoCrashSamples(t *testing.T) {
	cases := []struct {
		file   string
		kind   CrashKind
		class  string
		frames []string
	}{
		{
			file:  "trim-index.txt",
			kind:  CrashKindPanic,
			class: "runtime error: index out of range N with length N",
			frames: []string{
				"example.com/crashy/worker.(*Manager).Close@example.com/crashy/worker/worker.go:5",
				"main.main@example.com/crashy/main.go:14",
			},
		},
		{
			file:  "trim-custom.txt",
			kind:  CrashKindPanic,
			class: "panic",
			frames: []string{
				"example.com/crashy/worker.Custom@example.com/crashy/worker/worker.go:9",
				"main.main@example.com/crashy/main.go:18",
			},
		},
		{
			file:  "trim-nilmap.txt",
			kind:  CrashKindPanic,
			class: "panic",
			frames: []string{
				"example.com/crashy/worker.Deferred@example.com/crashy/worker/worker.go:23",
				"main.main@example.com/crashy/main.go:22",
			},
		},
		{
			file:  "trim-repanic.txt",
			kind:  CrashKindPanic,
			class: "runtime error: index out of range N with length N",
			frames: []string{
				"example.com/crashy/worker.Repanic.func1@example.com/crashy/worker/re.go:6",
				"panic@runtime/panic.go:859",
				"example.com/crashy/worker.(*Manager).Close@example.com/crashy/worker/worker.go:5",
				"example.com/crashy/worker.Repanic@example.com/crashy/worker/re.go:9",
				"main.main@example.com/crashy/main.go:22",
			},
		},
		{
			file:  "abs-nil.txt",
			kind:  CrashKindPanic,
			class: "runtime error: invalid memory address or nil pointer dereference",
			frames: []string{
				"example.com/crashy/worker.(*Manager).Nil@worker/worker.go:7",
				"main.main@crashy/main.go:16",
			},
		},
		{
			file:  "abs-maps.txt",
			kind:  CrashKindFatal,
			class: "concurrent map writes",
			frames: []string{
				"example.com/crashy/worker.Maps.func1@worker/worker.go:15",
			},
		},
		{
			file:  "abs-goroutine.txt",
			kind:  CrashKindPanic,
			class: "runtime error: index out of range N with length N",
			frames: []string{
				"example.com/crashy/worker.(*Manager).Close@worker/worker.go:5",
				"main.main.func1@crashy/main.go:25",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "crashes", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			got, ok := ParseGoCrash(string(raw))
			if !ok {
				t.Fatal("crash output not recognised")
			}
			if got.Kind != tc.kind || got.ErrorClass != tc.class {
				t.Fatalf("kind/class = %q/%q, want %q/%q", got.Kind, got.ErrorClass, tc.kind, tc.class)
			}
			if !reflect.DeepEqual(got.Frames, tc.frames) {
				t.Fatalf("frames:\n got %q\nwant %q", got.Frames, tc.frames)
			}
			if strings.Contains(strings.Join(got.Frames, " "), "/home/") || strings.Contains(got.ErrorClass, "hunter2") {
				t.Fatalf("private data leaked: %q %q", got.ErrorClass, got.Frames)
			}
			ev := Event{
				SchemaVersion: SchemaVersion, Type: EventCrash, InstallHash: strings.Repeat("a", 64),
				OS: "linux", Arch: "amd64", AppVersion: "1.2.3", Day: "2026-12-18",
				Component: ComponentAgent, Kind: got.Kind, ErrorClass: got.ErrorClass, Frames: got.Frames,
				Fingerprint: CrashFingerprint(ComponentAgent, got.Kind, got.ErrorClass, got.Frames),
			}
			if err := ev.Validate(); err != nil {
				t.Fatalf("parsed crash does not validate: %v", err)
			}
		})
	}
}

func TestParseGoCrashWindowsPaths(t *testing.T) {
	out := "fatal error: all goroutines are asleep - deadlock!\n\ngoroutine 1 [chan receive]:\n" +
		"main.main()\n\tC:/Users/somebody/src/app/main.go:12 +0x2a\n"
	got, ok := ParseGoCrash(out)
	if !ok {
		t.Fatal("not parsed")
	}
	if got.ErrorClass != "all goroutines are asleep - deadlock" {
		t.Fatalf("class = %q", got.ErrorClass)
	}
	if want := []string{"main.main@app/main.go:12"}; !reflect.DeepEqual(got.Frames, want) {
		t.Fatalf("frames = %q", got.Frames)
	}
	if _, ok := ParseGoCrash("just a log line\n"); ok {
		t.Fatal("non-crash output parsed as crash")
	}
}

func TestGoErrorClassRules(t *testing.T) {
	cases := map[string]string{
		"runtime error: slice bounds out of range [:12] with capacity 4": "runtime error: slice bounds out of range :N with capacity N",
		"runtime error: hash of unhashable type map[string]int":          "runtime error: hash of unhashable type map int",
		`runtime error: makeslice: len out of range "secret"`:            "runtime error: makeslice: len out of range",
		"secret user text 1234":                                          "panic",
		"runtime error: integer divide by zero [recovered]":              "runtime error: integer divide by zero",
	}
	for in, want := range cases {
		if got := GoErrorClass(CrashKindPanic, in); got != want {
			t.Errorf("GoErrorClass(%q) = %q, want %q", in, got, want)
		}
	}
	if got := GoErrorClass(CrashKindFatal, "runtime: out of memory: cannot allocate 8192-byte block (3997696 in use)"); got != "runtime: out of memory: cannot allocate N-byte block (N in use)" {
		t.Errorf("fatal class = %q", got)
	}
	if got := GoErrorClass(CrashKindFatal, "€€€"); got != "fatal" {
		t.Errorf("empty fatal class = %q", got)
	}
}

func TestJSSanitizers(t *testing.T) {
	if JSErrorClass("TypeError") != "TypeError" || JSErrorClass("Custom Error!") != "Error" || JSErrorClass("") != "Error" {
		t.Fatal("JSErrorClass rule broken")
	}
	cases := map[string]string{
		"onClick@index-B2x9k.js:1:4567":                                     "onClick@index-B2x9k.js:1:4567",
		"onClick@https://host.tail1234.ts.net/assets/index-B2x9k.js:1:4567": "onClick@index-B2x9k.js:1:4567",
		"@index.js:3:4":                      "?@index.js:3:4",
		"https://evil.example/x@main.js:1:2": "?@main.js:1:2",
		"handle click@a.js?v=1#x":            "handle?click@a.js",
	}
	for in, want := range cases {
		if got := SanitizeJSFrame(in); got != want {
			t.Errorf("SanitizeJSFrame(%q) = %q, want %q", in, got, want)
		}
	}
	long := strings.Repeat("a", 400) + "@x.js:1:1"
	if got := SanitizeJSFrame(long); len(got) != MaxCrashFrameLen {
		t.Fatalf("frame not truncated: %d", len(got))
	}
	many := make([]string, 40)
	for i := range many {
		many[i] = "f@a.js:1:1"
	}
	if got := SanitizeJSFrames(many); len(got) != MaxCrashFrames {
		t.Fatalf("frames not capped: %d", len(got))
	}
}

func TestCrashFingerprint(t *testing.T) {
	fp := CrashFingerprint(ComponentWeb, CrashKindJSError, "TypeError", []string{"a@b.js:1:2", "c@d.js:3:4"})
	if !fingerprintPattern.MatchString(fp) {
		t.Fatalf("fingerprint %q", fp)
	}
	if fp == CrashFingerprint(ComponentWeb, CrashKindJSRejection, "TypeError", []string{"a@b.js:1:2", "c@d.js:3:4"}) {
		t.Fatal("fingerprint ignores kind")
	}
	if fp != CrashFingerprint(ComponentWeb, CrashKindJSError, "TypeError", []string{"a@b.js:1:2", "c@d.js:3:4"}) {
		t.Fatal("fingerprint not stable")
	}
}

func TestCrashEventValidation(t *testing.T) {
	base := func() Event {
		ev := Event{
			SchemaVersion: SchemaVersion, Type: EventCrash, InstallHash: strings.Repeat("b", 64),
			OS: "darwin", Arch: "arm64", AppVersion: "1.0.0", Day: "2026-12-18",
			Component: ComponentWeb, Kind: CrashKindJSError, ErrorClass: "TypeError",
			Frames: []string{"f@a.js:1:2"},
		}
		ev.Fingerprint = CrashFingerprint(ev.Component, ev.Kind, ev.ErrorClass, ev.Frames)
		return ev
	}
	if err := base().Validate(); err != nil {
		t.Fatalf("valid crash rejected: %v", err)
	}
	mutations := map[string]func(*Event){
		"component":      func(e *Event) { e.Component = "server" },
		"kind mismatch":  func(e *Event) { e.Kind = CrashKindPanic },
		"class chars":    func(e *Event) { e.ErrorClass = "bad\"class" },
		"no frames":      func(e *Event) { e.Frames = nil },
		"frame space":    func(e *Event) { e.Frames = []string{"a b@x.js:1:1"} },
		"too many":       func(e *Event) { e.Frames = make([]string, 17) },
		"fingerprint":    func(e *Event) { e.Fingerprint = "0000000000000000" },
		"session fields": func(e *Event) { e.Mode = SessionModeOwnDevice },
	}
	for name, mutate := range mutations {
		ev := base()
		mutate(&ev)
		if err := ev.Validate(); err == nil {
			t.Errorf("%s: invalid crash accepted", name)
		}
	}
	hb := Event{SchemaVersion: SchemaVersion, Type: EventHeartbeat, InstallHash: strings.Repeat("b", 64), OS: "linux", Arch: "amd64", AppVersion: "1.0.0", Day: "2026-12-18", Kind: CrashKindPanic}
	if err := hb.Validate(); err == nil {
		t.Fatal("heartbeat with crash field accepted")
	}

	raw, err := json.Marshal(base())
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	_ = json.Unmarshal(raw, &keys)
	want := []string{"app_version", "arch", "component", "day", "error_class", "fingerprint", "frames", "install_hash", "kind", "os", "schema_version", "type"}
	if len(keys) != len(want) {
		t.Fatalf("crash payload keys = %v", keys)
	}
	for _, k := range want {
		if _, ok := keys[k]; !ok {
			t.Fatalf("missing key %q in %s", k, raw)
		}
	}
}

func newCrashTestClient(t *testing.T, statePath string, rep Reporter, now *time.Time, enabled bool) *Client {
	t.Helper()
	c, err := NewClient(ClientConfig{
		StatePath:      statePath,
		DefaultEnabled: enabled,
		AppVersion:     "1.4.0",
		OS:             "linux",
		Arch:           "amd64",
		Reporter:       rep,
		Now:            func() time.Time { return *now },
		Getenv:         func(string) string { return "" },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func webReport(frame string) CrashReport {
	return CrashReport{Component: ComponentWeb, Kind: CrashKindJSError, ErrorClass: "TypeError", Frames: []string{frame}}
}

func TestSendCrashThrottlePersistsAcrossRestarts(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "telemetry.json")
	rep := &recordingReporter{}
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	ctx := context.Background()

	c := newCrashTestClient(t, statePath, rep, &now, true)
	if sent, err := c.SendCrash(ctx, webReport("a@x.js:1:1")); !sent || err != nil {
		t.Fatalf("first crash sent=%v err=%v", sent, err)
	}
	if sent, _ := c.SendCrash(ctx, webReport("a@x.js:1:1")); sent {
		t.Fatal("duplicate fingerprint sent twice on the same day")
	}
	_ = c.Close()

	c2 := newCrashTestClient(t, statePath, rep, &now, true)
	if sent, _ := c2.SendCrash(ctx, webReport("a@x.js:1:1")); sent {
		t.Fatal("duplicate fingerprint sent after restart")
	}
	for i := 2; i <= MaxCrashEventsPerDay; i++ {
		if sent, err := c2.SendCrash(ctx, webReport("f@x.js:"+string(rune('a'+i))+":1")); !sent || err != nil {
			t.Fatalf("crash %d sent=%v err=%v", i, sent, err)
		}
	}
	if sent, _ := c2.SendCrash(ctx, webReport("over@x.js:1:1")); sent {
		t.Fatal("daily crash cap exceeded")
	}

	now = now.Add(24 * time.Hour)
	if sent, err := c2.SendCrash(ctx, webReport("a@x.js:1:1")); !sent || err != nil {
		t.Fatalf("crash on next day sent=%v err=%v", sent, err)
	}
	raw, _ := os.ReadFile(statePath)
	var st persistedState
	_ = json.Unmarshal(raw, &st)
	if st.CrashDay != "2026-12-19" || st.CrashCount != 1 || len(st.CrashSent) != 1 {
		t.Fatalf("old throttle entries not pruned: %+v", st)
	}

	events := rep.Events()
	if len(events) != MaxCrashEventsPerDay+1 {
		t.Fatalf("reported %d events", len(events))
	}
	for _, ev := range events {
		if err := ev.Validate(); err != nil {
			t.Fatalf("reported invalid event: %v", err)
		}
	}
}

func TestSendCrashFailureReleasesSlotAndHonoursOptOut(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "telemetry.json")
	rep := &recordingReporter{failErr: errors.New("offline")}
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	c := newCrashTestClient(t, statePath, rep, &now, true)
	if sent, err := c.SendCrash(context.Background(), webReport("a@x.js:1:1")); sent || err == nil {
		t.Fatalf("failed delivery sent=%v err=%v", sent, err)
	}
	rep.mu.Lock()
	rep.failErr = nil
	rep.mu.Unlock()
	if sent, err := c.SendCrash(context.Background(), webReport("a@x.js:1:1")); !sent || err != nil {
		t.Fatalf("retry after failure sent=%v err=%v", sent, err)
	}

	off := newCrashTestClient(t, filepath.Join(t.TempDir(), "telemetry.json"), rep, &now, false)
	if off.RecordCrash(webReport("b@x.js:1:1")) {
		t.Fatal("crash accepted while telemetry disabled")
	}
	locked, err := NewClient(ClientConfig{
		DefaultEnabled: true, AppVersion: "1.0.0", Reporter: rep,
		Getenv: func(k string) string {
			if k == "DO_NOT_TRACK" {
				return "1"
			}
			return ""
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locked.Close() }()
	if locked.RecordCrash(webReport("c@x.js:1:1")) {
		t.Fatal("crash accepted under DO_NOT_TRACK")
	}
}

func TestStatusSampleCrashValidates(t *testing.T) {
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	c := newCrashTestClient(t, "", &recordingReporter{}, &now, true)
	if err := c.Status().SampleCrash.Validate(); err != nil {
		t.Fatalf("sample crash invalid: %v", err)
	}
}

func TestCaptureCrashesRotatesAndReports(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "telemetry.json")
	crashPath := CrashLogPath(statePath, ComponentDesktop)
	if crashPath != filepath.Join(dir, "crash-desktop.log") {
		t.Fatalf("crash path = %q", crashPath)
	}
	sample, err := os.ReadFile(filepath.Join("testdata", "crashes", "abs-nil.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(crashPath, sample, 0o600); err != nil {
		t.Fatal(err)
	}

	rep := &recordingReporter{}
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	c := newCrashTestClient(t, statePath, rep, &now, true)
	var outputs []string
	c.captureCrashes(crashPath, ComponentDesktop, func(f *os.File) error {
		outputs = append(outputs, f.Name())
		return nil
	})
	if len(outputs) != 1 || outputs[0] != crashPath {
		t.Fatalf("crash output set to %q", outputs)
	}
	if info, err := os.Stat(crashPath); err != nil || info.Size() != 0 {
		t.Fatalf("fresh crash log not empty: %v", err)
	}
	if _, err := os.Stat(crashPath + ".prev"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("previous crash log not removed: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for len(rep.Events()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	events := rep.Events()
	if len(events) != 1 {
		t.Fatalf("expected one crash event, got %d", len(events))
	}
	ev := events[0]
	if ev.Component != ComponentDesktop || ev.Kind != CrashKindPanic || ev.ErrorClass != "runtime error: invalid memory address or nil pointer dereference" {
		t.Fatalf("unexpected crash event %+v", ev)
	}

	c.captureCrashes(crashPath, ComponentDesktop, func(*os.File) error { return nil })
	time.Sleep(20 * time.Millisecond)
	if len(rep.Events()) != 1 {
		t.Fatal("empty crash log produced a report")
	}
}
