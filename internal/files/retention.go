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

func (m *Manager) Usage() StagingUsage {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return StagingUsage{
		ReservedBytes: m.reserved, MaxBytes: m.policy.MaxBytes,
		Transfers: len(m.transfers) + m.imports, MaxTransfers: m.policy.MaxTransfers,
	}
}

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

func (m *Manager) reserveLocked(size int64) error {
	if size > m.policy.MaxBytes-m.reserved {
		return ErrStagingQuota
	}
	m.reserved += size
	return nil
}

func (m *Manager) admitLocked() error {
	if m.closed {
		return os.ErrClosed
	}
	if len(m.transfers)+m.imports < m.policy.MaxTransfers {
		return nil
	}
	remaining := max(1, m.policy.MaxTransfers/8)
	for _, e := range m.byRoom[allRoomsKey] {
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
			return true
		}
	}
	return now.Sub(e.tr.UpdatedAt) >= ttl
}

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
		e.tryWithIO(func(stage *transferIO) {
			m.mu.Lock()
			if m.transfers[e.tr.ID] != e || !m.expiredLocked(e, now) {
				m.mu.Unlock()
				return
			}
			e.tr.Status = StatusCancelled
			m.mu.Unlock()
			if err := m.discardStage(e, stage); err == nil {
				removed = append(removed, e)
			} else if firstErr == nil {
				firstErr = fmt.Errorf("remove expired stage: %w", err)
			}
		})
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

func (m *Manager) discardStage(e *transferEntry, stage *transferIO) error {
	closeErr := m.closeStageFile(stage)
	stage.hasher = nil
	m.mu.RLock()
	readers := e.readers
	path := e.tr.StagingPath
	stageInfo := e.stageInfo
	m.mu.RUnlock()
	if readers > 0 {
		return closeErr
	}
	if stageInfo != nil {
		if err := m.removeOwnedStage(path, stageInfo); err != nil {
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
	if last {
		e.tryWithIO(func(stage *transferIO) {
			_ = m.discardStage(e, stage)
		})
	}
	m.mu.Lock()
	m.readers--
	if m.closed && m.readers == 0 && m.drained {
		_ = m.closeStore()
	}
	m.mu.Unlock()
}
