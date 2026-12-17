package files

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

const (
	maxCachedStages = 64
	stageLeaseTTL   = 30 * time.Second
)

func (m *Manager) retainStage(entry *transferEntry, stage *transferIO) error {
	if stage.stageLease != nil {
		return nil
	}
	select {
	case m.cachedStages <- struct{}{}:
		f := stage.stageFile
		stage.stageLease = time.AfterFunc(stageLeaseTTL, func() {
			entry.withIO(func(s *transferIO) {
				if s.stageFile == f {
					if err := m.closeStageFile(s); err != nil {
						m.rejectStage(entry, s)
					}
				}
			})
		})
		return nil
	default:
		return m.closeStageFile(stage)
	}
}

func (m *Manager) rejectStage(entry *transferEntry, stage *transferIO) {
	stage.hasher = nil
	m.mu.Lock()
	if entry.tr.Status != StatusCancelled {
		entry.tr.Status = StatusRejected
		entry.tr.UpdatedAt = time.Now().UTC()
	}
	m.mu.Unlock()
	_ = m.discardStage(entry, stage)
}

func (m *Manager) ensureStage(entry *transferEntry, stage *transferIO, path string, offset int64) error {
	if stage.stageFile != nil {
		return nil
	}
	m.mu.Lock()
	info := entry.stageInfo
	if info == nil {
		if err := m.reserveLocked(entry.tr.SizeBytes); err != nil {
			m.mu.Unlock()
			return err
		}
		entry.reserved = true
	}
	m.mu.Unlock()
	if info != nil {
		f, err := m.openOwnedStage(path, info, os.O_WRONLY, offset, false)
		if err != nil {
			return err
		}
		stage.stageFile = f
		return nil
	}
	f, created, err := m.createStage(path)
	if err != nil {
		_ = m.discardStage(entry, stage)
		return err
	}
	stage.stageFile = f
	m.mu.Lock()
	entry.stageInfo = created
	m.mu.Unlock()
	return nil
}

func (m *Manager) ownedStageInfo(path string, identity os.FileInfo) (os.FileInfo, error) {
	name := filepath.Base(path)
	info, err := m.root.Lstat(name)
	if err != nil || identity == nil || !info.Mode().IsRegular() || !os.SameFile(info, identity) {
		return nil, ErrStageChanged
	}
	pin, err := m.root.Lstat(name + pinSuffix)
	if errors.Is(err, os.ErrNotExist) {
		m.mu.RLock()
		f := m.descriptorPins[name]
		m.mu.RUnlock()
		if f != nil {
			pin, err = f.Stat()
		}
	}
	if err != nil || !pin.Mode().IsRegular() || !os.SameFile(pin, info) {
		return nil, ErrStageChanged
	}
	return info, nil
}

func (m *Manager) openOwnedStage(path string, identity os.FileInfo, flags int, size int64, complete bool) (*os.File, error) {
	if _, err := m.ownedStageInfo(path, identity); err != nil {
		return nil, err
	}
	f, err := m.root.OpenFile(filepath.Base(path), flags, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !os.SameFile(identity, info) || info.Size() < size ||
		((complete || flags == os.O_WRONLY) && info.Size() != size) ||
		(complete && !identity.ModTime().Equal(info.ModTime())) {
		_ = f.Close()
		return nil, ErrStageChanged
	}
	return f, nil
}

func (m *Manager) removeIfSame(name string, identity os.FileInfo) error {
	info, err := m.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if identity != nil && info.Mode().IsRegular() && os.SameFile(info, identity) {
		if err := m.root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (m *Manager) removeOwnedStage(path string, identity os.FileInfo) error {
	name := filepath.Base(path)
	m.mu.Lock()
	f := m.descriptorPins[name]
	delete(m.descriptorPins, name)
	m.mu.Unlock()
	if f != nil {
		return m.removeDescriptorStage(name, f)
	}
	pin, err := m.root.Lstat(name + pinSuffix)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err != nil || !pin.Mode().IsRegular() || !os.SameFile(pin, identity) {
		info, err := m.root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if os.SameFile(info, identity) {
			return ErrStageChanged
		}
		return nil
	}
	marker, err := m.verifiedMarker(name, pin)
	if err != nil {
		return err
	}
	return m.removeLinkedStage(name, pin, marker)
}

func (m *Manager) removeLinkedStage(name string, pin, marker os.FileInfo) error {
	if err := m.removeIfSame(name, pin); err != nil {
		return err
	}
	if err := m.removeIfSame(name+pinSuffix, pin); err != nil {
		return err
	}
	if marker != nil {
		return m.removeIfSame(name+ownerSuffix, marker)
	}
	return nil
}
