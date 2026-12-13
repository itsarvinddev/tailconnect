package files

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"
	"weak"
)

var (
	ErrStagingQuota  = errors.New("file staging byte quota exhausted")
	ErrTransferLimit = errors.New("file transfer record limit reached")
	ErrStagingBusy   = errors.New("another file manager is using this staging directory")
)

// StagingPolicy limits temporary copies, including local clipboard exports.
// Zero fields use the defaults. User-owned destination copies are never evicted.
type StagingPolicy struct {
	MaxBytes        int64
	MaxTransfers    int
	IdleTTL         time.Duration
	CompletedTTL    time.Duration
	CleanupInterval time.Duration
}

type StagingUsage struct {
	ReservedBytes int64
	MaxBytes      int64
	Transfers     int
	MaxTransfers  int
}

func (p *StagingPolicy) defaults(fileLimit int64) error {
	if p.MaxBytes < 0 || p.MaxTransfers < 0 || p.IdleTTL < 0 || p.CompletedTTL < 0 || p.CleanupInterval < 0 {
		return errors.New("negative staging policy limit")
	}
	if p.MaxBytes == 0 {
		p.MaxBytes = max(16<<30, fileLimit)
	}
	if p.MaxTransfers == 0 {
		p.MaxTransfers = 8192
	}
	if p.IdleTTL == 0 {
		p.IdleTTL = time.Hour
	}
	if p.CompletedTTL == 0 {
		p.CompletedTTL = 24 * time.Hour
	}
	if p.CleanupInterval == 0 {
		p.CleanupInterval = min(5*time.Minute, p.IdleTTL, p.CompletedTTL)
	}
	return nil
}

// Usage includes pending clipboard imports and the entire declared size of each
// started upload. A partial transfer cannot consume space promised to another.
func (m *Manager) Usage() StagingUsage {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return StagingUsage{
		ReservedBytes: m.reserved, MaxBytes: m.policy.MaxBytes,
		Transfers: len(m.transfers) + m.imports, MaxTransfers: m.policy.MaxTransfers,
	}
}

// CheckStagingCapacity lets a transport refuse the initial payload before
// buffering or pacing it. WriteChunk still reserves under lock before writing.
func (m *Manager) CheckStagingCapacity(id string) error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	e := m.transfers[id]
	if e == nil {
		return ErrTransferNotFound
	}
	if !e.reserved && e.tr.SizeBytes > m.policy.MaxBytes-m.reserved {
		return ErrStagingQuota
	}
	return nil
}

// Hold the manager lock only for admission and in-memory accounting.
func (m *Manager) reserveLocked(size int64) error {
	if size > m.policy.MaxBytes-m.reserved {
		return ErrStagingQuota
	}
	m.reserved += size
	return nil
}

// Terminal, already cleaned records can be dropped early under pressure. Never
// evict an offer or a completed download just to admit another client.
func (m *Manager) admitLocked() error {
	if m.closed {
		return os.ErrClosed
	}
	if len(m.transfers)+m.imports < m.policy.MaxTransfers {
		return nil
	}
	remaining := max(1, m.policy.MaxTransfers/8)
	for _, e := range m.byRoom[""] {
		if e.reserved || e.readers > 0 || (e.tr.Status != StatusCancelled && e.tr.Status != StatusRejected) {
			continue
		}
		delete(m.transfers, e.tr.ID)
		remaining--
		if remaining == 0 {
			break
		}
	}
	if len(m.transfers)+m.imports >= m.policy.MaxTransfers {
		return ErrTransferLimit
	}
	m.compactLocked()
	return nil
}

func (m *Manager) compactLocked() {
	for room, entries := range m.byRoom {
		entries = slices.DeleteFunc(entries, func(e *transferEntry) bool {
			return m.transfers[e.tr.ID] != e
		})
		if len(entries) == 0 {
			delete(m.byRoom, room)
		} else {
			m.byRoom[room] = entries
		}
	}
}

// Each timer holds a weak reference so a discarded manager does not stay alive
// indefinitely. Close stops scheduling and waits for any in-flight sweep.
func (m *Manager) scheduleCleanupLocked() {
	if m.cleanupTimer != nil || m.closed {
		return
	}
	ref := weak.Make(m)
	m.cleanupTimer = time.AfterFunc(m.policy.CleanupInterval, func() {
		if mgr := ref.Value(); mgr != nil {
			_ = mgr.Cleanup()
			mgr.mu.Lock()
			mgr.cleanupTimer = nil
			if len(mgr.transfers) > 0 || len(mgr.failedImports) > 0 {
				mgr.scheduleCleanupLocked()
			}
			mgr.mu.Unlock()
		}
	})
}

