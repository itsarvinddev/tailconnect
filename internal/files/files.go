// Package files implements TailAssist's file transfer offer/approval manager,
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
	ioMu      sync.Mutex
	stageFile *os.File
	tr        Transfer
	hasher    hash.Hash
	hashed    int64
}

func closeStageFileLocked(entry *transferEntry) error {
	if entry == nil || entry.stageFile == nil {
		return nil
	}
	err := entry.stageFile.Close()
	entry.stageFile = nil
	return err
}

// Manager coordinates offer approval and resumable staged file transfers.
type Manager struct {
	mu              sync.Mutex
	stagingDir      string
	maxBytes        int64
	transfers       map[string]*transferEntry
	destinationDirs DestinationDirs
}

// NewManager creates a transfer Manager writing staged files inside stagingDir.
func NewManager(stagingDir string, maxBytes int64) (*Manager, error) {
	if strings.TrimSpace(stagingDir) == "" {
		return nil, errors.New("stagingDir must not be empty")
	}
	if maxBytes <= 0 {
		maxBytes = 4 * 1024 * 1024 * 1024 // 4 GiB
	}
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		return nil, fmt.Errorf("create staging dir: %w", err)
	}
	return &Manager{
		stagingDir: stagingDir,
		maxBytes:   maxBytes,
		transfers:  make(map[string]*transferEntry),
	}, nil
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
	if offer.SizeBytes < 0 || offer.SizeBytes > m.maxBytes {
		return Transfer{}, ErrSizeExceeded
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
	safeName := SanitizeFileName(offer.FileName)
	now := time.Now().UTC()

	entry := &transferEntry{
		tr: Transfer{
			ID:             id,
			RoomID:         strings.TrimSpace(offer.RoomID),
			SenderPeerID:   offer.SenderPeerID,
			SenderName:     strings.TrimSpace(offer.SenderName),
			SafeFileName:   safeName,
			SizeBytes:      offer.SizeBytes,
			MIMEType:       offer.MIMEType,
			ExpectedSHA256: strings.ToLower(strings.TrimSpace(offer.ExpectedHash)),
			Status:         StatusOffered,
			Destination:    string(dest),
			RelativePath:   relPath,
			StagingPath:    filepath.Join(m.stagingDir, id+"-"+safeName),
			CreatedAt:      now,
			UpdatedAt:      now,
		},
		hasher: sha256.New(),
	}

	m.mu.Lock()
	m.transfers[id] = entry
	snap := entry.tr
	m.mu.Unlock()
	return snap, nil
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
	m.mu.Lock()
	entry, ok := m.transfers[id]
	if !ok {
		m.mu.Unlock()
		return Transfer{}, ErrTransferNotFound
	}
	entry.tr.Status = StatusRejected
	entry.tr.UpdatedAt = time.Now().UTC()
	path := entry.tr.StagingPath
	snap := entry.tr
	m.mu.Unlock()

	entry.ioMu.Lock()
	_ = closeStageFileLocked(entry)
	_ = os.Remove(path)
	entry.ioMu.Unlock()
	return snap, nil
}

// Cancel aborts a transfer and removes any staged partial bytes.
func (m *Manager) Cancel(id string) (Transfer, error) {
	m.mu.Lock()
	entry, ok := m.transfers[id]
	if !ok {
		m.mu.Unlock()
		return Transfer{}, ErrTransferNotFound
	}
	entry.tr.Status = StatusCancelled
	entry.tr.UpdatedAt = time.Now().UTC()
	path := entry.tr.StagingPath
	snap := entry.tr
	m.mu.Unlock()

	entry.ioMu.Lock()
	_ = closeStageFileLocked(entry)
	_ = os.Remove(path)
	entry.ioMu.Unlock()
	return snap, nil
}

// GetTransfer returns a snapshot of a transfer by ID.
func (m *Manager) GetTransfer(id string) (Transfer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.transfers[id]
	if !ok {
		return Transfer{}, ErrTransferNotFound
	}
	return cloneTransfer(entry.tr), nil
}

// ListTransfers returns all transfers ordered newest first.
func (m *Manager) ListTransfers() []Transfer {
	return m.ListTransfersForRoom("")
}

