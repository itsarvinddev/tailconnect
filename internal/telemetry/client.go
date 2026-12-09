package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

// ErrLockedByEnv is returned when attempting to enable telemetry while
// DO_NOT_TRACK=1 or TAILASSIST_NO_TELEMETRY=1 is active in the environment.
var ErrLockedByEnv = errors.New("telemetry is disabled by environment variable")

// EnvOptOut checks standard privacy environment opt-outs unconditionally.
// It honors DO_NOT_TRACK and TAILASSIST_NO_TELEMETRY.
func EnvOptOut(getenv func(string) string) (bool, string) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if isTruthyEnv(getenv("DO_NOT_TRACK")) {
		return true, "DO_NOT_TRACK"
	}
	if isTruthyEnv(getenv("TAILASSIST_NO_TELEMETRY")) {
		return true, "TAILASSIST_NO_TELEMETRY"
	}
	return false, ""
}

func isTruthyEnv(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// ClientConfig configures the privacy-first telemetry client.
type ClientConfig struct {
	StatePath      string
	DefaultEnabled bool
	AppVersion     string
	OS             string
	Arch           string
	Reporter       Reporter
	Timeout        time.Duration
	Now            func() time.Time
	Getenv         func(string) string
	Logger         *slog.Logger
}

// Client manages rotating monthly hashes, local daily heartbeat throttling,
// opt-out preference persistence, and non-blocking async event delivery.
type Client struct {
	mu                sync.Mutex
	store             *stateStore
	state             persistedState
	defaultEnabled    bool
	appVersion        string
	osName            string
	archName          string
	reporter          Reporter
	timeout           time.Duration
	now               func() time.Time
	getenv            func(string) string
	logger            *slog.Logger
	heartbeatInFlight bool

	baseCtx context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	closed  bool
}

// NewClient initializes a telemetry Client, loading or creating the 0600 local
// state file for the rotating seed and daily throttle marker.
func NewClient(cfg ClientConfig) (*Client, error) {
	store := newStateStore(cfg.StatePath)
	st, err := store.loadOrInit()
	if err != nil {
		return nil, err
	}

	rep := cfg.Reporter
	if rep == nil {
		rep = NoopReporter{}
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	getenv := cfg.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}

	osName := cfg.OS
	if osName == "" {
		osName = runtime.GOOS
	}
	archName := cfg.Arch
	if archName == "" {
		archName = runtime.GOARCH
	}

	baseCtx, cancel := context.WithCancel(context.Background())

	return &Client{
		store:          store,
		state:          st,
		defaultEnabled: cfg.DefaultEnabled,
		appVersion:     SanitizeVersion(cfg.AppVersion),
		osName:         NormalizeOS(osName),
		archName:       NormalizeArch(archName),
		reporter:       rep,
		timeout:        timeout,
		now:            nowFn,
		getenv:         getenv,
		logger:         cfg.Logger,
		baseCtx:        baseCtx,
		cancel:         cancel,
	}, nil
}

// Enabled reports whether telemetry is currently active, unconditionally
// respecting DO_NOT_TRACK and TAILASSIST_NO_TELEMETRY.
func (c *Client) Enabled() bool {
	if locked, _ := EnvOptOut(c.getenv); locked {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state.Enabled != nil {
		return *c.state.Enabled
	}
	return c.defaultEnabled
}

// SetEnabled persists the user's Settings toggle preference to disk (0600).
// Attempting to enable while DO_NOT_TRACK or TAILASSIST_NO_TELEMETRY is active
// returns ErrLockedByEnv.
func (c *Client) SetEnabled(enabled bool) (Status, error) {
	if locked, _ := EnvOptOut(c.getenv); locked && enabled {
		return c.Status(), ErrLockedByEnv
	}

	c.mu.Lock()
	val := enabled
	prev := c.state.Enabled
	c.state.Enabled = &val
	if err := c.store.save(c.state); err != nil {
		c.state.Enabled = prev
		c.mu.Unlock()
		return Status{}, err
	}
	c.mu.Unlock()

	return c.Status(), nil
}

// Status returns a transparent snapshot of telemetry state and exact sample
// payloads for display in the Settings UI.
func (c *Client) Status() Status {
	locked, reason := EnvOptOut(c.getenv)

	c.mu.Lock()
	now := c.now().UTC()
	seed := c.state.Seed
	lastDay := c.state.LastHeartbeatDay
	enabled := c.defaultEnabled
	if c.state.Enabled != nil {
		enabled = *c.state.Enabled
	}
	c.mu.Unlock()

	if locked {
		enabled = false
	}

	hash := DeriveMonthlyHash(seed, now)
	day := now.Format("2006-01-02")
	preview := hash
	if len(preview) > 12 {
		preview = preview[:12] + "..."
	}

	sampleHeartbeat := Event{
		SchemaVersion: SchemaVersion,
		Type:          EventHeartbeat,
		InstallHash:   hash,
		OS:            c.osName,
		Arch:          c.archName,
		AppVersion:    c.appVersion,
		Day:           day,
	}
	sampleSession := Event{
		SchemaVersion:      SchemaVersion,
		Type:               EventSessionEnd,
		InstallHash:        hash,
		OS:                 c.osName,
		Arch:               c.archName,
		AppVersion:         c.appVersion,
		Day:                day,
		Mode:               SessionModeOwnDevice,
		Connection:         ConnectionP2PDirect,
		ParticipantsBucket: Participants2,
		DurationBucket:     Duration5mTo30m,
	}

	return Status{
		Enabled:            enabled,
		LockedByEnv:        locked,
		LockReason:         reason,
		Backend:            c.reporter.Name(),
		Endpoint:           c.reporter.Endpoint(),
		InstallHashPreview: preview,
		CurrentMonth:       now.Format("2006-01"),
		LastHeartbeatDay:   lastDay,
		SampleHeartbeat:    sampleHeartbeat,
		SampleSessionEnd:   sampleSession,
	}
}

// SendHeartbeat sends at most one anonymous daily heartbeat per UTC calendar
// day. Restarts on the same day are skipped locally via persisted state.
// Returns (true, nil) when a heartbeat was actually transmitted.
func (c *Client) SendHeartbeat(ctx context.Context) (bool, error) {
	if !c.Enabled() {
		return false, nil
	}

	c.mu.Lock()
	if c.closed || c.heartbeatInFlight {
		c.mu.Unlock()
		return false, nil
	}
	now := c.now().UTC()
	today := now.Format("2006-01-02")
	if c.state.LastHeartbeatDay == today {
		c.mu.Unlock()
		return false, nil
	}
	c.heartbeatInFlight = true
	seed := c.state.Seed
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		c.heartbeatInFlight = false
		c.mu.Unlock()
	}()

	ev := Event{
		SchemaVersion: SchemaVersion,
		Type:          EventHeartbeat,
		InstallHash:   DeriveMonthlyHash(seed, now),
		OS:            c.osName,
		Arch:          c.archName,
		AppVersion:    c.appVersion,
		Day:           today,
	}

	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	if err := c.reporter.Report(reqCtx, ev); err != nil {
		return false, err
	}

	c.mu.Lock()
	c.state.LastHeartbeatDay = today
	saveErr := c.store.save(c.state)
	c.mu.Unlock()
	if saveErr != nil {
		return true, saveErr
	}
	return true, nil
}

// TriggerHeartbeat dispatches a daily heartbeat asynchronously without ever
// blocking startup. Offline or collector errors fail silently.
func (c *Client) TriggerHeartbeat() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.wg.Add(1)
	c.mu.Unlock()

	go func() {
		defer c.wg.Done()
		if _, err := c.SendHeartbeat(c.baseCtx); err != nil && c.logger != nil {
			c.logger.Debug("telemetry heartbeat skipped", "error", err)
		}
	}()
}

