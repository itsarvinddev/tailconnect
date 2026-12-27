package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recordingReporter struct {
	mu      sync.Mutex
	events  []Event
	failErr error
	delay   time.Duration
}

func (r *recordingReporter) Name() string     { return "recording" }
func (r *recordingReporter) Endpoint() string { return "https://example.test/v1/event" }
func (r *recordingReporter) Close() error     { return nil }

func (r *recordingReporter) Report(ctx context.Context, ev Event) error {
	if r.delay > 0 {
		select {
		case <-time.After(r.delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failErr != nil {
		return r.failErr
	}
	r.events = append(r.events, ev)
	return nil
}

func (r *recordingReporter) Events() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Event, len(r.events))
	copy(out, r.events)
	return out
}

func TestMonthlyHashRotationAndFilePermissions(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "telemetry.json")

	dec1 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	dec31 := time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC)
	jan1 := time.Date(2027, 1, 1, 0, 0, 1, 0, time.UTC)

	now := dec1
	c, err := NewClient(ClientConfig{
		StatePath:      statePath,
		DefaultEnabled: true,
		AppVersion:     "0.2.0",
		Now:            func() time.Time { return now },
		Getenv:         func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	defer func() { _ = c.Close() }()

	if runtime.GOOS != "windows" {
		info, err := os.Stat(statePath)
		if err != nil {
			t.Fatalf("stat telemetry state: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected telemetry state file mode 0600, got %04o", perm)
		}
	}

	h1 := c.Status().SampleHeartbeat.InstallHash
	now = dec31
	h2 := c.Status().SampleHeartbeat.InstallHash
	now = jan1
	h3 := c.Status().SampleHeartbeat.InstallHash

	if h1 != h2 {
		t.Fatalf("expected same monthly hash within December: %s != %s", h1, h2)
	}
	if h1 == h3 {
		t.Fatalf("expected hash to rotate on new UTC month, both were %s", h1)
	}
	if !hex64Pattern.MatchString(h1) || !hex64Pattern.MatchString(h3) {
		t.Fatalf("invalid hash format: %q / %q", h1, h3)
	}
}

func TestDailyThrottlePersistenceAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "telemetry.json")
	rep := &recordingReporter{}
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	newTestClient := func() *Client {
		c, err := NewClient(ClientConfig{
			StatePath:      statePath,
			DefaultEnabled: true,
			AppVersion:     "0.1.0",
			OS:             "linux",
			Arch:           "amd64",
			Reporter:       rep,
			Now:            func() time.Time { return now },
			Getenv:         func(string) string { return "" },
		})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}
		return c
	}

	c1 := newTestClient()
	sent, err := c1.SendHeartbeat(context.Background())
	if err != nil || !sent {
		t.Fatalf("first SendHeartbeat = (%v, %v), want (true, nil)", sent, err)
	}
	sent, err = c1.SendHeartbeat(context.Background())
	if err != nil || sent {
		t.Fatalf("second SendHeartbeat = (%v, %v), want (false, nil)", sent, err)
	}
	_ = c1.Close()

	now = now.Add(6 * time.Hour)
	c2 := newTestClient()
	sent, err = c2.SendHeartbeat(context.Background())
	if err != nil || sent {
		t.Fatalf("restart same day SendHeartbeat = (%v, %v), want (false, nil)", sent, err)
	}
	_ = c2.Close()

	now = time.Date(2026, 12, 10, 0, 1, 0, 0, time.UTC)
	c3 := newTestClient()
	sent, err = c3.SendHeartbeat(context.Background())
	if err != nil || !sent {
		t.Fatalf("next day SendHeartbeat = (%v, %v), want (true, nil)", sent, err)
	}
	_ = c3.Close()

	events := rep.Events()
	if len(events) != 2 {
		t.Fatalf("expected exactly 2 heartbeats across 2 days, got %d", len(events))
	}
	if events[0].Day != "2026-12-09" || events[1].Day != "2026-12-10" {
		t.Fatalf("unexpected heartbeat days: %q, %q", events[0].Day, events[1].Day)
	}
	if events[0].InstallHash != events[1].InstallHash {
		t.Fatal("expected same monthly hash across consecutive days in same month")
	}
}