// ListTransfersForRoom returns transfers belonging to roomID (or all transfers
// when roomID is empty), ordered newest first.
func (m *Manager) ListTransfersForRoom(roomID string) []Transfer {
	m.mu.Lock()
	defer m.mu.Unlock()
	roomID = strings.TrimSpace(roomID)
	out := make([]Transfer, 0, len(m.transfers))
	for _, entry := range m.transfers {
		if roomID != "" && entry.tr.RoomID != roomID {
			continue
		}
		out = append(out, cloneTransfer(entry.tr))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

// WriteChunk appends data at offset for a resumable upload without holding the
// global Manager mutex across disk I/O, while incrementally feeding SHA-256.
func (m *Manager) WriteChunk(id string, offset int64, data []byte) (Transfer, error) {
	m.mu.Lock()
	entry, ok := m.transfers[id]
	if !ok {
		m.mu.Unlock()
		return Transfer{}, ErrTransferNotFound
	}
	m.mu.Unlock()

	// Serialize I/O per transfer so unrelated transfers run fully in parallel.
	entry.ioMu.Lock()
	defer entry.ioMu.Unlock()

	m.mu.Lock()
	status := entry.tr.Status
	transferred := entry.tr.BytesTransferred
	sizeBytes := entry.tr.SizeBytes
	stagingPath := entry.tr.StagingPath
	m.mu.Unlock()

	if status != StatusApproved && status != StatusInProgress {
		return Transfer{}, ErrTransferNotAllowed
	}
	if offset != transferred {
		return Transfer{}, fmt.Errorf("%w: got %d, want %d", ErrOffsetMismatch, offset, transferred)
	}
	if transferred+int64(len(data)) > sizeBytes {
		return Transfer{}, ErrSizeExceeded
	}

	if entry.stageFile == nil {
		f, err := os.OpenFile(stagingPath, os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return Transfer{}, fmt.Errorf("open staging file: %w", err)
		}
		entry.stageFile = f
	}
	n, writeErr := entry.stageFile.WriteAt(data, offset)
	if writeErr != nil {
		_ = closeStageFileLocked(entry)
		return Transfer{}, fmt.Errorf("write chunk: %w", writeErr)
	}

	// Stream bytes into the incremental SHA-256 hasher so Finalize runs in O(1).
	if entry.hasher != nil && entry.hashed == offset {
		_, _ = entry.hasher.Write(data[:n])
		entry.hashed += int64(n)
	}

	m.mu.Lock()
	// Re-check cancellation race while disk write was in flight.
	if entry.tr.Status == StatusCancelled || entry.tr.Status == StatusRejected {
		m.mu.Unlock()
		_ = closeStageFileLocked(entry)
		_ = os.Remove(stagingPath)
		return Transfer{}, ErrTransferNotAllowed
	}
	entry.tr.BytesTransferred += int64(n)
	entry.tr.Status = StatusInProgress
	entry.tr.UpdatedAt = time.Now().UTC()
	snap := entry.tr
	m.mu.Unlock()
	return snap, nil
}

// ReadChunk reads up to maxLen bytes starting at offset for resumable downloads.
func (m *Manager) ReadChunk(id string, offset int64, maxLen int) ([]byte, error) {
	if offset < 0 || maxLen <= 0 {
		return nil, ErrOffsetMismatch
	}
	if maxLen > maxChunkReadBytes {
		maxLen = maxChunkReadBytes
	}
	m.mu.Lock()
	entry, ok := m.transfers[id]
	if !ok {
		m.mu.Unlock()
		return nil, ErrTransferNotFound
	}
	path := entry.tr.StagingPath
	m.mu.Unlock()

	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	buf := make([]byte, maxLen)
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:n], nil
}

// OpenStagedFile opens the staged transfer file for zero-copy streaming downloads
// (full files or arbitrary HTTP Range slices without buffering into RAM).
func (m *Manager) OpenStagedFile(id string) (*os.File, Transfer, error) {
	m.mu.Lock()
	entry, ok := m.transfers[id]
	if !ok {
		m.mu.Unlock()
		return nil, Transfer{}, ErrTransferNotFound
	}
	snap := entry.tr
	path := entry.tr.StagingPath
	m.mu.Unlock()

	f, err := os.Open(path)
	if err != nil {
		return nil, Transfer{}, err
	}
	return f, snap, nil
}

// Finalize verifies size and SHA-256 digest (using the O(1) incremental hasher
// when all bytes streamed sequentially, falling back to streaming disk hash)
// without holding the global Manager mutex during disk I/O.
func (m *Manager) Finalize(id string) (Transfer, error) {
	m.mu.Lock()
	entry, ok := m.transfers[id]
	if !ok {
		m.mu.Unlock()
		return Transfer{}, ErrTransferNotFound
	}
	m.mu.Unlock()

	entry.ioMu.Lock()
	defer entry.ioMu.Unlock()

	m.mu.Lock()
	status := entry.tr.Status
	transferred := entry.tr.BytesTransferred
	sizeBytes := entry.tr.SizeBytes
	stagingPath := entry.tr.StagingPath
	expectedSHA := entry.tr.ExpectedSHA256
	m.mu.Unlock()

	if status != StatusApproved && status != StatusInProgress {
		return Transfer{}, ErrTransferNotAllowed
	}
	if transferred != sizeBytes {
		return Transfer{}, fmt.Errorf("incomplete transfer: %d of %d bytes received", transferred, sizeBytes)
	}
	if err := closeStageFileLocked(entry); err != nil {
		return Transfer{}, fmt.Errorf("close staging file: %w", err)
	}
	if sizeBytes == 0 {
		// Ensure a staged empty file exists for 0-byte approved transfers.
		if f, err := os.OpenFile(stagingPath, os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_ = f.Close()
		}
	}

	var (
		digest string
		err    error
	)
	if entry.hasher != nil && entry.hashed == sizeBytes {
		digest = hex.EncodeToString(entry.hasher.Sum(nil))
	} else {
		digest, err = ComputeFileSHA256(stagingPath)
		if err != nil {
			return Transfer{}, err
		}
	}

	m.mu.Lock()
	if entry.tr.Status == StatusCancelled || entry.tr.Status == StatusRejected {
		m.mu.Unlock()
		return Transfer{}, ErrTransferNotAllowed
	}
	entry.tr.ComputedSHA256 = digest
	if expectedSHA != "" && expectedSHA != digest {
		entry.tr.Status = StatusRejected
		entry.tr.UpdatedAt = time.Now().UTC()
		m.mu.Unlock()
		_ = os.Remove(stagingPath)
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

// Close flushes and closes any open staging file handles held by in-progress
// transfers so OS file locks (notably on Windows) are released cleanly.
func (m *Manager) Close() error {
	m.mu.Lock()
	entries := make([]*transferEntry, 0, len(m.transfers))
	for _, entry := range m.transfers {
		entries = append(entries, entry)
	}
	m.mu.Unlock()

	var errs []error
	for _, entry := range entries {
		entry.ioMu.Lock()
		if err := closeStageFileLocked(entry); err != nil {
			errs = append(errs, err)
		}
		entry.ioMu.Unlock()
	}
	return errors.Join(errs...)
}
