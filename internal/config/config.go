package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/appname"
	"github.com/itsarvinddev/tailconnect/internal/files"
)

type Mode string

const (
	ModeDevLocal Mode = "dev-local"
	ModeTailnet  Mode = "tailnet"
)

const (
	mib = 1 << 20
	gib = 1 << 30
)

const (
	DefaultAddr              = "127.0.0.1:7443"
	DefaultHostname          = appname.Current
	DefaultRoomTTL           = 4 * time.Hour
	DefaultMaxClipboardBytes = 2 * mib
	DefaultMaxFileBytes      = 4 * gib
	DefaultLogLevel          = "info"
	DefaultTelemetryEndpoint = "https://stats.tailconnect.com/v1/event"
	DefaultPostHogHost       = "https://us.i.posthog.com"
)

var DefaultSTUNURLs = []string{"stun:stun.l.google.com:19302"}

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

func LoadFromEnv() (Config, error) {
	cfg := Default()

	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_MODE")); v != "" {
		cfg.Mode = Mode(v)
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_ADDR")); v != "" {
		cfg.Addr = v
	}
	if v := DataDirOverride(); v != "" {
		cfg.DataDir = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_HOSTNAME")); v != "" {
		cfg.Hostname = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_ENABLE_FUNNEL")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILCONNECT_ENABLE_FUNNEL: %w", err)
		}
		cfg.EnableFunnel = b
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_LOOPBACK_PROXY")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILCONNECT_LOOPBACK_PROXY: %w", err)
		}
		cfg.LoopbackProxy = b
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_ROOM_TTL")); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILCONNECT_ROOM_TTL: %w", err)
		}
		cfg.RoomTTL = d
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_MAX_CLIPBOARD_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILCONNECT_MAX_CLIPBOARD_BYTES: %w", err)
		}
		cfg.MaxClipboardBytes = n
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_MAX_FILE_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILCONNECT_MAX_FILE_BYTES: %w", err)
		}
		cfg.MaxFileBytes = n
	}
	if err := loadStagingPolicy(&cfg.Staging); err != nil {
		return Config{}, err
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_TS_API_KEY")); v != "" {
		cfg.TailscaleAPIKey = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_TS_TAILNET")); v != "" {
		cfg.TailscaleTailnet = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_TS_AUTH_KEY")); v != "" {
		cfg.TailscaleAuthKey = v
	} else if v := strings.TrimSpace(os.Getenv("TS_AUTHKEY")); v != "" {
		cfg.TailscaleAuthKey = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_TS_CONTROL_URL")); v != "" {
		cfg.TailscaleControlURL = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_TS_EPHEMERAL")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILCONNECT_TS_EPHEMERAL: %w", err)
		}
		cfg.TailscaleEphemeral = b
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_LOG_LEVEL")); v != "" {
		cfg.LogLevel = strings.ToLower(v)
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_HOST_LOGINS")); v != "" {
		for _, login := range strings.Split(v, ",") {
			if trimmed := strings.TrimSpace(login); trimmed != "" {
				cfg.HostLogins = append(cfg.HostLogins, trimmed)
			}
		}
	}

	if raw, ok := os.LookupEnv("TAILCONNECT_STUN_URLS"); ok {
		cfg.STUNURLs = splitList(raw)
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_TURN_URLS")); v != "" {
		cfg.TURNURLs = splitList(v)
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_TURN_USERNAME")); v != "" {
		cfg.TURNUsername = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_TURN_CREDENTIAL")); v != "" {
		cfg.TURNCredential = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_FORCE_RELAY")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILCONNECT_FORCE_RELAY: %w", err)
		}
		cfg.ForceRelay = b
	}

	if cfg.Mode == ModeTailnet {
		cfg.TelemetryEnabled = true
		cfg.TelemetryBackend = "worker"
		cfg.TelemetryEndpoint = DefaultTelemetryEndpoint
	} else {
		cfg.TelemetryEnabled = false
		cfg.TelemetryBackend = "noop"
		cfg.TelemetryEndpoint = ""
	}

	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_TELEMETRY_ENDPOINT")); v != "" {
		cfg.TelemetryEndpoint = v
		if cfg.TelemetryBackend == "noop" {
			cfg.TelemetryBackend = "worker"
		}
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_POSTHOG_KEY")); v != "" {
		cfg.PostHogAPIKey = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_POSTHOG_HOST")); v != "" {
		cfg.PostHogHost = v
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_TELEMETRY_BACKEND")); v != "" {
		cfg.TelemetryBackend = strings.ToLower(v)
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_TELEMETRY")); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("invalid TAILCONNECT_TELEMETRY: %w", err)
		}
		cfg.TelemetryEnabled = b
	}
	if isTruthyOptOut(os.Getenv("DO_NOT_TRACK")) || isTruthyOptOut(os.Getenv("TAILCONNECT_NO_TELEMETRY")) {
		cfg.TelemetryEnabled = false
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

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
		return errors.New("TURN URLs require TAILCONNECT_TURN_USERNAME and TAILCONNECT_TURN_CREDENTIAL")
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

func (c Config) DatabasePath() string {
	return appname.InstalledPath(c.DataDir, appname.Current+".sqlite")
}

func (c Config) TsnetStateDir() string {
	return filepath.Join(c.DataDir, "tsnet")
}

func (c Config) TransfersDir() string {
	return filepath.Join(c.DataDir, "transfers")
}

func (c Config) AudioModelsDir() string {
	return filepath.Join(c.DataDir, "models")
}

func DataDirOverride() string {
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_DATA_DIR")); v != "" {
		return expandHome(v)
	}
	return ""
}

