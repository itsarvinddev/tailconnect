// Package files implements TailConnect's file transfer offer/approval manager,
// safe filename sanitization, resumable chunk upload/download helpers, and
// end-to-end SHA-256 verification.
package files

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const maxChunkReadBytes = 16 * 1024 * 1024 // 16 MiB per ReadChunk call safety cap

var (
	ErrTransferNotFound   = errors.New("file transfer not found")
	ErrTransferNotAllowed = errors.New("file transfer is not approved for I/O")
	ErrOffsetMismatch     = errors.New("chunk offset does not match expected resumable position")
	ErrSizeExceeded       = errors.New("file transfer exceeds declared or maximum size")
	ErrStageChanged       = errors.New("staged file changed during transfer")
	ErrDigestMismatch     = errors.New("file SHA-256 digest mismatch")
)

// Status tracks a file transfer's approval and I/O lifecycle.
type Status string

const (
	StatusOffered    Status = "offered"
	StatusApproved   Status = "approved"
	StatusRejected   Status = "rejected"
	StatusInProgress Status = "in_progress"
	StatusCompleted  Status = "completed"
	StatusCancelled  Status = "cancelled"
)

// Offer describes an incoming or outgoing file transfer request.
type Offer struct {
	RoomID       string
	SenderPeerID string
	SenderName   string
	FileName     string
	SizeBytes    int64
	MIMEType     string
	ExpectedHash string // Optional lowercase hex SHA-256 digest
	// Destination selects the drop zone a completed transfer is delivered to.
	Destination Destination
	// RelativePath preserves the folder structure of a recursive drag-and-drop.
	// It must already be validated with ParseSafeRelativePath.
	RelativePath string
}