// SendSessionEnd validates and emits one anonymous session-end counter event.
func (c *Client) SendSessionEnd(ctx context.Context, summary SessionSummary) (bool, error) {
	if !c.Enabled() {
		return false, nil
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return false, nil
	}
	now := c.now().UTC()
	seed := c.state.Seed
	c.mu.Unlock()

	ev := Event{
		SchemaVersion:      SchemaVersion,
		Type:               EventSessionEnd,
		InstallHash:        DeriveMonthlyHash(seed, now),
		OS:                 c.osName,
		Arch:               c.archName,
		AppVersion:         c.appVersion,
		Day:                now.Format("2006-01-02"),
		Mode:               summary.Mode,
		Connection:         summary.Connection,
		ParticipantsBucket: BucketParticipants(summary.Participants),
		DurationBucket:     BucketDuration(summary.Duration),
	}

	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	if err := c.reporter.Report(reqCtx, ev); err != nil {
		return false, err
	}
	return true, nil
}

// RecordSessionEnd emits a session-end event asynchronously with a short
// timeout and silent failure offline.
func (c *Client) RecordSessionEnd(summary SessionSummary) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.wg.Add(1)
	c.mu.Unlock()

	go func() {
		defer c.wg.Done()
		if _, err := c.SendSessionEnd(c.baseCtx, summary); err != nil && c.logger != nil {
			c.logger.Debug("telemetry session_end skipped", "error", err)
		}
	}()
}

// Close cancels in-flight telemetry requests immediately so application exit is
// never blocked by slow or offline networks.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()

	c.cancel()

	done := make(chan struct{})
	go func() {
		c.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(250 * time.Millisecond):
	}
	return c.reporter.Close()
}

// BuildReporter constructs the configured Reporter backend cleanly without
// leaking dev-local traffic to production endpoints unless explicitly configured.
func BuildReporter(backend, workerEndpoint, postHogKey, postHogHost, appVersion string) (Reporter, error) {
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case "", "noop":
		return NoopReporter{}, nil
	case "worker":
		if strings.TrimSpace(workerEndpoint) == "" {
			return NoopReporter{}, nil
		}
		return NewWorkerReporter(WorkerReporterConfig{
			Endpoint:   workerEndpoint,
			AppVersion: appVersion,
		}), nil
	case "posthog":
		return NewPostHogReporter(PostHogReporterConfig{
			APIKey:     postHogKey,
			Host:       postHogHost,
			AppVersion: appVersion,
		})
	case "hybrid":
		var reps []Reporter
		if strings.TrimSpace(workerEndpoint) != "" {
			reps = append(reps, NewWorkerReporter(WorkerReporterConfig{
				Endpoint:   workerEndpoint,
				AppVersion: appVersion,
			}))
		}
		if strings.TrimSpace(postHogKey) != "" {
			ph, err := NewPostHogReporter(PostHogReporterConfig{
				APIKey:     postHogKey,
				Host:       postHogHost,
				AppVersion: appVersion,
			})
			if err != nil {
				return nil, err
			}
			reps = append(reps, ph)
		}
		if len(reps) == 0 {
			return NoopReporter{}, nil
		}
		return NewMultiReporter(reps...), nil
	default:
		return nil, errors.New("unsupported telemetry backend: " + backend)
	}
}
