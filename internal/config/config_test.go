package config

import (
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
		t.Setenv("TAILASSIST_MODE", "tailnet")
		t.Setenv("DO_NOT_TRACK", "")
		t.Setenv("TAILASSIST_NO_TELEMETRY", "")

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

	t.Run("DO_NOT_TRACK overrides TAILASSIST_TELEMETRY=true", func(t *testing.T) {
		t.Setenv("TAILASSIST_MODE", "tailnet")
		t.Setenv("TAILASSIST_TELEMETRY", "true")
		t.Setenv("DO_NOT_TRACK", "1")

		cfg, err := LoadFromEnv()
		if err != nil {
			t.Fatalf("LoadFromEnv() error: %v", err)
		}
		if cfg.TelemetryEnabled {
			t.Fatal("expected DO_NOT_TRACK=1 to force TelemetryEnabled=false")
		}
	})

	t.Run("TAILASSIST_NO_TELEMETRY overrides enabled", func(t *testing.T) {
		t.Setenv("TAILASSIST_MODE", "tailnet")
		t.Setenv("TAILASSIST_NO_TELEMETRY", "1")

		cfg, err := LoadFromEnv()
		if err != nil {
			t.Fatalf("LoadFromEnv() error: %v", err)
		}
		if cfg.TelemetryEnabled {
			t.Fatal("expected TAILASSIST_NO_TELEMETRY=1 to force TelemetryEnabled=false")
		}
	})

	t.Run("dev-local can opt in with custom worker endpoint", func(t *testing.T) {
		t.Setenv("TAILASSIST_MODE", "dev-local")
		t.Setenv("TAILASSIST_TELEMETRY", "true")
		t.Setenv("TAILASSIST_TELEMETRY_ENDPOINT", "http://127.0.0.1:8787/v1/event")
		t.Setenv("DO_NOT_TRACK", "")
		t.Setenv("TAILASSIST_NO_TELEMETRY", "")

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
	t.Setenv("TAILASSIST_MODE", "tailnet")
	t.Setenv("TAILASSIST_ADDR", "127.0.0.1:9443")
	t.Setenv("TAILASSIST_DATA_DIR", "/tmp/tailassist-test")
	t.Setenv("TAILASSIST_HOSTNAME", "workstation")
	t.Setenv("TAILASSIST_ENABLE_FUNNEL", "true")
	t.Setenv("TAILASSIST_LOOPBACK_PROXY", "false")
	t.Setenv("TAILASSIST_ROOM_TTL", "45m")
	t.Setenv("TAILASSIST_MAX_CLIPBOARD_BYTES", "1048576")
	t.Setenv("TAILASSIST_LOG_LEVEL", "debug")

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
	if got, want := cfg.DatabasePath(), filepath.Join("/tmp/tailassist-test", "tailassist.sqlite"); got != want {
		t.Fatalf("DatabasePath() = %q, want %q", got, want)
	}
}

func TestLoadFromEnvInvalidValues(t *testing.T) {
	t.Setenv("TAILASSIST_MODE", "invalid-mode")
	if _, err := LoadFromEnv(); err == nil {
		t.Fatal("expected error for invalid mode, got nil")
	}

	t.Setenv("TAILASSIST_MODE", "dev-local")
	t.Setenv("TAILASSIST_ENABLE_FUNNEL", "not-a-bool")
	if _, err := LoadFromEnv(); err == nil {
		t.Fatal("expected error for invalid bool, got nil")
	}
}