// Transfer tracks metadata and resumable progress for a single transfer.
type Transfer struct {
	ClipboardRecipients []string  `json:"-"`
	ClipboardExport     bool      `json:"-"`
	ID                  string    `json:"id"`
	RoomID              string    `json:"room_id,omitempty"`
	SenderPeerID        string    `json:"sender_peer_id"`
	SenderName          string    `json:"sender_name,omitempty"`
	SafeFileName        string    `json:"safe_file_name"`
	SizeBytes           int64     `json:"size_bytes"`
	MIMEType            string    `json:"mime_type"`
	ExpectedSHA256      string    `json:"expected_sha256,omitempty"`
	ComputedSHA256      string    `json:"computed_sha256,omitempty"`
	BytesTransferred    int64     `json:"bytes_transferred"`
	Status              Status    `json:"status"`
	Destination         string    `json:"destination,omitempty"`
	RelativePath        string    `json:"relative_path,omitempty"`
	DeliveredPath       string    `json:"delivered_path,omitempty"`
	DeliveryError       string    `json:"delivery_error,omitempty"`
	StagingPath         string    `json:"-"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// transferEntry pairs a Transfer with a per-transfer I/O mutex and incremental
// SHA-256 hasher so disk writes and Finalize never block unrelated transfers
// on the global Manager mutex or re-read multi-gigabyte files from disk.
type transferEntry struct {
	ioMu       sync.Mutex
	stageFile  *os.File
	stageLease *time.Timer
	stageInfo  os.FileInfo // identity of the file we created, read under mu or ioMu
	tr         Transfer
	hasher     hash.Hash
	hashed     int64
	reserved   bool // protected by Manager.mu
	readers    int
}

func (m *Manager) closeStageFileLocked(entry *transferEntry) error {
	if entry == nil || entry.stageFile == nil {
		return nil
	}
	if entry.stageLease != nil {
		entry.stageLease.Stop()
		entry.stageLease = nil
		<-m.cachedStages
	}
	err := entry.stageFile.Close()
	entry.stageFile = nil
	return err
}

// Manager coordinates offer approval and resumable staged file transfers.
type Manager struct {
	mu              sync.RWMutex
	stagingDir      string
	cachedStages    chan struct{}
	descriptorPins  map[string]*os.File
	maxBytes        int64
	transfers       map[string]*transferEntry
	byRoom          map[string][]*transferEntry // creation order, empty key covers all rooms
	destinationDirs DestinationDirs
	policy          StagingPolicy
	reserved        int64
	imports         int
	failedImports   []unusedImport
	readers         int
	sweepMu         sync.Mutex
	lifecycle       sync.RWMutex
	closed          bool
	drained         bool
	cleanupTimer    *time.Timer
	lease           *os.File
	root            *os.Root
}

// NewManager creates a transfer Manager writing staged files inside stagingDir.
func NewManager(stagingDir string, maxBytes int64) (*Manager, error) {
	return NewManagerWithPolicy(stagingDir, maxBytes, StagingPolicy{})
}

// NewManagerWithPolicy acquires exclusive ownership of a staging store.
func NewManagerWithPolicy(stagingDir string, maxBytes int64, policy StagingPolicy) (*Manager, error) {
	if strings.TrimSpace(stagingDir) == "" {
		return nil, errors.New("stagingDir must not be empty")
	}
	if maxBytes <= 0 {
		maxBytes = 4 * 1024 * 1024 * 1024 // 4 GiB
	}
	if err := policy.defaults(maxBytes); err != nil {
		return nil, err
	}
	m := &Manager{
		policy:       policy,
		cachedStages: make(chan struct{}, maxCachedStages),
		maxBytes:     maxBytes,
		transfers:    make(map[string]*transferEntry),
		byRoom:       make(map[string][]*transferEntry),
	}
	if err := m.openStore(stagingDir); err != nil {
		_ = m.closeStore()
		return nil, fmt.Errorf("open staging store: %w", err)
	}
	return m, nil
}

// SanitizeFileName strips directory components and unsafe control characters.
func SanitizeFileName(name string) string {
	// Normalize Windows backslashes so filepath.Base works uniformly on Linux/macOS.
	clean := strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")
	base := filepath.Base(clean)
	base = strings.Trim(base, ".")
	if base == "" || base == "/" || base == "." || base == ".." {
		return "unnamed-file"
	}
	safe := strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || r == '/' || r == '\\' || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, base)
	for len(safe) > 200 {
		_, n := utf8.DecodeLastRuneInString(safe)
		safe = safe[:len(safe)-n]
	}
	safe = strings.TrimRight(safe, ". ")
	if safe == "" {
		safe = "unnamed-file"
	}
	if validateSegment(safe) != nil {
		safe = "_" + safe
	}
	return safe
}

// CreateOffer registers a new transfer in StatusOffered (explicit approval required).
func (m *Manager) CreateOffer(offer Offer) (Transfer, error) {
	// Bound retained metadata independently of the JSON body limit. Clone
	// trimmed fields so a small substring cannot pin a large request.
	if len(offer.RoomID) > 256 || len(offer.SenderPeerID) > 256 || len(offer.SenderName) > 1024 || len(offer.MIMEType) > 1024 {
		return Transfer{}, errors.New("transfer metadata exceeds field limits")
	}
	if offer.SizeBytes < 0 || offer.SizeBytes > m.maxBytes {
		return Transfer{}, ErrSizeExceeded
	}
	if offer.SizeBytes > m.policy.MaxBytes {
		// Unlike temporary contention, this can never fit, even after cleanup.
		return Transfer{}, ErrStagingQuota
	}
	expected := strings.TrimSpace(offer.ExpectedHash)
	if expected != "" {
		if len(expected) != sha256.Size*2 {
			return Transfer{}, errors.New("expected_sha256 must contain 64 hex digits")
		}
		if _, err := hex.DecodeString(expected); err != nil {
			return Transfer{}, errors.New("expected_sha256 must contain 64 hex digits")
		}
	}
	dest, err := ParseDestination(string(offer.Destination))
	if err != nil {
		return Transfer{}, err
	}
	relPath := ""
	if strings.TrimSpace(offer.RelativePath) != "" {
		relPath, err = ParseSafeRelativePath(offer.RelativePath)
		if err != nil {
			return Transfer{}, err
		}
	}
	id, err := randomTransferID()
	if err != nil {
		return Transfer{}, err
	}
	safeName := strings.Clone(SanitizeFileName(offer.FileName))

	entry := &transferEntry{
		tr: Transfer{
			ID:             id,
			RoomID:         strings.Clone(strings.TrimSpace(offer.RoomID)),
			SenderPeerID:   strings.Clone(offer.SenderPeerID),
			SenderName:     strings.Clone(strings.TrimSpace(offer.SenderName)),
			SafeFileName:   safeName,
			SizeBytes:      offer.SizeBytes,
			MIMEType:       strings.Clone(offer.MIMEType),
			ExpectedSHA256: strings.ToLower(strings.Clone(expected)),
			Status:         StatusOffered,
			Destination:    string(dest),
			RelativePath:   relPath,
			StagingPath:    filepath.Join(m.stagingDir, id+stageSuffix),
		},
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.admitLocked(); err != nil {
		return Transfer{}, err
	}
	return m.registerLocked(entry), nil
}

// Serialize publication and timestamp assignment so concurrent imports and
// offers agree on order. Clock adjustments take the uncommon insertion path.
func (m *Manager) registerLocked(entry *transferEntry) Transfer {
	m.scheduleCleanupLocked()
	now := time.Now().UTC()
	entry.tr.CreatedAt = now
	entry.tr.UpdatedAt = now
	m.transfers[entry.tr.ID] = entry
	add := func(roomID string) {
		list := m.byRoom[roomID]
		pos := len(list)
		if pos > 0 && list[pos-1].tr.CreatedAt.After(now) {
			pos = sort.Search(pos, func(i int) bool { return list[i].tr.CreatedAt.After(now) })
		}
		m.byRoom[roomID] = slices.Insert(list, pos, entry)
	}
	add("")
	if entry.tr.RoomID != "" {
		add(entry.tr.RoomID)
	}
	return cloneTransfer(entry.tr)
}

func (m *Manager) lookup(id string) (*transferEntry, error) {
	m.mu.RLock()
	entry := m.transfers[id]
	closed := m.closed
	m.mu.RUnlock()
	if closed {
		return nil, os.ErrClosed
	}
	if entry == nil {
		return nil, ErrTransferNotFound
	}
	return entry, nil
}

func cloneTransfer(tr Transfer) Transfer {
	if len(tr.ClipboardRecipients) > 0 {
		tr.ClipboardRecipients = append([]string(nil), tr.ClipboardRecipients...)
	}
	return tr
}

// Approve allows chunk I/O for a previously offered transfer.
func (m *Manager) Approve(id string) (Transfer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return Transfer{}, os.ErrClosed
	}
	entry, ok := m.transfers[id]
	if !ok {
		return Transfer{}, ErrTransferNotFound
	}
	if entry.tr.Status == StatusApproved {
		return cloneTransfer(entry.tr), nil
	}
	if entry.tr.Status != StatusOffered {
		return Transfer{}, ErrTransferNotAllowed
	}
	entry.tr.Status = StatusApproved
	entry.tr.UpdatedAt = time.Now().UTC()
	return cloneTransfer(entry.tr), nil
}

// Reject denies a transfer offer and removes any staged partial bytes.
func (m *Manager) Reject(id string) (Transfer, error) {
	return m.abort(id, StatusRejected)
}

// Cancel aborts a transfer and removes any staged partial bytes.
func (m *Manager) Cancel(id string) (Transfer, error) {
	return m.abort(id, StatusCancelled)
}

func (m *Manager) abort(id string, status Status) (Transfer, error) {
	m.lifecycle.RLock()
	defer m.lifecycle.RUnlock()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Transfer{}, os.ErrClosed
	}
	entry := m.transfers[id]
	if entry == nil {
		m.mu.Unlock()
		return Transfer{}, ErrTransferNotFound
	}
	entry.tr.Status = status
	entry.tr.UpdatedAt = time.Now().UTC()
	snap := cloneTransfer(entry.tr)
	m.mu.Unlock()

	entry.ioMu.Lock()
	defer entry.ioMu.Unlock()
	return snap, m.discardLocked(entry)
}

// GetTransfer returns a snapshot of a transfer by ID.
func (m *Manager) GetTransfer(id string) (Transfer, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return Transfer{}, os.ErrClosed
	}
	entry, ok := m.transfers[id]
	if !ok {
		return Transfer{}, ErrTransferNotFound
	}
	return cloneTransfer(entry.tr), nil
}

// IsCompleted checks a stream's continued availability without cloning its audience.
func (m *Manager) IsCompleted(id string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	entry := m.transfers[id]
	return !m.closed && entry != nil && entry.tr.Status == StatusCompleted
}

// ListTransfers returns all transfers ordered newest first.
func (m *Manager) ListTransfers() []Transfer {
	return m.ListTransfersForRoom("")
}

// ListTransfersForRoom returns transfers belonging to roomID (or all transfers
// when roomID is empty), ordered newest first.
func (m *Manager) ListTransfersForRoom(roomID string) []Transfer {
	m.mu.RLock()
	defer m.mu.RUnlock()
	list := m.byRoom[strings.TrimSpace(roomID)]
	out := make([]Transfer, len(list))
	for i, entry := range list {
		out[len(list)-1-i] = cloneTransfer(entry.tr)
	}
	return out
}

// WriteChunk appends data at offset for a resumable upload without holding the
// global Manager mutex across disk I/O, while incrementally feeding SHA-256.
func (m *Manager) WriteChunk(id string, offset int64, data []byte) (Transfer, error) {
	m.lifecycle.RLock()
	defer m.lifecycle.RUnlock()
	entry, err := m.lookup(id)
	if err != nil {
		return Transfer{}, err
	}

	// Serialize I/O per transfer so unrelated transfers run fully in parallel.
	entry.ioMu.Lock()
	defer entry.ioMu.Unlock()

	m.mu.RLock()
	status := entry.tr.Status
	transferred := entry.tr.BytesTransferred
	sizeBytes := entry.tr.SizeBytes
	stagingPath := entry.tr.StagingPath
	m.mu.RUnlock()

	if status != StatusApproved && status != StatusInProgress {
		return Transfer{}, ErrTransferNotAllowed
	}
	if offset != transferred {
		return Transfer{}, fmt.Errorf("%w: got %d, want %d", ErrOffsetMismatch, offset, transferred)
	}
	if int64(len(data)) > sizeBytes-transferred {
		return Transfer{}, ErrSizeExceeded
	}
	if len(data) == 0 && sizeBytes != 0 {
		return Transfer{}, ErrOffsetMismatch
	}
	if err := m.ensureStage(entry, stagingPath, offset); err != nil {
		return Transfer{}, err
	}
	n, writeErr := entry.stageFile.WriteAt(data, offset)
	if writeErr != nil || n != len(data) {
		if writeErr == nil {
			writeErr = io.ErrShortWrite
		}
		// Roll back any partial bytes before letting a retry resume.
		if offset == 0 {
			_ = m.discardLocked(entry)
		} else {
			truncateErr := entry.stageFile.Truncate(offset)
			if err := m.closeStageFileLocked(entry); err != nil || truncateErr != nil {
				m.rejectStage(entry)
			}
		}
		return Transfer{}, fmt.Errorf("write chunk: %w", writeErr)
	}
	if err := m.retainStage(entry); err != nil {
		m.rejectStage(entry)
		return Transfer{}, fmt.Errorf("close staging file: %w", err)
	}

	// Stream bytes into the incremental SHA-256 hasher so Finalize runs in O(1).
	if entry.hasher == nil {
		entry.hasher = sha256.New()
	}
	if entry.hashed == offset {
		_, _ = entry.hasher.Write(data[:n])
		entry.hashed += int64(n)
	}

	m.mu.Lock()
	// Re-check cancellation race while disk write was in flight.
	if entry.tr.Status == StatusCancelled || entry.tr.Status == StatusRejected {
		m.mu.Unlock()
		_ = m.discardLocked(entry)
		return Transfer{}, ErrTransferNotAllowed
	}
	entry.tr.BytesTransferred += int64(n)
	entry.tr.Status = StatusInProgress
	entry.tr.UpdatedAt = time.Now().UTC()
	snap := cloneTransfer(entry.tr)
	m.mu.Unlock()
	return snap, nil
}

// ReadChunk reads up to maxLen bytes starting at offset for resumable downloads.
func (m *Manager) ReadChunk(id string, offset int64, maxLen int) ([]byte, error) {
	if offset < 0 || maxLen <= 0 {
		return nil, ErrOffsetMismatch
	}
	f, tr, err := m.openForRead(id, true)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if offset > tr.BytesTransferred {
		return nil, ErrOffsetMismatch
	}
	length := min(int64(maxLen), int64(maxChunkReadBytes), tr.BytesTransferred-offset)
	buf := make([]byte, length)
	if _, err := f.ReadAt(buf, offset); err != nil {
		return nil, err
	}
	return buf, nil
}

// OpenStagedFile opens a verified, completed transfer for streaming downloads.
func (m *Manager) OpenStagedFile(id string) (*StagedFile, Transfer, error) {
	return m.openForRead(id, false)
}

func (m *Manager) openForRead(id string, allowPartial bool) (*StagedFile, Transfer, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, Transfer{}, os.ErrClosed
	}
	entry := m.transfers[id]
	if entry == nil {
		m.mu.Unlock()
		return nil, Transfer{}, ErrTransferNotFound
	}
	tr, identity := cloneTransfer(entry.tr), entry.stageInfo
	if tr.Status != StatusCompleted && !(allowPartial && tr.Status == StatusInProgress) {
		m.mu.Unlock()
		return nil, Transfer{}, ErrTransferNotAllowed
	}
	entry.readers++
	m.readers++
	m.mu.Unlock()
	f, err := m.openOwnedStage(tr.StagingPath, identity, os.O_RDONLY, tr.BytesTransferred, tr.Status == StatusCompleted)
	if err != nil {
		m.releaseReader(entry)
		return nil, Transfer{}, err
	}
	return &StagedFile{File: f, manager: m, entry: entry}, tr, nil
}

// Finalize checks the staged identity and size, then finishes the incremental
// SHA-256 without rereading the file or holding the manager lock during I/O.
func (m *Manager) Finalize(id string) (Transfer, error) {
	m.lifecycle.RLock()
	defer m.lifecycle.RUnlock()
	entry, err := m.lookup(id)
	if err != nil {
		return Transfer{}, err
	}

	entry.ioMu.Lock()
	defer entry.ioMu.Unlock()

	m.mu.RLock()
	status := entry.tr.Status
	transferred := entry.tr.BytesTransferred
	sizeBytes := entry.tr.SizeBytes
	stagingPath := entry.tr.StagingPath
	expectedSHA := entry.tr.ExpectedSHA256
	m.mu.RUnlock()

	if status != StatusApproved && status != StatusInProgress {
		return Transfer{}, ErrTransferNotAllowed
	}
	if transferred != sizeBytes {
		return Transfer{}, fmt.Errorf("incomplete transfer: %d of %d bytes received", transferred, sizeBytes)
	}
	if sizeBytes == 0 && entry.stageInfo == nil {
		if err := m.ensureStage(entry, stagingPath, 0); err != nil {
			return Transfer{}, err
		}
	}
	if err := m.closeStageFileLocked(entry); err != nil {
		m.rejectStage(entry)
		return Transfer{}, fmt.Errorf("close staging file: %w", err)
	}
	info, err := m.ownedStageInfo(stagingPath, entry.stageInfo)
	if err != nil || info.Size() != sizeBytes || entry.hashed != sizeBytes {
		m.rejectStage(entry)
		return Transfer{}, ErrStageChanged
	}
	if entry.hasher == nil {
		entry.hasher = sha256.New()
	}
	digest := hex.EncodeToString(entry.hasher.Sum(nil))

	m.mu.Lock()
	if entry.tr.Status == StatusCancelled || entry.tr.Status == StatusRejected {
		m.mu.Unlock()
		return Transfer{}, ErrTransferNotAllowed
	}
	entry.hasher = nil
	entry.stageInfo = info
	entry.tr.ComputedSHA256 = digest
	if expectedSHA != "" && expectedSHA != digest {
		entry.tr.Status = StatusRejected
		entry.tr.UpdatedAt = time.Now().UTC()
		m.mu.Unlock()
		_ = m.discardLocked(entry)
		return Transfer{}, fmt.Errorf("%w: expected %s, got %s", ErrDigestMismatch, expectedSHA, digest)
	}
	entry.tr.Status = StatusCompleted
	entry.tr.UpdatedAt = time.Now().UTC()
	snap := cloneTransfer(entry.tr)
	m.mu.Unlock()
	return snap, nil
}

// ComputeFileSHA256 streams a file and returns its lowercase hex SHA-256 digest.
func ComputeFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func randomTransferID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "tr_" + hex.EncodeToString(buf), nil
}

// SetDeliveryError reports destination failures without losing the verified staged copy.
func (m *Manager) SetDeliveryError(id, message string) Transfer {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.transfers[id]; e != nil {
		e.tr.DeliveryError = message
		e.tr.UpdatedAt = time.Now().UTC()
		return cloneTransfer(e.tr)
	}
	return Transfer{}
}

// Close stops cleanup and closes staged writers. Live readers retain their
// staged file and directory lease until the final reader closes.
func (m *Manager) Close() error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	m.sweepMu.Lock()
	defer m.sweepMu.Unlock()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	if m.cleanupTimer != nil {
		m.cleanupTimer.Stop()
	}
	entries := make([]*transferEntry, 0, len(m.transfers))
	for _, entry := range m.transfers {
		entries = append(entries, entry)
	}
	m.mu.Unlock()

	var errs []error
	for _, entry := range entries {
		entry.ioMu.Lock()
		if err := m.closeStageFileLocked(entry); err != nil {
			errs = append(errs, err)
		}
		entry.ioMu.Unlock()
	}
	m.mu.Lock()
	m.drained = true
	if m.readers == 0 {
		errs = append(errs, m.closeStore())
	}
	m.mu.Unlock()
	return errors.Join(errs...)
}
