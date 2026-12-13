package files

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	stagingArea = ".tailassist-stages-v1"
	stagingLock = ".tailassist-stage.lock"
	stageSuffix = ".stage"
	ownerSuffix = ".owner"
	pinSuffix   = ".pin"
	ownerMagic  = "TailAssistStage1"
)

// Only the process holding the OS lease may create stages or reclaim orphans.
// The lock file is persistent, but closing its descriptor (including process
// exit) releases the lease. Older, unmarked flat files are left untouched.
func (m *Manager) openStore(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return errors.New("staging directory must be a real directory")
	}
	parent, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	if info, err := parent.Lstat(stagingLock); err == nil && !info.Mode().IsRegular() {
		return errors.New("invalid staging lock")
	}
	m.lease, err = parent.OpenFile(stagingLock, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if err := lockStaging(m.lease); err != nil {
		return err
	}
	lockInfo, err := m.lease.Stat()
	if err != nil {
		return err
	}
	current, err := parent.Lstat(stagingLock)
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(lockInfo, current) {
		return errors.New("staging lock changed")
	}
	if err := parent.Mkdir(stagingArea, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := parent.Lstat(stagingArea)
	if err != nil || !info.IsDir() {
		return errors.New("invalid staging area")
	}
	m.root, err = parent.OpenRoot(stagingArea)
	if err != nil {
		return err
	}
	actual, err := m.root.Stat(".")
	if err != nil || !os.SameFile(info, actual) {
		return errors.New("staging area changed")
	}
	m.stagingDir = filepath.Join(dir, stagingArea)
	return m.reclaimOrphans()
}

func (m *Manager) closeStore() error {
	var err error
	// The last reader has drained. Filesystems without hard links cannot
	// safely prove ownership on restart, so retire these stages now.
	for name, pin := range m.descriptorPins {
		err = errors.Join(err, m.removeDescriptorStage(name, pin))
		delete(m.descriptorPins, name)
	}
	if m.root != nil {
		err = errors.Join(err, m.root.Close())
	}
	if m.lease != nil {
		err = errors.Join(err, m.lease.Close())
	}
	return err
}

// Record the file's volume and index before writing any payload. A matching
// path alone must never authorize deletion after a restart. Owner records
// contain no paths, credentials, clipboard data or transfer metadata.
func (m *Manager) createStage(path string) (*os.File, os.FileInfo, error) {
	name := filepath.Base(path)
	f, err := m.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, nil, fmt.Errorf("create staging file: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	// The extra link prevents the inode from being reused if the stage is
	// deleted and a different file is created at the same path. It shares
	// the payload blocks and is held until the primary name is retired.
	if err := m.root.Link(name, name+pinSuffix); err != nil {
		if !errors.Is(err, os.ErrExist) {
			err = m.pinDescriptor(name, info)
			if err == nil {
				return f, info, nil
			}
		}
		_ = f.Close()
		_ = m.removeIfSame(name, info)
		return nil, nil, fmt.Errorf("pin staging file: %w", err)
	}
	identity, err := stageID(f)
	if err == nil {
		_, err = m.ownedStageInfo(path, info)
	}
	if err == nil {
		var owner *os.File
		owner, err = m.root.OpenFile(name+ownerSuffix, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			var data [len(ownerMagic) + 16]byte
			copy(data[:], ownerMagic)
			binary.LittleEndian.PutUint64(data[len(ownerMagic):], identity[0])
			binary.LittleEndian.PutUint64(data[len(ownerMagic)+8:], identity[1])
			_, writeErr := owner.Write(data[:])
			err = errors.Join(writeErr, owner.Close())
		}
	}
	if err != nil {
		_ = f.Close()
		_ = m.removeIfSame(name, info)
		_ = m.removeIfSame(name+pinSuffix, info)
		return nil, nil, fmt.Errorf("mark staging file: %w", err)
	}
	return f, info, nil
}

// On volumes without hard links a live descriptor can pin the identity
// until cleanup. Never leave an unbounded number of these handles open.
func (m *Manager) pinDescriptor(name string, identity os.FileInfo) error {
	pin, err := m.root.Open(name)
	if err != nil {
		return err
	}
	info, err := pin.Stat()
	if err != nil || !os.SameFile(identity, info) {
		_ = pin.Close()
		return ErrStageChanged
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.descriptorPins) >= maxCachedStages {
		_ = pin.Close()
		return ErrTransferLimit
	}
	if m.descriptorPins == nil {
		m.descriptorPins = make(map[string]*os.File)
	}
	m.descriptorPins[name] = pin
	return nil
}

func (m *Manager) removeDescriptorStage(name string, pin *os.File) error {
	info, err := pin.Stat()
	// Windows requires closing the handle before unlinking its path.
	err = errors.Join(err, pin.Close())
	if err != nil {
		return err
	}
	return m.removeIfSame(name, info)
}

// Read exactly one small, recognized marker. Its recorded identity must
// match the pinned file before we can remove the marker or recover an orphan.
func (m *Manager) verifiedMarker(name string, pin os.FileInfo) (os.FileInfo, error) {
	var data [len(ownerMagic) + 16]byte
	info, err := m.root.Lstat(name + ownerSuffix)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != int64(len(data)) {
		return nil, nil
	}
	f, err := m.root.Open(name + ownerSuffix)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := io.ReadFull(f, data[:]); err != nil {
		return nil, err
	}
	if string(data[:len(ownerMagic)]) != ownerMagic {
		return nil, nil
	}
	linked, err := m.root.Open(name + pinSuffix)
	if err != nil {
		return nil, err
	}
	defer linked.Close()
	actual, err := linked.Stat()
	if err != nil || !os.SameFile(pin, actual) {
		return nil, ErrStageChanged
	}
	identity, err := stageID(linked)
	if err != nil {
		return nil, err
	}
	if binary.LittleEndian.Uint64(data[len(ownerMagic):]) != identity[0] ||
		binary.LittleEndian.Uint64(data[len(ownerMagic)+8:]) != identity[1] {
		return nil, nil
	}
	return info, nil
}

func (m *Manager) reclaimOrphans() error {
	dir, err := m.root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	for {
		entries, err := dir.ReadDir(128)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			id, ok := strings.CutSuffix(name, stageSuffix+ownerSuffix)
			if !ok || len(id) != 19 || !strings.HasPrefix(id, "tr_") {
				continue
			}
			if _, err := hex.DecodeString(id[3:]); err != nil {
				continue
			}
			path := id + stageSuffix
			// Verify the pinned object, never a possibly reused primary name.
			info, err := m.root.Lstat(path + pinSuffix)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				continue
			}
			marker, err := m.verifiedMarker(path, info)
			if err != nil {
				return err
			}
			if marker != nil {
				if err := m.removeLinkedStage(path, info, marker); err != nil {
					return err
				}
			}
		}
	}
}
