// Package config provides typed runtime configuration, path resolution,
// environment overrides, and validation for TailConnect processes.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/files"
)

// Mode controls which network transport TailConnect runs under.
type Mode string

const (
	// ModeDevLocal binds a local HTTP listener (default 127.0.0.1:7443) for
	// zero-setup local development and UI/signaling testing.
	ModeDevLocal Mode = "dev-local"

	// ModeTailnet runs the embedded tailscale.com/tsnet node with ListenTLS
	// and optional on-demand ListenFunnel support.
	ModeTailnet Mode = "tailnet"
)

const (
	DefaultAddr              = "127.0.0.1:7443"
	DefaultHostname          = "tailassist"
	DefaultRoomTTL           = 4 * time.Hour
	DefaultMaxClipboardBytes = 2 * 1024 * 1024        // 2 MiB
	DefaultMaxFileBytes      = 4 * 1024 * 1024 * 1024 // 4 GiB
	DefaultLogLevel          = "info"
	DefaultTelemetryEndpoint = "https://stats.tailassist.dev/v1/event"
	DefaultPostHogHost       = "https://us.i.posthog.com"
)

// DefaultSTUNURLs keeps Guest Browser (Funnel) WebRTC reachable across NAT.
// It matches the STUN server the web viewer already uses, so enabling it
// introduces no new third party. Set TAILASSIST_STUN_URLS= (empty) to disable
// STUN entirely and rely on tailnet/LAN host candidates only.
var DefaultSTUNURLs = []string{"stun:stun.l.google.com:19302"}

// Config holds runtime settings shared by apps/agent and apps/desktop.
type Config struct {
	Mode                Mode
	Addr                string
	DataDir             string
	Hostname            string
	EnableFunnel        bool
	LoopbackProxy       bool
	RoomTTL             time.Duration
	MaxClipboardBytes   int64
	MaxFileBytes        int64
	Staging             files.StagingPolicy
	TailscaleAPIKey     string
	TailscaleTailnet    string
	TailscaleAuthKey    string
	TailscaleControlURL string
	TailscaleEphemeral  bool
	HostLogins          []string
	STUNURLs            []string
	TURNURLs            []string
	TURNUsername        string
	TURNCredential      string
	ForceRelay          bool
	LogLevel            string
	TelemetryEnabled    bool
	TelemetryBackend    string
	TelemetryEndpoint   string
	PostHogAPIKey       string
	PostHogHost         string
}

// Default returns a Config populated with safe, runnable defaults.
// Telemetry is disabled by default in --dev-local mode.
func Default() Config {
	return Config{
		Mode:              ModeDevLocal,
		Addr:              DefaultAddr,
		DataDir:           defaultDataDir(),
		Hostname:          DefaultHostname,
		EnableFunnel:      false,
		LoopbackProxy:     true,
		RoomTTL:           DefaultRoomTTL,
		MaxClipboardBytes: DefaultMaxClipboardBytes,
		MaxFileBytes:      DefaultMaxFileBytes,
		STUNURLs:          append([]string(nil), DefaultSTUNURLs...),
		LogLevel:          DefaultLogLevel,
		TelemetryEnabled:  false,
		TelemetryBackend:  "noop",
		TelemetryEndpoint: "",
		PostHogHost:       DefaultPostHogHost,
	}
}

