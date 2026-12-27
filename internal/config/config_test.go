package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDefaultValid(t *testing.T) {
	cfg := Default()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Default().Validate() unexpected error: %v", err)
	}
	if cfg.Mode != ModeDevLocal {
		t.Fatalf("expected default mode %q, got %q", ModeDevLocal, cfg.Mode)
	}
	if cfg.Addr != DefaultAddr {
		t.Fatalf("expected default addr %q, got %q", DefaultAddr, cfg.Addr)
	}
	if cfg.TelemetryEnabled {
		t.Fatal("expected telemetry disabled by default in dev-local mode")
	}
	if cfg.TelemetryBackend != "noop" {
		t.Fatalf("expected default dev-local telemetry backend noop, got %q", cfg.TelemetryBackend)
	}
}

func TestTelemetryEnvDefaultsAndOptOut(t *testing.T) {
	t.Run("tailnet enables worker telemetry by default", func(t *testing.T) {
		t.Setenv("TAILCONNECT_MODE", "tailnet")
		t.Setenv("DO_NOT_TRACK", "")
		t.Setenv("TAILCONNECT_NO_TELEMETRY", "")

		cfg, err := LoadFromEnv()
		if err != nil {
			t.Fatalf("LoadFromEnv() error: %v", err)
		}
		if !cfg.TelemetryEnabled {
			t.Fatal("expected TelemetryEnabled=true in tailnet mode")
		}
		if cfg.TelemetryBackend != "worker" || cfg.TelemetryEndpoint != DefaultTelemetryEndpoint {
			t.Fatalf("unexpected telemetry defaults: backend=%q endpoint=%q", cfg.TelemetryBackend, cfg.TelemetryEndpoint)
		}
	})

	t.Run("DO_NOT_TRACK overrides TAILCONNECT_TELEMETRY=true", func(t *testing.T) {
		t.Setenv("TAILCONNECT_MODE", "tailnet")
		t.Setenv("TAILCONNECT_TELEMETRY", "true")
		t.Setenv("DO_NOT_TRACK", "1")

		cfg, err := LoadFromEnv()
		if err != nil {
			t.Fatalf("LoadFromEnv() error: %v", err)
		}
		if cfg.TelemetryEnabled {
			t.Fatal("expected DO_NOT_TRACK=1 to force TelemetryEnabled=false")
		}
	})

	t.Run("TAILCONNECT_NO_TELEMETRY overrides enabled", func(t *testing.T) {
		t.Setenv("TAILCONNECT_MODE", "tailnet")
		t.Setenv("TAILCONNECT_NO_TELEMETRY", "1")

		cfg, err := LoadFromEnv()
		if err != nil {
			t.Fatalf("LoadFromEnv() error: %v", err)
		}
		if cfg.TelemetryEnabled {
			t.Fatal("expected TAILCONNECT_NO_TELEMETRY=1 to force TelemetryEnabled=false")
		}
	})

	t.Run("dev-local can opt in with custom worker endpoint", func(t *testing.T) {
		t.Setenv("TAILCONNECT_MODE", "dev-local")
		t.Setenv("TAILCONNECT_TELEMETRY", "true")
		t.Setenv("TAILCONNECT_TELEMETRY_ENDPOINT", "http://127.0.0.1:8787/v1/event")
		t.Setenv("DO_NOT_TRACK", "")
		t.Setenv("TAILCONNECT_NO_TELEMETRY", "")

		cfg, err := LoadFromEnv()
		if err != nil {
			t.Fatalf("LoadFromEnv() error: %v", err)
		}
		if !cfg.TelemetryEnabled || cfg.TelemetryBackend != "worker" {
			t.Fatalf("unexpected dev-local override: enabled=%v backend=%q", cfg.TelemetryEnabled, cfg.TelemetryBackend)
		}
	})
}