func TestOfflineFailureDoesNotSuppressRetry(t *testing.T) {
	dir := t.TempDir()
	rep := &recordingReporter{failErr: errors.New("network unreachable")}
	c, err := NewClient(ClientConfig{
		StatePath:      filepath.Join(dir, "telemetry.json"),
		DefaultEnabled: true,
		AppVersion:     "0.1.0",
		Reporter:       rep,
		Getenv:         func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	defer func() { _ = c.Close() }()

	if sent, err := c.SendHeartbeat(context.Background()); err == nil || sent {
		t.Fatalf("expected failure when offline, got (%v, %v)", sent, err)
	}
	if c.Status().LastHeartbeatDay != "" {
		t.Fatalf("expected empty LastHeartbeatDay after failed send, got %q", c.Status().LastHeartbeatDay)
	}

	rep.mu.Lock()
	rep.failErr = nil
	rep.mu.Unlock()

	if sent, err := c.SendHeartbeat(context.Background()); err != nil || !sent {
		t.Fatalf("expected retry to succeed, got (%v, %v)", sent, err)
	}
	if len(rep.Events()) != 1 {
		t.Fatalf("expected 1 delivered heartbeat, got %d", len(rep.Events()))
	}
}

func TestDoNotTrackAndNoTelemetryEnvOptOut(t *testing.T) {
	cases := []struct {
		name       string
		env        map[string]string
		wantLocked bool
		wantReason string
	}{
		{
			name:       "DO_NOT_TRACK=1 locks off",
			env:        map[string]string{"DO_NOT_TRACK": "1"},
			wantLocked: true,
			wantReason: "DO_NOT_TRACK",
		},
		{
			name:       "DO_NOT_TRACK=true locks off",
			env:        map[string]string{"DO_NOT_TRACK": "true"},
			wantLocked: true,
			wantReason: "DO_NOT_TRACK",
		},
		{
			name:       "DO_NOT_TRACK=0 does not lock",
			env:        map[string]string{"DO_NOT_TRACK": "0"},
			wantLocked: false,
			wantReason: "",
		},
		{
			name:       "TAILCONNECT_NO_TELEMETRY=1 locks off",
			env:        map[string]string{"TAILCONNECT_NO_TELEMETRY": "1"},
			wantLocked: true,
			wantReason: "TAILCONNECT_NO_TELEMETRY",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := &recordingReporter{}
			c, err := NewClient(ClientConfig{
				StatePath:      filepath.Join(t.TempDir(), "telemetry.json"),
				DefaultEnabled: true,
				AppVersion:     "0.1.0",
				Reporter:       rep,
				Getenv:         func(k string) string { return tc.env[k] },
			})
			if err != nil {
				t.Fatalf("NewClient failed: %v", err)
			}
			defer func() { _ = c.Close() }()

			st := c.Status()
			if st.LockedByEnv != tc.wantLocked || st.LockReason != tc.wantReason {
				t.Fatalf("Status lock = (%v, %q), want (%v, %q)", st.LockedByEnv, st.LockReason, tc.wantLocked, tc.wantReason)
			}

			if tc.wantLocked {
				if c.Enabled() {
					t.Fatal("expected Enabled()=false when locked by env")
				}
				if _, err := c.SetEnabled(true); !errors.Is(err, ErrLockedByEnv) {
					t.Fatalf("expected ErrLockedByEnv on SetEnabled(true), got %v", err)
				}
				sent, err := c.SendHeartbeat(context.Background())
				if err != nil || sent {
					t.Fatalf("expected suppressed heartbeat, got (%v, %v)", sent, err)
				}
				sent, err = c.SendSessionEnd(context.Background(), SessionSummary{
					Mode:         SessionModeOwnDevice,
					Connection:   ConnectionP2PDirect,
					Participants: 2,
					Duration:     10 * time.Minute,
				})
				if err != nil || sent {
					t.Fatalf("expected suppressed session_end, got (%v, %v)", sent, err)
				}
				if len(rep.Events()) != 0 {
					t.Fatalf("expected 0 events under opt-out, got %d", len(rep.Events()))
				}
			} else if !c.Enabled() {
				t.Fatal("expected Enabled()=true when not opted out")
			}
		})
	}
}

func TestSettingsTogglePersistsAcrossRestarts(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "telemetry.json")
	rep := &recordingReporter{}

	c1, err := NewClient(ClientConfig{
		StatePath:      statePath,
		DefaultEnabled: false,
		AppVersion:     "0.1.0-dev",
		Reporter:       rep,
		Getenv:         func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	if c1.Enabled() {
		t.Fatal("expected telemetry disabled by default")
	}
	if _, err := c1.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled(true) failed: %v", err)
	}
	_ = c1.Close()

	c2, err := NewClient(ClientConfig{
		StatePath:      statePath,
		DefaultEnabled: false,
		AppVersion:     "0.1.0-dev",
		Reporter:       rep,
		Getenv:         func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewClient reload failed: %v", err)
	}
	defer func() { _ = c2.Close() }()

	if !c2.Enabled() {
		t.Fatal("expected persisted enabled=true after reload")
	}
	if _, err := c2.SetEnabled(false); err != nil {
		t.Fatalf("SetEnabled(false) failed: %v", err)
	}
	if c2.Enabled() {
		t.Fatal("expected disabled after SetEnabled(false)")
	}
}

func TestSessionEndBucketingAndValidation(t *testing.T) {
	if got := BucketParticipants(2); got != Participants2 {
		t.Fatalf("BucketParticipants(2) = %q", got)
	}
	if got := BucketParticipants(4); got != Participants3To4 {
		t.Fatalf("BucketParticipants(4) = %q", got)
	}
	if got := BucketParticipants(6); got != Participants5To6 {
		t.Fatalf("BucketParticipants(6) = %q", got)
	}
	if got := BucketParticipants(8); got != Participants7Plus {
		t.Fatalf("BucketParticipants(8) = %q", got)
	}

	if got := BucketDuration(2 * time.Minute); got != DurationLt5m {
		t.Fatalf("BucketDuration(2m) = %q", got)
	}
	if got := BucketDuration(15 * time.Minute); got != Duration5mTo30m {
		t.Fatalf("BucketDuration(15m) = %q", got)
	}
	if got := BucketDuration(90 * time.Minute); got != Duration30mTo2h {
		t.Fatalf("BucketDuration(90m) = %q", got)
	}
	if got := BucketDuration(3 * time.Hour); got != DurationGt2h {
		t.Fatalf("BucketDuration(3h) = %q", got)
	}

	rep := &recordingReporter{}
	c, err := NewClient(ClientConfig{
		DefaultEnabled: true,
		AppVersion:     "v0.3.1",
		OS:             "darwin",
		Arch:           "arm64",
		Reporter:       rep,
		Getenv:         func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	defer func() { _ = c.Close() }()

	sent, err := c.SendSessionEnd(context.Background(), SessionSummary{
		Mode:         SessionModeGroupMeet,
		Connection:   ConnectionDERPRelay,
		Participants: 5,
		Duration:     42 * time.Minute,
	})
	if err != nil || !sent {
		t.Fatalf("SendSessionEnd = (%v, %v), want (true, nil)", sent, err)
	}

	events := rep.Events()
	if len(events) != 1 {
		t.Fatalf("expected 1 session event, got %d", len(events))
	}
	ev := events[0]
	if ev.Type != EventSessionEnd || ev.Mode != SessionModeGroupMeet || ev.Connection != ConnectionDERPRelay {
		t.Fatalf("unexpected event: %+v", ev)
	}
	if ev.ParticipantsBucket != Participants5To6 || ev.DurationBucket != Duration30mTo2h {
		t.Fatalf("unexpected buckets: %+v", ev)
	}
	if ev.AppVersion != "0.3.1" || ev.OS != "darwin" || ev.Arch != "arm64" {
		t.Fatalf("unexpected metadata: %+v", ev)
	}

	bad := ev
	bad.Type = EventHeartbeat
	if err := bad.Validate(); err == nil {
		t.Fatal("expected heartbeat with session fields to fail validation")
	}
	bad2 := ev
	bad2.InstallHash = "not-a-sha256-email@example.com"
	if err := bad2.Validate(); err == nil {
		t.Fatal("expected invalid install_hash to fail validation")
	}
}

func TestWorkerReporterAndPostHogReporterHTTP(t *testing.T) {
	var workerBody map[string]any
	workerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("worker method = %s, want POST", r.Method)
		}
		if err := json.NewDecoder(r.Body).Decode(&workerBody); err != nil {
			t.Errorf("decode worker body: %v", err)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer workerSrv.Close()

	var phBody struct {
		APIKey     string         `json:"api_key"`
		Event      string         `json:"event"`
		DistinctID string         `json:"distinct_id"`
		Properties map[string]any `json:"properties"`
	}
	phSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/capture/" {
			t.Errorf("posthog path = %s, want /capture/", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&phBody); err != nil {
			t.Errorf("decode posthog body: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer phSrv.Close()

	workerRep := NewWorkerReporter(WorkerReporterConfig{
		Endpoint:   workerSrv.URL,
		AppVersion: "0.1.0",
	})
	phRep, err := NewPostHogReporter(PostHogReporterConfig{
		APIKey:     "phc_test_key_123",
		Host:       phSrv.URL,
		AppVersion: "0.1.0",
	})
	if err != nil {
		t.Fatalf("NewPostHogReporter failed: %v", err)
	}
	if phRep.Endpoint() != phSrv.URL+"/capture/" {
		t.Fatalf("PostHog Endpoint() leaked key or wrong URL: %q", phRep.Endpoint())
	}

	multi := NewMultiReporter(workerRep, phRep)
	hash := DeriveMonthlyHash("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC))
	ev := Event{
		SchemaVersion:      SchemaVersion,
		Type:               EventSessionEnd,
		InstallHash:        hash,
		OS:                 "linux",
		Arch:               "amd64",
		AppVersion:         "0.1.0",
		Day:                "2026-12-09",
		Mode:               SessionModeMeetGuest,
		Connection:         ConnectionP2PDirect,
		ParticipantsBucket: Participants2,
		DurationBucket:     Duration5mTo30m,
	}

	if err := multi.Report(context.Background(), ev); err != nil {
		t.Fatalf("MultiReporter.Report failed: %v", err)
	}

	if workerBody["type"] != "session_end" || workerBody["connection"] != "p2p_direct" {
		t.Fatalf("unexpected worker payload: %#v", workerBody)
	}
	if phBody.APIKey != "phc_test_key_123" || phBody.Event != "tailassist_session_end" || phBody.DistinctID != hash {
		t.Fatalf("unexpected posthog envelope: %+v", phBody)
	}
	if phBody.Properties["$process_person_profile"] != false {
		t.Fatalf("expected $process_person_profile=false, got %#v", phBody.Properties["$process_person_profile"])
	}
	if phBody.Properties["$geoip_disable"] != true {
		t.Fatalf("expected $geoip_disable=true, got %#v", phBody.Properties["$geoip_disable"])
	}
}

func TestAsyncTriggerDoesNotBlockCloseAndConcurrentHeartbeatSingleSends(t *testing.T) {
	stalled := make(chan struct{})
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stalled:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer slowSrv.Close()
	defer close(stalled)

	cSlow, err := NewClient(ClientConfig{
		DefaultEnabled: true,
		AppVersion:     "0.1.0",
		Reporter: NewWorkerReporter(WorkerReporterConfig{
			Endpoint:   slowSrv.URL,
			AppVersion: "0.1.0",
		}),
		Timeout: 5 * time.Second,
		Getenv:  func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}

	start := time.Now()
	cSlow.TriggerHeartbeat()
	time.Sleep(15 * time.Millisecond)
	_ = cSlow.Close()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Close() took too long (%v) on stalled network", elapsed)
	}

	var calls atomic.Int32
	rep := &recordingReporter{delay: 20 * time.Millisecond}
	cConc, err := NewClient(ClientConfig{
		StatePath:      filepath.Join(t.TempDir(), "telemetry.json"),
		DefaultEnabled: true,
		AppVersion:     "0.1.0",
		Reporter:       rep,
		Getenv:         func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	defer func() { _ = cConc.Close() }()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if sent, err := cConc.SendHeartbeat(context.Background()); err == nil && sent {
				calls.Add(1)
			}
		}()
	}
	wg.Wait()

	if calls.Load() != 1 || len(rep.Events()) != 1 {
		t.Fatalf("expected exactly 1 heartbeat under concurrency, calls=%d events=%d", calls.Load(), len(rep.Events()))
	}
}

func TestInstallChoiceIsAppliedOnceAndRemoved(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "telemetry.json")
	choicePath := filepath.Join(dir, InstallChoiceFileName)
	open := func(defaultEnabled bool) *Client {
		t.Helper()
		c, err := NewClient(ClientConfig{
			StatePath:      statePath,
			DefaultEnabled: defaultEnabled,
			AppVersion:     "0.1.0-dev",
			Reporter:       &recordingReporter{},
			Getenv:         func(string) string { return "" },
		})
		if err != nil {
			t.Fatalf("NewClient failed: %v", err)
		}
		return c
	}
	choose := func(value string) {
		t.Helper()
		if err := os.WriteFile(choicePath, []byte(value), 0o600); err != nil {
			t.Fatalf("write install choice: %v", err)
		}
	}

	choose("off\r\n")
	c1 := open(true)
	if c1.Enabled() {
		t.Fatal("expected the installer's off choice to disable reporting on a fresh profile")
	}
	hash := c1.Status().InstallHashPreview
	_ = c1.Close()
	if _, err := os.Stat(choicePath); !os.IsNotExist(err) {
		t.Fatalf("expected the install choice file to be removed, stat err=%v", err)
	}

	c2 := open(true)
	if c2.Enabled() {
		t.Fatal("expected the off choice to persist after the choice file is gone")
	}
	if _, err := c2.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled(true) failed: %v", err)
	}
	_ = c2.Close()

	choose("garbage")
	c3 := open(false)
	if !c3.Enabled() {
		t.Fatal("expected an unreadable choice to leave the saved preference alone")
	}
	if got := c3.Status().InstallHashPreview; got != hash {
		t.Fatalf("expected the installation hash to survive an install choice, got %q want %q", got, hash)
	}
	_ = c3.Close()
	if _, err := os.Stat(choicePath); !os.IsNotExist(err) {
		t.Fatalf("expected the unreadable choice file to be removed, stat err=%v", err)
	}

	choose("ON")
	c4 := open(false)
	defer func() { _ = c4.Close() }()
	if !c4.Enabled() {
		t.Fatal("expected the installer's on choice to enable reporting")
	}
}

func TestInstallChoiceWrittenToTheLegacySettingsFolderIsApplied(t *testing.T) {
	base := t.TempDir()
	profile := filepath.Join(base, "tailconnect")
	legacy := filepath.Join(base, "tailassist")
	for _, dir := range []string{profile, legacy} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	choicePath := filepath.Join(legacy, InstallChoiceFileName)
	if err := os.WriteFile(choicePath, []byte("off\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := NewClient(ClientConfig{
		StatePath:      filepath.Join(profile, "telemetry.json"),
		DefaultEnabled: true,
		AppVersion:     "0.1.0-dev",
		Reporter:       &recordingReporter{},
		Getenv:         func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	defer c.Close()
	if c.Enabled() {
		t.Fatal("an off choice written to the legacy settings folder left reporting on")
	}
	if _, err := os.Stat(choicePath); !os.IsNotExist(err) {
		t.Fatalf("the legacy install choice file was not removed, stat err=%v", err)
	}
}

func TestInstallChoiceInAnUnrelatedSiblingFolderIsIgnored(t *testing.T) {
	base := t.TempDir()
	profile := filepath.Join(base, "custom-profile")
	legacy := filepath.Join(base, "tailassist")
	for _, dir := range []string{profile, legacy} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	choicePath := filepath.Join(legacy, InstallChoiceFileName)
	if err := os.WriteFile(choicePath, []byte("off"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := NewClient(ClientConfig{
		StatePath:      filepath.Join(profile, "telemetry.json"),
		DefaultEnabled: true,
		AppVersion:     "0.1.0-dev",
		Reporter:       &recordingReporter{},
		Getenv:         func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	defer c.Close()
	if !c.Enabled() {
		t.Fatal("a custom profile picked up a choice file from another folder")
	}
	if _, err := os.Stat(choicePath); err != nil {
		t.Fatalf("the other folder's choice file was touched: %v", err)
	}
}