func (m *Manager) expiredLocked(e *transferEntry, now time.Time) bool {
	if e.readers > 0 {
		return false
	}
	ttl := m.policy.IdleTTL
	switch e.tr.Status {
	case StatusCompleted:
		ttl = m.policy.CompletedTTL
	case StatusCancelled, StatusRejected:
		if e.reserved {
			return true // retry a failed unlink
		}
	}
	return now.Sub(e.tr.UpdatedAt) >= ttl
}

// A failed local copy never becomes public transfer metadata. Until its
// file can be reclaimed, keep both quota reservations and retry on sweep.
type unusedImport struct {
	path     string
	identity os.FileInfo
	size     int64
}

func (m *Manager) dropImport(stage unusedImport) error {
	var err error
	if stage.identity != nil {
		err = m.removeOwnedStage(stage.path, stage.identity)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		m.failedImports = append(m.failedImports, stage)
		m.scheduleCleanupLocked()
	} else {
		m.imports--
		m.reserved -= stage.size
	}
	return err
}

// Cleanup removes idle stages and bounded history from both indexes. Disk
// operations run outside mu. Skip busy transfers and recheck under their I/O
// lock so an upload making progress during the initial scan cannot be evicted.
func (m *Manager) Cleanup() error {
	m.sweepMu.Lock()
	defer m.sweepMu.Unlock()
	now := time.Now()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return os.ErrClosed
	}
	failed := m.failedImports
	m.failedImports = nil
	m.mu.Unlock()
	var firstErr error
	for _, stage := range failed {
		if err := m.dropImport(stage); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	m.mu.RLock()
	var candidates []*transferEntry
	for _, e := range m.transfers {
		if m.expiredLocked(e, now) {
			candidates = append(candidates, e)
		}
	}
	m.mu.RUnlock()
	removed := candidates[:0]
	for _, e := range candidates {
		if !e.ioMu.TryLock() {
			continue
		}
		m.mu.Lock()
		if m.transfers[e.tr.ID] != e || !m.expiredLocked(e, now) {
			m.mu.Unlock()
			e.ioMu.Unlock()
			continue
		}
		e.tr.Status = StatusCancelled
		m.mu.Unlock()
		if err := m.discardLocked(e); err == nil {
			removed = append(removed, e)
		} else if firstErr == nil {
			firstErr = fmt.Errorf("remove expired stage: %w", err)
		}
		e.ioMu.Unlock()
	}
	if len(removed) > 0 {
		m.mu.Lock()
		for _, e := range removed {
			if m.transfers[e.tr.ID] == e {
				delete(m.transfers, e.tr.ID)
			}
		}
		m.compactLocked()
		m.mu.Unlock()
	}
	return firstErr
}

// discardLocked runs under ioMu. Keep the reservation until the last reader
// releases its descriptor, even where unlinking an open file is supported.
func (m *Manager) discardLocked(e *transferEntry) error {
	closeErr := m.closeStageFileLocked(e)
	e.hasher = nil
	m.mu.RLock()
	readers := e.readers
	path := e.tr.StagingPath
	m.mu.RUnlock()
	if readers > 0 {
		return closeErr
	}
	if e.stageInfo != nil {
		if err := m.removeOwnedStage(path, e.stageInfo); err != nil {
			return err
		}
	}
	m.mu.Lock()
	if e.reserved {
		m.reserved -= e.tr.SizeBytes
		e.reserved = false
	}
	e.stageInfo = nil
	m.mu.Unlock()
	return closeErr
}

// StagedFile pins a verified download until Close, even across a cleanup tick.
type StagedFile struct {
	*os.File
	manager *Manager
	entry   *transferEntry
	once    sync.Once
	err     error
}

func (f *StagedFile) Close() error {
	f.once.Do(func() {
		f.err = f.File.Close()
		f.manager.releaseReader(f.entry)
	})
	return f.err
}

func (m *Manager) releaseReader(e *transferEntry) {
	m.mu.Lock()
	e.readers--
	last := e.readers == 0 && (e.tr.Status == StatusCancelled || e.tr.Status == StatusRejected)
	m.mu.Unlock()
	// Deliver also holds ioMu while its reader is open. In that case the
	// cancelling operation will remove the stage after delivery unwinds.
	if last && e.ioMu.TryLock() {
		_ = m.discardLocked(e)
		e.ioMu.Unlock()
	}
	m.mu.Lock()
	m.readers--
	if m.closed && m.readers == 0 && m.drained {
		_ = m.closeStore()
	}
	m.mu.Unlock()
}
