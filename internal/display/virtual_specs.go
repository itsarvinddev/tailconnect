package display

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const (
	// VirtualDisplaysFileName holds the virtual displays to re-create when the
	// engine starts, under the engine data directory.
	VirtualDisplaysFileName = "virtual-displays.json"

	maxPersistedVirtualDisplays = 4
	restoreCreateTimeout        = 15 * time.Second
)

// VirtualSpec is what is needed to bring a virtual display back after the
// process that owned it exited.
type VirtualSpec struct {
	Width     int     `json:"width"`
	Height    int     `json:"height"`
	HiDPI     bool    `json:"hidpi"`
	RefreshHz float64 `json:"refresh_hz"`
	Name      string  `json:"name,omitempty"`
}

func specFromMode(m Mode, name string) VirtualSpec {
	return VirtualSpec{Width: m.Width, Height: m.Height, HiDPI: m.Scale == 2, RefreshHz: m.RefreshHz, Name: name}
}

func (s VirtualSpec) mode() Mode {
	scale := 1.0
	if s.HiDPI {
		scale = 2
	}
	return Mode{Width: s.Width, Height: s.Height, Scale: scale, RefreshHz: s.RefreshHz}
}

// restorableBackend is implemented by backends whose virtual displays vanish
// when the engine exits, so they must be re-created on the next start.
type restorableBackend interface {
	ownedVirtualIDs() []string
}

type transientKey struct{}

// Transient marks a Create call whose display must not be re-created after a
// restart, such as a short-lived recovery display.
func Transient(ctx context.Context) context.Context {
	return context.WithValue(ctx, transientKey{}, true)
}

func isTransient(ctx context.Context) bool {
	v, _ := ctx.Value(transientKey{}).(bool)
	return v
}

// virtualSpecEntry binds a persisted spec to the live display created from it.
// An empty displayID means the spec has not been re-created yet.
type virtualSpecEntry struct {
	spec      VirtualSpec
	displayID string
}

type virtualSpecStore struct {
	path    string
	entries []*virtualSpecEntry
}

type virtualSpecFile struct {
	Version  int           `json:"version"`
	Displays []VirtualSpec `json:"displays"`
}

// loadVirtualSpecStore reads the persisted specs. A missing or corrupt file,
// or a spec that no longer validates, is treated as absent.
func loadVirtualSpecStore(path string) *virtualSpecStore {
	store := &virtualSpecStore{path: path}
	raw, err := os.ReadFile(path)
	if err != nil {
		return store
	}
	var file virtualSpecFile
	if json.Unmarshal(raw, &file) != nil {
		return store
	}
	for _, spec := range file.Displays {
		if len(store.entries) >= maxPersistedVirtualDisplays {
			break
		}
		if spec.mode().Validate() != nil {
			continue
		}
		store.entries = append(store.entries, &virtualSpecEntry{spec: spec})
	}
	return store
}

func (s *virtualSpecStore) specs() []VirtualSpec {
	out := make([]VirtualSpec, 0, len(s.entries))
	for _, e := range s.entries {
		out = append(out, e.spec)
	}
	return out
}

func (s *virtualSpecStore) find(displayID string) *virtualSpecEntry {
	for _, e := range s.entries {
		if displayID != "" && e.displayID == displayID {
			return e
		}
	}
	return nil
}

func (s *virtualSpecStore) drop(target *virtualSpecEntry) {
	s.entries = slices.DeleteFunc(s.entries, func(e *virtualSpecEntry) bool { return e == target })
}

// dropVanished forgets specs whose display disappeared without the user
// removing it (its helper exited), so they are not resurrected later.
func (s *virtualSpecStore) dropVanished(live []string) bool {
	before := len(s.entries)
	s.entries = slices.DeleteFunc(s.entries, func(e *virtualSpecEntry) bool {
		return e.displayID != "" && !slices.Contains(live, e.displayID)
	})
	return len(s.entries) != before
}

func (s *virtualSpecStore) save() error {
	data, err := json.Marshal(virtualSpecFile{Version: 1, Displays: s.specs()})
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(s.path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o600)
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

// RestoreVirtualDisplays re-creates the virtual displays persisted under
// dataDir and keeps that list current from then on. It does nothing on
// platforms whose virtual displays outlive the engine. On GNOME the specs
// come back as displays that start when shared. Each spec is tried
// once: one that fails is logged and dropped. Run it off the start-up path.
func (m *Manager) RestoreVirtualDisplays(ctx context.Context, dataDir string) {
	if m == nil || dataDir == "" {
		return
	}
	m.mu.Lock()
	if _, ok := m.backend.(restorableBackend); !ok || m.closed || m.specs != nil {
		m.mu.Unlock()
		return
	}
	// A desktop that cannot create displays keeps the saved list untouched
	// for a later session on one that can.
	if gate, ok := m.backend.(interface{ canRestoreVirtual() bool }); ok && !gate.canRestoreVirtual() {
		m.mu.Unlock()
		return
	}
	store := loadVirtualSpecStore(filepath.Join(dataDir, VirtualDisplaysFileName))
	m.specs = store
	pending := slices.Clone(store.entries)
	m.mu.Unlock()

	for _, entry := range pending {
		m.restoreOne(ctx, entry)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.specs.save()
}

func (m *Manager) restoreOne(ctx context.Context, entry *virtualSpecEntry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || ctx.Err() != nil {
		return
	}
	createCtx, cancel := context.WithTimeout(ctx, restoreCreateTimeout)
	defer cancel()
	d, err := m.backend.create(createCtx, entry.spec.mode())
	if err != nil {
		slog.Warn("virtual display could not be restored and was forgotten",
			"width", entry.spec.Width, "height", entry.spec.Height,
			"hidpi", entry.spec.HiDPI, "refresh_hz", entry.spec.RefreshHz, "error", err)
		m.specs.drop(entry)
		return
	}
	entry.displayID = d.ID
}

// rememberCreated records a display the user created. Callers hold m.mu.
func (m *Manager) rememberCreated(ctx context.Context, d Display, mode Mode) {
	if m.specs == nil || isTransient(ctx) || d.ID == "" {
		return
	}
	if owner, ok := m.backend.(restorableBackend); ok {
		m.specs.dropVanished(owner.ownedVirtualIDs())
	}
	if len(m.specs.entries) >= maxPersistedVirtualDisplays {
		return
	}
	m.specs.entries = append(m.specs.entries, &virtualSpecEntry{spec: specFromMode(mode, d.Name), displayID: d.ID})
	_ = m.specs.save()
}

// forgetRemoved drops the spec of a display the user removed. Callers hold m.mu.
func (m *Manager) forgetRemoved(id string) {
	if m.specs == nil {
		return
	}
	if entry := m.specs.find(id); entry != nil {
		m.specs.drop(entry)
		_ = m.specs.save()
	}
}

// rememberMode keeps a persisted spec in step with a mode change. Callers hold m.mu.
func (m *Manager) rememberMode(id string, mode Mode) {
	if m.specs == nil {
		return
	}
	if entry := m.specs.find(id); entry != nil {
		entry.spec = specFromMode(mode, entry.spec.Name)
		_ = m.specs.save()
	}
}