func TestLoadFromEnvOverrides(t *testing.T) {
	t.Setenv("TAILCONNECT_MODE", "tailnet")
	t.Setenv("TAILCONNECT_ADDR", "127.0.0.1:9443")
	t.Setenv("TAILCONNECT_DATA_DIR", "/tmp/tailassist-test")
	t.Setenv("TAILCONNECT_HOSTNAME", "workstation")
	t.Setenv("TAILCONNECT_ENABLE_FUNNEL", "true")
	t.Setenv("TAILCONNECT_LOOPBACK_PROXY", "false")
	t.Setenv("TAILCONNECT_ROOM_TTL", "45m")
	t.Setenv("TAILCONNECT_MAX_CLIPBOARD_BYTES", "1048576")
	t.Setenv("TAILCONNECT_LOG_LEVEL", "debug")

	cfg, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("LoadFromEnv() unexpected error: %v", err)
	}

	if cfg.Mode != ModeTailnet {
		t.Fatalf("expected tailnet mode, got %q", cfg.Mode)
	}
	if cfg.Addr != "127.0.0.1:9443" {
		t.Fatalf("unexpected addr: %q", cfg.Addr)
	}
	if cfg.Hostname != "workstation" {
		t.Fatalf("unexpected hostname: %q", cfg.Hostname)
	}
	if !cfg.EnableFunnel {
		t.Fatal("expected EnableFunnel=true")
	}
	if cfg.LoopbackProxy {
		t.Fatal("expected LoopbackProxy=false")
	}
	if cfg.RoomTTL != 45*time.Minute {
		t.Fatalf("expected RoomTTL=45m, got %v", cfg.RoomTTL)
	}
	if cfg.MaxClipboardBytes != 1048576 {
		t.Fatalf("unexpected MaxClipboardBytes: %d", cfg.MaxClipboardBytes)
	}
	if got, want := cfg.DatabasePath(), filepath.Join("/tmp/tailassist-test", "tailconnect.sqlite"); got != want {
		t.Fatalf("DatabasePath() = %q, want %q", got, want)
	}
}

func TestLoadFromEnvInvalidValues(t *testing.T) {
	t.Setenv("TAILCONNECT_MODE", "invalid-mode")
	if _, err := LoadFromEnv(); err == nil {
		t.Fatal("expected error for invalid mode, got nil")
	}

	t.Setenv("TAILCONNECT_MODE", "dev-local")
	t.Setenv("TAILCONNECT_ENABLE_FUNNEL", "not-a-bool")
	if _, err := LoadFromEnv(); err == nil {
		t.Fatal("expected error for invalid bool, got nil")
	}
}

