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
