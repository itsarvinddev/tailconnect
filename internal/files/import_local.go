package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const localImportMaxBytes int64 = 4 * 1024 * 1024 * 1024

var ErrLocalSourceChanged = errors.New("local clipboard file changed during import")

// ImportLocalFile stages only a regular local file explicitly copied into the
// native clipboard. It publishes a completed transfer after source identity,
// size and modification time have been checked again. It never delivers the
// copied file to Downloads/Desktop or writes its local path into wire metadata.
func (m *Manager) ImportLocalFile(ctx context.Context, roomID, senderName, path string) (Transfer, error) {
	if err := ctx.Err(); err != nil {
		return Transfer{}, err
	}
	if strings.TrimSpace(roomID) == "" {
		return Transfer{}, errors.New("clipboard export requires a room")
	}
	if !filepath.IsAbs(path) || len(path) > 32768 || strings.ContainsRune(path, 0) || strings.HasPrefix(path, `\\`) || strings.HasPrefix(path, "//") {
		return Transfer{}, errors.New("clipboard source must be a local absolute path")
	}
	path = filepath.Clean(path)
	before, err := localImportSourceInfo(path)
	if err != nil {
		return Transfer{}, err
	}
	limit := min(m.maxBytes, localImportMaxBytes)
	if before.Size() < 0 || before.Size() > limit {
		return Transfer{}, ErrSizeExceeded
	}
	source, err := os.Open(path)
	if err != nil {
		return Transfer{}, fmt.Errorf("open clipboard source: %w", err)
	}
	defer source.Close()
	opened, err := source.Stat()
	if err != nil {
		return Transfer{}, err
	}
	if !sameImportSource(before, opened) {
		return Transfer{}, ErrLocalSourceChanged
	}
	id, err := randomTransferID()
	if err != nil {
		return Transfer{}, err
	}
	name := SanitizeFileName(filepath.Base(path))
	stagePath := filepath.Join(m.stagingDir, id+stageSuffix)
	m.lifecycle.RLock()
	defer m.lifecycle.RUnlock()
	m.mu.Lock()
	if err := m.admitLocked(); err != nil {
		m.mu.Unlock()
		return Transfer{}, err
	}
	if err := m.reserveLocked(before.Size()); err != nil {
		m.mu.Unlock()
		return Transfer{}, err
	}
	m.imports++
	m.mu.Unlock()
	staged, identity, err := m.createStage(stagePath)
	committed := false
	defer func() {
		if committed {
			return
		}
		if staged != nil {
			_ = staged.Close()
		}
		m.dropImport(unusedImport{path: stagePath, identity: identity, size: before.Size()})
	}()
	if err != nil {
		return Transfer{}, err
	}
	digest := sha256.New()
	buf := make([]byte, 128*1024)
	remaining := before.Size()
	for remaining > 0 {
		if err := ctx.Err(); err != nil {
			return Transfer{}, err
		}
		n, readErr := source.Read(buf[:min(int64(len(buf)), remaining)])
		if n > 0 {
			if err := ctx.Err(); err != nil {
				return Transfer{}, err
			}
			written, writeErr := staged.Write(buf[:n])
			if writeErr != nil {
				return Transfer{}, writeErr
			}
			if written != n {
				return Transfer{}, io.ErrShortWrite
			}
			_, _ = digest.Write(buf[:n])
			remaining -= int64(n)
		}
		if readErr != nil {
			return Transfer{}, ErrLocalSourceChanged
		}
		if n == 0 {
			return Transfer{}, io.ErrNoProgress
		}
	}
	var extra [1]byte
	if n, readErr := source.Read(extra[:]); n != 0 || readErr != io.EOF {
		return Transfer{}, ErrLocalSourceChanged
	}
	after, err := source.Stat()
	if err != nil {
		return Transfer{}, err
	}
	current, err := localImportSourceInfo(path)
	if err != nil || !sameImportSource(before, after) || !sameImportSource(before, current) {
		return Transfer{}, ErrLocalSourceChanged
	}
	if err := ctx.Err(); err != nil {
		return Transfer{}, err
	}
	if err := staged.Close(); err != nil {
		return Transfer{}, err
	}
	stageInfo, err := m.ownedStageInfo(stagePath, identity)
	if err != nil || stageInfo.Size() != before.Size() {
		return Transfer{}, ErrStageChanged
	}
	sha := hex.EncodeToString(digest.Sum(nil))
	mimeType := mime.TypeByExtension(filepath.Ext(name))
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	transfer := Transfer{
		ID: id, RoomID: strings.TrimSpace(roomID), SenderPeerID: "p_host", SenderName: strings.TrimSpace(senderName),
		SafeFileName: name, SizeBytes: before.Size(), MIMEType: mimeType, ExpectedSHA256: sha, ComputedSHA256: sha,
		BytesTransferred: before.Size(), Status: StatusCompleted, StagingPath: stagePath,
		ClipboardExport: true,
	}
	m.mu.Lock()
	m.imports--
	transfer = m.registerLocked(&transferEntry{tr: transfer, stageInfo: stageInfo, reserved: true})
	m.mu.Unlock()
	committed = true
	return transfer, nil
}

// SetClipboardRecipients fixes the audience of a newly imported clipboard
// transfer once. A later control grant never expands access to earlier files.
// Until this succeeds, the transfer has no remote audience.
func (m *Manager) SetClipboardRecipients(id string, recipients []string) (Transfer, error) {
	if len(recipients) == 0 || len(recipients) > 512 {
		return Transfer{}, ErrTransferNotAllowed
	}
	unique := make(map[string]bool, len(recipients))
	audience := make([]string, 0, len(recipients))
	for _, peerID := range recipients {
		if peerID == "" || len(peerID) > 256 || strings.TrimSpace(peerID) != peerID {
			return Transfer{}, ErrTransferNotAllowed
		}
		if !unique[peerID] {
			unique[peerID] = true
			audience = append(audience, peerID)
		}
	}
	slices.Sort(audience)
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.transfers[id]
	if !ok {
		return Transfer{}, ErrTransferNotFound
	}
	if !entry.tr.ClipboardExport || entry.tr.Status != StatusCompleted || len(entry.tr.ClipboardRecipients) != 0 {
		return Transfer{}, ErrTransferNotAllowed
	}
	entry.tr.ClipboardRecipients = audience
	entry.tr.UpdatedAt = time.Now().UTC()
	return cloneTransfer(entry.tr), nil
}

func sameImportSource(a, b os.FileInfo) bool {
	return a != nil && b != nil && a.Mode().IsRegular() && b.Mode().IsRegular() && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func localImportSourceInfo(path string) (os.FileInfo, error) {
	var file os.FileInfo
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("clipboard source may not contain symbolic links")
		}
		if current == path {
			if !info.Mode().IsRegular() {
				return nil, errors.New("clipboard source must be a regular file")
			}
			file = info
		} else if !info.IsDir() {
			return nil, errors.New("clipboard source parent must be a directory")
		}
		if parent := filepath.Dir(current); parent == current {
			break
		}
	}
	return file, nil
}