func TestICEDefaultsAndOverrides(t *testing.T) {
	t.Run("default enables one STUN server and no TURN", func(t *testing.T) {
		cfg := Default()
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Default().Validate() error: %v", err)
		}
		if len(cfg.STUNURLs) != 1 || cfg.STUNURLs[0] != DefaultSTUNURLs[0] {
			t.Fatalf("unexpected default STUN URLs: %v", cfg.STUNURLs)
		}
		if len(cfg.TURNURLs) != 0 {
			t.Fatalf("expected no TURN by default, got %v", cfg.TURNURLs)
		}
		if cfg.ForceRelay {
			t.Fatal("expected ForceRelay=false by default")
		}

		unsetEnv(t, "TAILCONNECT_STUN_URLS")
		fromEnv, err := LoadFromEnv()
		if err != nil {
			t.Fatalf("LoadFromEnv() error: %v", err)
		}
		if len(fromEnv.STUNURLs) != 1 {
			t.Fatalf("expected default STUN to survive an unset env, got %v", fromEnv.STUNURLs)
		}
	})

	t.Run("explicitly empty STUN list disables STUN", func(t *testing.T) {
		t.Setenv("TAILCONNECT_STUN_URLS", "")

		cfg := Default()
		if err := applyICEEnvForTest(&cfg); err != nil {
			t.Fatalf("applyICEEnvForTest() error: %v", err)
		}
		if len(cfg.STUNURLs) != 0 {
			t.Fatalf("expected STUN disabled, got %v", cfg.STUNURLs)
		}
	})

	t.Run("custom STUN and TURN are parsed", func(t *testing.T) {
		t.Setenv("TAILCONNECT_STUN_URLS", "stun:one.example:3478, stun:two.example:3478")
		t.Setenv("TAILCONNECT_TURN_URLS", "turn:relay.example:3478?transport=udp,turns:relay.example:5349")
		t.Setenv("TAILCONNECT_TURN_USERNAME", "tailassist")
		t.Setenv("TAILCONNECT_TURN_CREDENTIAL", "s3cret")
		t.Setenv("TAILCONNECT_FORCE_RELAY", "true")

		cfg, err := LoadFromEnv()
		if err != nil {
			t.Fatalf("LoadFromEnv() error: %v", err)
		}
		if len(cfg.STUNURLs) != 2 || cfg.STUNURLs[1] != "stun:two.example:3478" {
			t.Fatalf("unexpected STUN URLs: %v", cfg.STUNURLs)
		}
		if len(cfg.TURNURLs) != 2 {
			t.Fatalf("unexpected TURN URLs: %v", cfg.TURNURLs)
		}
		if cfg.TURNUsername != "tailassist" || cfg.TURNCredential != "s3cret" {
			t.Fatalf("unexpected TURN credentials: %q/%q", cfg.TURNUsername, cfg.TURNCredential)
		}
		if !cfg.ForceRelay {
			t.Fatal("expected ForceRelay=true")
		}
	})

	t.Run("rejects malformed ICE URLs and unauthenticated TURN", func(t *testing.T) {
		bad := Default()
		bad.STUNURLs = []string{"https://not-a-stun-server"}
		if err := bad.Validate(); err == nil {
			t.Fatal("expected error for non-STUN URL")
		}

		noCreds := Default()
		noCreds.TURNURLs = []string{"turn:relay.example:3478"}
		if err := noCreds.Validate(); err == nil {
			t.Fatal("expected error for TURN without credentials")
		}
	})
}

func applyICEEnvForTest(cfg *Config) error {
	t := os.Getenv("TAILCONNECT_STUN_URLS")
	cfg.STUNURLs = splitList(t)
	return cfg.Validate()
}

func unsetEnv(t *testing.T, key string) {
	t.Helper()
	previous, existed := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("unset %s: %v", key, err)
	}
	t.Cleanup(func() {
		if existed {
			_ = os.Setenv(key, previous)
			return
		}
		_ = os.Unsetenv(key)
	})
}

func TestStagingEnvironment(t *testing.T) {
	values := map[string]string{
		"TAILCONNECT_STAGING_MAX_BYTES":        "8388608",
		"TAILCONNECT_STAGING_MAX_TRANSFERS":    "50",
		"TAILCONNECT_STAGING_IDLE_TTL":         "20m",
		"TAILCONNECT_STAGING_COMPLETED_TTL":    "2h",
		"TAILCONNECT_STAGING_CLEANUP_INTERVAL": "30s",
	}
	for k, v := range values {
		t.Setenv(k, v)
	}
	cfg, err := LoadFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Staging
	if p.MaxBytes != 8<<20 || p.MaxTransfers != 50 || p.IdleTTL != 20*time.Minute || p.CompletedTTL != 2*time.Hour || p.CleanupInterval != 30*time.Second {
		t.Fatalf("policy = %+v", p)
	}
	for key := range values {
		t.Run(key, func(t *testing.T) {
			for _, v := range []string{"0", "-1", "100ns", "invalid"} {
				t.Setenv(key, v)
				if _, err := LoadFromEnv(); err == nil {
					t.Errorf("accepted %s=%q", key, v)
				}
			}
		})
	}
}
