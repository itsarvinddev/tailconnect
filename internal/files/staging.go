package files

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

const maxCachedStages = 64

// Reuse descriptors across adjacent chunks, but never pin one indefinitely
// for an abandoned upload. Under pressure, close immediately and reopen with
// identity and size checks on the next chunk. All callers hold ioMu.
func (m *Manager) retainStage(entry *transferEntry) error {
	if entry.stageLease != nil {
		return nil
	}
	select {
	case m.cachedStages <- struct{}{}:
		f := entry.stageFile
		entry.stageLease = time.AfterFunc(30*time.Second, func() {
			entry.ioMu.Lock()
			defer entry.ioMu.Unlock()
			if entry.stageFile == f {
				if err := m.closeStageFileLocked(entry); err != nil {
					m.rejectStage(entry)
				}
			}
		})
		return nil
	default:
		return m.closeStageFileLocked(entry)
	}
}

// A failed final write cannot resume at the advertised offset. Preserve a
// concurrent cancellation and only delete a file we actually created.
func (m *Manager) rejectStage(entry *transferEntry) {
	entry.hasher = nil
	m.mu.Lock()
	if entry.tr.Status != StatusCancelled {
		entry.tr.Status = StatusRejected
		entry.tr.UpdatedAt = time.Now().UTC()
	}
	m.mu.Unlock()
	_ = m.discardLocked(entry)
}

// ensureStage runs under the transfer's I/O lock. Only the first open creates
// a file, and it must never follow or overwrite an existing directory entry.
func (m *Manager) ensureStage(entry *transferEntry, path string, offset int64) error {
	if entry.stageFile != nil {
		return nil
	}
	if entry.stageInfo != nil {
		f, err := m.openOwnedStage(path, entry.stageInfo, os.O_WRONLY, offset, false)
		if err != nil {
			return err
		}
		entry.stageFile = f
		return nil
	}
	m.mu.Lock()
	if err := m.reserveLocked(entry.tr.SizeBytes); err != nil {
		m.mu.Unlock()
		return err
	}
	entry.reserved = true
	m.mu.Unlock()
	f, info, err := m.createStage(path)
	if err != nil {
		_ = m.discardLocked(entry)
		return err
	}
	entry.stageFile = f
	m.mu.Lock()
	entry.stageInfo = info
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

// Recheck the opened descriptor as the path can change between Lstat and Open.
// A partial read can race an append, but must never expose uncommitted bytes.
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
		// A missing pin makes an apparently unchanged primary ambiguous.
		// Keep its quota until it is removed or the pin is restored.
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
