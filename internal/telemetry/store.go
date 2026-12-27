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
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/appname"
)

const InstallChoiceFileName = "telemetry-choice"

type persistedState struct {
	Seed             string   `json:"seed"`
	Enabled          *bool    `json:"enabled,omitempty"`
	LastHeartbeatDay string   `json:"last_heartbeat_day,omitempty"`
	CrashDay         string   `json:"crash_day,omitempty"`
	CrashCount       int      `json:"crash_count,omitempty"`
	CrashSent        []string `json:"crash_fingerprints,omitempty"`
}

type stateStore struct {
	path string
}

func newStateStore(path string) *stateStore {
	return &stateStore{path: path}
}

func (s *stateStore) loadOrInit() (persistedState, error) {
	st, err := s.loadSaved()
	if err != nil {
		return persistedState{}, err
	}
	return s.applyInstallChoice(st), nil
}

func (s *stateStore) applyInstallChoice(st persistedState) persistedState {
	if s.path == "" {
		return st
	}
	for _, choicePath := range installChoicePaths(filepath.Dir(s.path)) {
		st = s.applyInstallChoiceFile(st, choicePath)
	}
	return st
}

func installChoicePaths(profileDir string) []string {
	paths := []string{filepath.Join(profileDir, InstallChoiceFileName)}
	if filepath.Base(profileDir) == appname.Current {
		paths = append(paths, filepath.Join(filepath.Dir(profileDir), appname.Legacy, InstallChoiceFileName))
	}
	return paths
}

func (s *stateStore) applyInstallChoiceFile(st persistedState, choicePath string) persistedState {
	raw, err := os.ReadFile(choicePath)
	if err != nil {
		return st
	}
	var enabled bool
	switch strings.ToLower(strings.TrimSpace(string(raw))) {
	case "on":
		enabled = true
	case "off":
		enabled = false
	default:
		_ = os.Remove(choicePath)
		return st
	}
	next := st
	next.Enabled = &enabled
	if err := s.save(next); err != nil {
		return st
	}
	_ = os.Remove(choicePath)
	return next
}

func (s *stateStore) loadSaved() (persistedState, error) {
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