func defaultDataDir() string {
	if base, err := os.UserConfigDir(); err == nil && base != "" {
		return DataDirIn(base)
	}
	return filepath.Join(".", "."+appname.Current)
}

func DataDirIn(base string) string {
	current := filepath.Join(base, appname.Current)
	legacy := filepath.Join(base, appname.Legacy)
	if isDir(current) && (hasDatabase(current) || !hasDatabase(legacy)) {
		return current
	}
	if isDir(legacy) {
		return legacy
	}
	return current
}

func hasDatabase(dir string) bool {
	for _, name := range []string{appname.Current, appname.Legacy} {
		if info, err := os.Stat(filepath.Join(dir, name+".sqlite")); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

func (c *Config) AdoptDataDir() error {
	if startedByUpdater() || c.served() {
		return nil
	}
	var moved error
	if DataDirOverride() == "" {
		if base, err := os.UserConfigDir(); err == nil && base != "" {
			moved = c.adoptDataDirIn(base)
		}
	}
	return errors.Join(moved, c.adoptDatabaseName())
}

func (c *Config) served() bool {
	if files.StoreInUse(c.TransfersDir()) {
		return true
	}
	conn, err := net.DialTimeout("tcp", c.Addr, 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (c *Config) adoptDatabaseName() error {
	legacy := filepath.Join(c.DataDir, appname.Legacy+".sqlite")
	current := filepath.Join(c.DataDir, appname.Current+".sqlite")
	if info, err := os.Lstat(legacy); err != nil || !info.Mode().IsRegular() {
		return nil
	}
	if _, err := os.Lstat(current); err == nil {
		return nil
	}
	for _, pending := range []string{"-wal", "-journal"} {
		if info, err := os.Stat(legacy + pending); err == nil && info.Size() > 0 {
			return nil
		}
	}
	if err := os.Rename(legacy, current); err != nil {
		return fmt.Errorf("keeping the database at %s: %w", legacy, err)
	}
	for _, leftover := range []string{"-wal", "-shm", "-journal"} {
		_ = os.Remove(legacy + leftover)
	}
	return nil
}

func (c *Config) adoptDataDirIn(base string) error {
	legacy := filepath.Join(base, appname.Legacy)
	current := filepath.Join(base, appname.Current)
	if filepath.Clean(c.DataDir) != legacy || isDir(current) || !isDir(legacy) {
		return nil
	}
	if c.served() {
		return nil
	}
	if err := os.Rename(legacy, current); err != nil {
		if !isDir(current) {
			return fmt.Errorf("keeping the settings folder at %s: %w", legacy, err)
		}
	}
	c.DataDir = current
	return nil
}

func startedByUpdater() bool {
	return os.Getenv("TAILCONNECT_UPDATE_READY_PATH") != ""
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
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

func splitList(raw string) []string {
	var out []string
	for _, item := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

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
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_STAGING_MAX_BYTES")); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			return errors.New("TAILCONNECT_STAGING_MAX_BYTES must be a positive integer")
		}
		p.MaxBytes = n
	}
	if v := strings.TrimSpace(os.Getenv("TAILCONNECT_STAGING_MAX_TRANSFERS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return errors.New("TAILCONNECT_STAGING_MAX_TRANSFERS must be a positive integer")
		}
		p.MaxTransfers = n
	}
	for key, target := range map[string]*time.Duration{
		"TAILCONNECT_STAGING_IDLE_TTL":         &p.IdleTTL,
		"TAILCONNECT_STAGING_COMPLETED_TTL":    &p.CompletedTTL,
		"TAILCONNECT_STAGING_CLEANUP_INTERVAL": &p.CleanupInterval,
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
