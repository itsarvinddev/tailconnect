// Package config provides typed runtime configuration, path resolution,
// environment overrides, and validation for TailAssist processes.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Mode controls which network transport TailAssist runs under.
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
	TailscaleAPIKey     string
	TailscaleTailnet    string
	TailscaleAuthKey    string
	TailscaleControlURL string
	TailscaleEphemeral  bool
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
