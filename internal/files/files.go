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
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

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
}

// Transfer tracks metadata and resumable progress for a single transfer.
type Transfer struct {
	ID               string    `json:"id"`
	RoomID           string    `json:"room_id,omitempty"`
	SenderPeerID     string    `json:"sender_peer_id"`
	SenderName       string    `json:"sender_name,omitempty"`
	SafeFileName     string    `json:"safe_file_name"`
	SizeBytes        int64     `json:"size_bytes"`
	MIMEType         string    `json:"mime_type"`
	ExpectedSHA256   string    `json:"expected_sha256,omitempty"`
	ComputedSHA256   string    `json:"computed_sha256,omitempty"`
	BytesTransferred int64     `json:"bytes_transferred"`
	Status           Status    `json:"status"`
	StagingPath      string    `json:"-"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// Manager coordinates offer approval and resumable staged file transfers.
type Manager struct {
	mu         sync.Mutex
	stagingDir string
	maxBytes   int64
	transfers  map[string]*Transfer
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
		transfers:  make(map[string]*Transfer),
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
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || r == '/' || r == '\\' {
			return '_'
		}
		return r
	}, base)
}

// CreateOffer registers a new transfer in StatusOffered (explicit approval required).
func (m *Manager) CreateOffer(offer Offer) (Transfer, error) {
	if offer.SizeBytes < 0 || offer.SizeBytes > m.maxBytes {
		return Transfer{}, ErrSizeExceeded
	}
	id, err := randomTransferID()
	if err != nil {
		return Transfer{}, err
	}
	safeName := SanitizeFileName(offer.FileName)
	now := time.Now().UTC()

	tr := &Transfer{
		ID:             id,
		RoomID:         strings.TrimSpace(offer.RoomID),
		SenderPeerID:   offer.SenderPeerID,
		SenderName:     strings.TrimSpace(offer.SenderName),
		SafeFileName:   safeName,
		SizeBytes:      offer.SizeBytes,
		MIMEType:       offer.MIMEType,
		ExpectedSHA256: strings.ToLower(strings.TrimSpace(offer.ExpectedHash)),
		Status:         StatusOffered,
		StagingPath:    filepath.Join(m.stagingDir, id+"-"+safeName),
		CreatedAt:      now,
		UpdatedAt:      now,
	}

	m.mu.Lock()
	m.transfers[id] = tr
	snap := *tr
	m.mu.Unlock()
	return snap, nil
}

// Approve allows chunk I/O for a previously offered transfer.
func (m *Manager) Approve(id string) (Transfer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tr, ok := m.transfers[id]
	if !ok {
		return Transfer{}, ErrTransferNotFound
	}
	tr.Status = StatusApproved
	tr.UpdatedAt = time.Now().UTC()
	return *tr, nil
}

// Reject denies a transfer offer and removes any staged partial bytes.
func (m *Manager) Reject(id string) (Transfer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tr, ok := m.transfers[id]
	if !ok {
		return Transfer{}, ErrTransferNotFound
	}
	tr.Status = StatusRejected
	tr.UpdatedAt = time.Now().UTC()
	_ = os.Remove(tr.StagingPath)
	return *tr, nil
}

// Cancel aborts a transfer and removes any staged partial bytes.
func (m *Manager) Cancel(id string) (Transfer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tr, ok := m.transfers[id]
	if !ok {
		return Transfer{}, ErrTransferNotFound
	}
	tr.Status = StatusCancelled
	tr.UpdatedAt = time.Now().UTC()
	_ = os.Remove(tr.StagingPath)
	return *tr, nil
}

// GetTransfer returns a snapshot of a transfer by ID.
func (m *Manager) GetTransfer(id string) (Transfer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	tr, ok := m.transfers[id]
	if !ok {
		return Transfer{}, ErrTransferNotFound
	}
	return *tr, nil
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
	for _, tr := range m.transfers {
		if roomID != "" && tr.RoomID != roomID {
			continue
		}
		out = append(out, *tr)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

// WriteChunk appends data at offset for a resumable upload.
func (m *Manager) WriteChunk(id string, offset int64, data []byte) (Transfer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tr, ok := m.transfers[id]
	if !ok {
		return Transfer{}, ErrTransferNotFound
	}
	if tr.Status != StatusApproved && tr.Status != StatusInProgress {
		return Transfer{}, ErrTransferNotAllowed
	}
	if offset != tr.BytesTransferred {
		return Transfer{}, fmt.Errorf("%w: got %d, want %d", ErrOffsetMismatch, offset, tr.BytesTransferred)
	}
	if tr.BytesTransferred+int64(len(data)) > tr.SizeBytes {
		return Transfer{}, ErrSizeExceeded
	}

	f, err := os.OpenFile(tr.StagingPath, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return Transfer{}, fmt.Errorf("open staging file: %w", err)
	}
	defer func() { _ = f.Close() }()

	n, err := f.WriteAt(data, offset)
	if err != nil {
		return Transfer{}, fmt.Errorf("write chunk: %w", err)
	}

	tr.BytesTransferred += int64(n)
	tr.Status = StatusInProgress
	tr.UpdatedAt = time.Now().UTC()
	return *tr, nil
}

// ReadChunk reads up to maxLen bytes starting at offset for resumable downloads.
func (m *Manager) ReadChunk(id string, offset int64, maxLen int) ([]byte, error) {
	m.mu.Lock()
	tr, ok := m.transfers[id]
	if !ok {
		m.mu.Unlock()
		return nil, ErrTransferNotFound
	}
	path := tr.StagingPath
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

// Finalize verifies size and SHA-256 digest (if expected) and marks the transfer complete.
func (m *Manager) Finalize(id string) (Transfer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tr, ok := m.transfers[id]
	if !ok {
		return Transfer{}, ErrTransferNotFound
	}
	if tr.Status != StatusApproved && tr.Status != StatusInProgress {
		return Transfer{}, ErrTransferNotAllowed
	}
	if tr.BytesTransferred != tr.SizeBytes {
		return Transfer{}, fmt.Errorf("incomplete transfer: %d of %d bytes received", tr.BytesTransferred, tr.SizeBytes)
	}
	if tr.SizeBytes == 0 {
		// Ensure a staged empty file exists for 0-byte approved transfers.
		if f, err := os.OpenFile(tr.StagingPath, os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_ = f.Close()
		}
	}

	digest, err := ComputeFileSHA256(tr.StagingPath)
	if err != nil {
		return Transfer{}, err
	}
	tr.ComputedSHA256 = digest
	if tr.ExpectedSHA256 != "" && tr.ExpectedSHA256 != digest {
		return Transfer{}, fmt.Errorf("%w: expected %s, got %s", ErrDigestMismatch, tr.ExpectedSHA256, digest)
	}
	tr.Status = StatusCompleted
	tr.UpdatedAt = time.Now().UTC()
	return *tr, nil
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