// LoadFromEnv overlays TAILASSIST_* environment variables onto Default().
func LoadFromEnv() (Config, error) {
	cfg := Default()

	if v := strings.TrimSpace(os.Getenv("TAILASSIST_MODE")); v != "" {
		cfg.Mode = Mode(v)
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_ADDR")); v != "" {
		cfg.Addr = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_DATA_DIR")); v != "" {
		cfg.DataDir = expandHome(v)
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_HOSTNAME")); v != "" {
		cfg.Hostname = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_ENABLE_FUNNEL")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILASSIST_ENABLE_FUNNEL: %w", err)
		}
		cfg.EnableFunnel = b
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_LOOPBACK_PROXY")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILASSIST_LOOPBACK_PROXY: %w", err)
		}
		cfg.LoopbackProxy = b
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_ROOM_TTL")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILASSIST_ROOM_TTL: %w", err)
		}
		cfg.RoomTTL = d
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_MAX_CLIPBOARD_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILASSIST_MAX_CLIPBOARD_BYTES: %w", err)
		}
		cfg.MaxClipboardBytes = n
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_MAX_FILE_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILASSIST_MAX_FILE_BYTES: %w", err)
		}
		cfg.MaxFileBytes = n
	}
	if err := loadStagingPolicy(&cfg.Staging); err != nil {
		return Config{}, err
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_TS_API_KEY")); v != "" {
		cfg.TailscaleAPIKey = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_TS_TAILNET")); v != "" {
		cfg.TailscaleTailnet = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_TS_AUTH_KEY")); v != "" {
		cfg.TailscaleAuthKey = v
	} else if v := strings.TrimSpace(os.Getenv("TS_AUTHKEY")); v != "" {
		cfg.TailscaleAuthKey = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_TS_CONTROL_URL")); v != "" {
		cfg.TailscaleControlURL = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_TS_EPHEMERAL")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILASSIST_TS_EPHEMERAL: %w", err)
		}
		cfg.TailscaleEphemeral = b
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_LOG_LEVEL")); v != "" {
		cfg.LogLevel = strings.ToLower(v)
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_HOST_LOGINS")); v != "" {
		for _, login := range strings.Split(v, ",") {
			if trimmed := strings.TrimSpace(login); trimmed != "" {
				cfg.HostLogins = append(cfg.HostLogins, trimmed)
			}
		}
	}

	// STUN/TURN. An explicitly empty TAILASSIST_STUN_URLS disables STUN.
	if raw, ok := os.LookupEnv("TAILASSIST_STUN_URLS"); ok {
		cfg.STUNURLs = splitList(raw)
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_TURN_URLS")); v != "" {
		cfg.TURNURLs = splitList(v)
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_TURN_USERNAME")); v != "" {
		cfg.TURNUsername = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_TURN_CREDENTIAL")); v != "" {
		cfg.TURNCredential = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_FORCE_RELAY")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILASSIST_FORCE_RELAY: %w", err)
		}
		cfg.ForceRelay = b
	}

	// Mode-sensitive telemetry defaults: disabled in dev-local, enabled in tailnet
	// unless overridden by env vars or persisted user preference.
	if cfg.Mode == ModeTailnet {
		cfg.TelemetryEnabled = true
		cfg.TelemetryBackend = "worker"
		cfg.TelemetryEndpoint = DefaultTelemetryEndpoint
	} else {
		cfg.TelemetryEnabled = false
		cfg.TelemetryBackend = "noop"
		cfg.TelemetryEndpoint = ""
	}

	if v := strings.TrimSpace(os.Getenv("TAILASSIST_TELEMETRY_ENDPOINT")); v != "" {
		cfg.TelemetryEndpoint = v
		if cfg.TelemetryBackend == "noop" {
			cfg.TelemetryBackend = "worker"
		}
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_POSTHOG_KEY")); v != "" {
		cfg.PostHogAPIKey = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_POSTHOG_HOST")); v != "" {
		cfg.PostHogHost = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_TELEMETRY_BACKEND")); v != "" {
		cfg.TelemetryBackend = strings.ToLower(v)
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_TELEMETRY")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILASSIST_TELEMETRY: %w", err)
		}
		cfg.TelemetryEnabled = b
	}
	if isTruthyOptOut(os.Getenv("DO_NOT_TRACK")) || isTruthyOptOut(os.Getenv("TAILASSIST_NO_TELEMETRY")) {
		cfg.TelemetryEnabled = false
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate checks that required fields and bounds are valid.
func (c Config) Validate() error {
	switch c.Mode {
	case ModeDevLocal, ModeTailnet:
	default:
		return fmt.Errorf("unsupported mode %q (expected %q or %q)", c.Mode, ModeDevLocal, ModeTailnet)
	}
	if strings.TrimSpace(c.Addr) == "" {
		return errors.New("addr must not be empty")
	}
	if strings.TrimSpace(c.Hostname) == "" {
		return errors.New("hostname must not be empty")
	}
	if c.RoomTTL <= 0 {
		return errors.New("room TTL must be positive")
	}
	if c.MaxClipboardBytes <= 0 {
		return errors.New("max clipboard bytes must be positive")
	}
	if c.MaxFileBytes <= 0 {
		return errors.New("max file bytes must be positive")
	}
	if err := validateICEURLs("STUN URL", c.STUNURLs); err != nil {
		return err
	}
	if err := validateICEURLs("TURN URL", c.TURNURLs); err != nil {
		return err
	}
	if len(c.TURNURLs) > 0 && c.TURNUsername == "" && c.TURNCredential == "" {
		return errors.New("TURN URLs require TAILASSIST_TURN_USERNAME and TAILASSIST_TURN_CREDENTIAL")
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("unsupported log level %q", c.LogLevel)
	}
	switch c.TelemetryBackend {
	case "worker", "posthog", "hybrid", "noop":
	default:
		return fmt.Errorf("unsupported telemetry backend %q", c.TelemetryBackend)
	}
	return nil
}

// TelemetryStatePath returns the 0600 JSON file path used for the rotating
// telemetry seed, daily throttle marker, and user toggle preference.
func (c Config) TelemetryStatePath() string {
	return filepath.Join(c.DataDir, "telemetry.json")
}

func isTruthyOptOut(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// DatabasePath returns the resolved SQLite database file path under DataDir.
func (c Config) DatabasePath() string {
	return filepath.Join(c.DataDir, "tailassist.sqlite")
}

// TsnetStateDir returns the resolved state directory for embedded tsnet.
func (c Config) TsnetStateDir() string {
	return filepath.Join(c.DataDir, "tsnet")
}

// TransfersDir returns the resolved staging directory for resumable file transfers.
func (c Config) TransfersDir() string {
	return filepath.Join(c.DataDir, "transfers")
}

// AudioModelsDir returns the local directory storing optional SHA-256 verified
// client-side voice enhancement model packs (e.g. DeepFilterNet3).
func (c Config) AudioModelsDir() string {
	return filepath.Join(c.DataDir, "models")
}

func defaultDataDir() string {
	if base, err := os.UserConfigDir(); err == nil && base != "" {
		return filepath.Join(base, "tailassist")
	}
	return filepath.Join(".", ".tailassist")
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// splitList parses a comma-separated env value into trimmed, non-empty entries.
func splitList(raw string) []string {
	var out []string
	for _, item := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// validateICEURLs rejects anything that is not a STUN/TURN URL, so a typo in
// the environment cannot silently disable NAT traversal.
func validateICEURLs(name string, urls []string) error {
	for _, raw := range urls {
		u := strings.ToLower(strings.TrimSpace(raw))
		if !strings.HasPrefix(u, "stun:") && !strings.HasPrefix(u, "stuns:") &&
			!strings.HasPrefix(u, "turn:") && !strings.HasPrefix(u, "turns:") {
			return fmt.Errorf("%s entry %q must start with stun:, stuns:, turn: or turns:", name, raw)
		}
	}
	return nil
}

func loadStagingPolicy(p *files.StagingPolicy) error {
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_STAGING_MAX_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			return errors.New("TAILASSIST_STAGING_MAX_BYTES must be a positive integer")
		}
		p.MaxBytes = n
	}
	if v := strings.TrimSpace(os.Getenv("TAILASSIST_STAGING_MAX_TRANSFERS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return errors.New("TAILASSIST_STAGING_MAX_TRANSFERS must be a positive integer")
		}
		p.MaxTransfers = n
	}
	for key, target := range map[string]*time.Duration{
		"TAILASSIST_STAGING_IDLE_TTL":         &p.IdleTTL,
		"TAILASSIST_STAGING_COMPLETED_TTL":    &p.CompletedTTL,
		"TAILASSIST_STAGING_CLEANUP_INTERVAL": &p.CleanupInterval,
	} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			d, err := time.ParseDuration(v)
			if err != nil || d < time.Second {
				return fmt.Errorf("%s must be a duration of at least one second", key)
			}
			*target = d
		}
	}
	return nil
}
