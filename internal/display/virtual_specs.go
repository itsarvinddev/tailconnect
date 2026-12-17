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
	VirtualDisplaysFileName = "virtual-displays.json"

	maxPersistedVirtualDisplays = 4
	restoreCreateTimeout        = 15 * time.Second
)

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

type restorableBackend interface {
	ownedVirtualIDs() []string
}

type transientKey struct{}

func Transient(ctx context.Context) context.Context {
	return context.WithValue(ctx, transientKey{}, true)
}

func isTransient(ctx context.Context) bool {
	v, _ := ctx.Value(transientKey{}).(bool)
	return v
}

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

func (m *Manager) RestoreVirtualDisplays(ctx context.Context, dataDir string) {
	if m == nil || dataDir == "" {
		return
	}
	var (
		shouldRestore bool
		pending       []*virtualSpecEntry
	)
	m.withState(func(st *managerState) {
		if _, ok := st.backend.(restorableBackend); !ok || st.closed || st.specs != nil {
			return
		}
		if gate, ok := st.backend.(interface{ canRestoreVirtual() bool }); ok && !gate.canRestoreVirtual() {
			return
		}
		store := loadVirtualSpecStore(filepath.Join(dataDir, VirtualDisplaysFileName))
		st.specs = store
		pending = slices.Clone(store.entries)
		shouldRestore = true
	})
	if !shouldRestore {
		return
	}

	for _, entry := range pending {
		m.restoreOne(ctx, entry)
	}

	m.withState(func(st *managerState) {
		_ = st.specs.save()
	})
}

func (m *Manager) restoreOne(ctx context.Context, entry *virtualSpecEntry) {
	m.withState(func(st *managerState) {
		if st.closed || ctx.Err() != nil {
			return
		}
		createCtx, cancel := context.WithTimeout(ctx, restoreCreateTimeout)
		defer cancel()
		d, err := st.backend.create(createCtx, entry.spec.mode())
		if err != nil {
			slog.Warn("virtual display could not be restored and was forgotten",
				"width", entry.spec.Width, "height", entry.spec.Height,
				"hidpi", entry.spec.HiDPI, "refresh_hz", entry.spec.RefreshHz, "error", err)
			st.specs.drop(entry)
			return
		}
		entry.displayID = d.ID
	})
}

func (st *managerState) rememberCreated(ctx context.Context, d Display, mode Mode) {
	if st.specs == nil || isTransient(ctx) || d.ID == "" {
		return
	}
	if owner, ok := st.backend.(restorableBackend); ok {
		st.specs.dropVanished(owner.ownedVirtualIDs())
	}
	if len(st.specs.entries) >= maxPersistedVirtualDisplays {
		return
	}
	st.specs.entries = append(st.specs.entries, &virtualSpecEntry{spec: specFromMode(mode, d.Name), displayID: d.ID})
	_ = st.specs.save()
}

func (st *managerState) forgetRemoved(id string) {
	if st.specs == nil {
		return
	}
	if entry := st.specs.find(id); entry != nil {
		st.specs.drop(entry)
		_ = st.specs.save()
	}
}

func (st *managerState) rememberMode(id string, mode Mode) {
	if st.specs == nil {
		return
	}
	if entry := st.specs.find(id); entry != nil {
		entry.spec = specFromMode(mode, entry.spec.Name)
		_ = st.specs.save()
	}
}
