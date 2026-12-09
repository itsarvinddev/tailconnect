package telemetry

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type persistedState struct {
	Seed             string `json:"seed"`
	Enabled          *bool  `json:"enabled,omitempty"`
	LastHeartbeatDay string `json:"last_heartbeat_day,omitempty"`
}

type stateStore struct {
	path string
}

func newStateStore(path string) *stateStore {
	return &stateStore{path: path}
}

// loadOrInit loads persisted telemetry state from disk or initializes a fresh
// 256-bit random seed stored with 0600 file permissions.
func (s *stateStore) loadOrInit() (persistedState, error) {
	if s.path == "" {
		seed, err := generateSeed()
		if err != nil {
			return persistedState{}, err
		}
		return persistedState{Seed: seed}, nil
	}

	raw, err := os.ReadFile(s.path)
	if err == nil {
		var st persistedState
		if jsonErr := json.Unmarshal(raw, &st); jsonErr == nil && hex64Pattern.MatchString(st.Seed) {
			return st, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return persistedState{}, fmt.Errorf("read telemetry state: %w", err)
	}

	seed, err := generateSeed()
	if err != nil {
		return persistedState{}, err
	}
	st := persistedState{Seed: seed}
	if err := s.save(st); err != nil {
		return persistedState{}, err
	}
	return st, nil
}

// save atomically writes the state file with strict 0600 permissions.
func (s *stateStore) save(st persistedState) error {
	if s.path == "" {
		return nil
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create telemetry state dir: %w", err)
	}

	payload, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal telemetry state: %w", err)
	}
	payload = append(payload, '\n')

	tmp, err := os.CreateTemp(dir, ".telemetry-*.tmp")
	if err != nil {
		return fmt.Errorf("create telemetry temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod telemetry temp file: %w", err)
	}
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write telemetry temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync telemetry temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close telemetry temp file: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		return fmt.Errorf("rename telemetry state file: %w", err)
	}
	cleanup = false
	_ = os.Chmod(s.path, 0o600)
	return nil
}

// DeriveMonthlyHash computes SHA256(seed + ":" + YYYY-MM) in UTC so active
// installs can be counted within a month without cross-month tracking.
func DeriveMonthlyHash(seed string, now time.Time) string {
	month := now.UTC().Format("2006-01")
	sum := sha256.Sum256([]byte(seed + ":" + month))
	return hex.EncodeToString(sum[:])
}

func generateSeed() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate telemetry seed: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
