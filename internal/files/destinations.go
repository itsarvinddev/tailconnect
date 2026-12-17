package files

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

type Destination string

const (
	DestinationDownloads Destination = "downloads"
	DestinationDesktop   Destination = "desktop"
	DestinationClipboard Destination = "clipboard"
	DestinationWindow    Destination = "window"
)

var ErrUnknownDestination = errors.New("unknown transfer destination")

var ErrUnsafeRelativePath = errors.New("unsafe relative path")

const (
	MaxRelativePathDepth         = 32
	MaxRelativePathBytes         = 1024
	MaxSegmentBytes              = 255
	maxDeliveryCollisionAttempts = 1000
)

func ParseDestination(name string) (Destination, error) {
	switch Destination(strings.ToLower(strings.TrimSpace(name))) {
	case "", DestinationDownloads:
		return DestinationDownloads, nil
	case DestinationDesktop:
		return DestinationDesktop, nil
	case DestinationClipboard:
		return DestinationClipboard, nil
	case DestinationWindow:
		return DestinationWindow, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnknownDestination, name)
	}
}

func ParseSafeRelativePath(rel string) (string, error) {
	if rel == "" {
		return "", fmt.Errorf("%w: path is empty", ErrUnsafeRelativePath)
	}
	if len(rel) > MaxRelativePathBytes {
		return "", fmt.Errorf("%w: path exceeds %d bytes", ErrUnsafeRelativePath, MaxRelativePathBytes)
	}
	if strings.ContainsRune(rel, '\\') {
		return "", fmt.Errorf("%w: backslashes are not allowed", ErrUnsafeRelativePath)
	}
	if strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") {
		return "", fmt.Errorf("%w: path must be relative without leading or trailing separators", ErrUnsafeRelativePath)
	}

	segments := strings.Split(rel, "/")
	if len(segments) > MaxRelativePathDepth {
		return "", fmt.Errorf("%w: path depth %d exceeds %d", ErrUnsafeRelativePath, len(segments), MaxRelativePathDepth)
	}
	cleaned := make([]string, 0, len(segments))
	for _, seg := range segments {
		if err := validateSegment(seg); err != nil {
			return "", err
		}
		cleaned = append(cleaned, seg)
	}
	return path.Join(cleaned...), nil
}

func validateSegment(seg string) error {
	if seg == "" || seg == "." || seg == ".." {
		return fmt.Errorf("%w: invalid path segment %q", ErrUnsafeRelativePath, seg)
	}
	if len(seg) > MaxSegmentBytes {
		return fmt.Errorf("%w: segment exceeds %d bytes", ErrUnsafeRelativePath, MaxSegmentBytes)
	}
	if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") || strings.ContainsAny(seg, `<>"|?*`) {
		return fmt.Errorf("%w: reserved filename characters", ErrUnsafeRelativePath)
	}
	if isWindowsReservedDeviceName(seg) {
		return fmt.Errorf("%w: reserved device name", ErrUnsafeRelativePath)
	}
	if strings.ContainsRune(seg, ':') {
		return fmt.Errorf("%w: colons are not allowed in path segments", ErrUnsafeRelativePath)
	}
	for _, r := range seg {
		if r < 32 || r == 127 {
			return fmt.Errorf("%w: control characters are not allowed", ErrUnsafeRelativePath)
		}
	}
	return nil
}

func isWindowsReservedDeviceName(seg string) bool {
	base := strings.ToUpper(strings.SplitN(seg, ".", 2)[0])
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	return len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9'
}

type DestinationDirs struct {
	Downloads string
	Desktop   string
	Clipboard string
	Window    string
}

func (d DestinationDirs) Dir(dest Destination) string {
	switch dest {
	case DestinationDownloads:
		return d.Downloads
	case DestinationDesktop:
		return d.Desktop
	case DestinationClipboard:
		return d.Clipboard
	case DestinationWindow:
		return d.Window
	default:
		return ""
	}
}

func (d DestinationDirs) Configured() bool {
	return d.Downloads != "" || d.Desktop != "" || d.Clipboard != ""
}

func (m *Manager) SetDestinationDirs(dirs DestinationDirs) {
	m.mu.Lock()
	m.destinationDirs = dirs
	m.mu.Unlock()
}

func (m *Manager) DestinationDirs() DestinationDirs {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.destinationDirs
}

func (m *Manager) Deliver(id string) (Transfer, error) {
	m.lifecycle.RLock()
	defer m.lifecycle.RUnlock()
	entry, err := m.lookup(id)
	if err != nil {
		return Transfer{}, err
	}
	var (
		delivered  Transfer
		deliverErr error
	)
	entry.withIO(func(_ *transferIO) {
		m.mu.RLock()
		tr := cloneTransfer(entry.tr)
		root := m.destinationDirs.Dir(Destination(tr.Destination))
		m.mu.RUnlock()
		if tr.Status != StatusCompleted {
			deliverErr = ErrTransferNotAllowed
			return
		}
		if tr.DeliveredPath != "" || root == "" {
			delivered = tr
			return
		}
		in, _, err := m.OpenStagedFile(id)
		if err != nil {
			deliverErr = err
			return
		}
		defer in.Close()

		target, err := resolveDeliveryPath(root, tr.RelativePath, tr.SafeFileName)
		if err != nil {
			deliverErr = err
			return
		}
		if err := os.MkdirAll(root, 0o700); err != nil {
			deliverErr = err
			return
		}
		sandbox, err := os.OpenRoot(root)
		if err != nil {
			deliverErr = err
			return
		}
		defer sandbox.Close()
		rel, err := filepath.Rel(root, target)
		if err != nil {
			deliverErr = err
			return
		}
		if err := sandbox.MkdirAll(filepath.Dir(rel), 0o700); err != nil {
			deliverErr = err
			return
		}
		writtenRel, identity, err := copyFileInRoot(sandbox, in.File, tr.SizeBytes, rel)
		if err != nil {
			deliverErr = err
			return
		}

		delivered, deliverErr = m.commitDelivery(entry, sandbox, writtenRel, identity)
	})
	return delivered, deliverErr
}

func (m *Manager) commitDelivery(entry *transferEntry, root *os.Root, rel string, identity os.FileInfo) (Transfer, error) {
	m.mu.Lock()
	if entry.tr.Status != StatusCompleted {
		m.mu.Unlock()
		removeDestinationCopy(root, rel, identity)
		return Transfer{}, ErrTransferNotAllowed
	}
	entry.tr.DeliveredPath = filepath.Join(root.Name(), rel)
	entry.tr.UpdatedAt = time.Now().UTC()
	snap := cloneTransfer(entry.tr)
	m.mu.Unlock()
	return snap, nil
}

func resolveDeliveryPath(root, relPath, safeName string) (string, error) {
	cleanRoot := filepath.Clean(root)
	name := safeName
	if relPath != "" {
		name = filepath.Base(filepath.FromSlash(relPath))
		if name == "." || name == ".." || name == string(filepath.Separator) {
			return "", fmt.Errorf("%w: invalid relative path", ErrUnsafeRelativePath)
		}
	}

	var target string
	if relPath != "" {
		target = filepath.Join(cleanRoot, filepath.FromSlash(relPath))
	} else {
		target = filepath.Join(cleanRoot, name)
	}

	rel, err := filepath.Rel(cleanRoot, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: path escapes the destination root", ErrUnsafeRelativePath)
	}
	return target, nil
}

func copyFileInRoot(root *os.Root, in *os.File, size int64, dst string) (string, os.FileInfo, error) {
	dir, base := filepath.Dir(dst), filepath.Base(dst)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for attempt := 0; attempt < maxDeliveryCollisionAttempts; attempt++ {
		candidate := dst
		if attempt > 0 {
			suffix := fmt.Sprintf(" (%d)%s", attempt, ext)
			trimmedStem := stem
			maxStemBytes := MaxSegmentBytes - len(suffix)
			if maxStemBytes < 1 {
				maxStemBytes = 1
			}
			for len(trimmedStem) > maxStemBytes {
				_, size := utf8.DecodeLastRuneInString(trimmedStem)
				trimmedStem = trimmedStem[:len(trimmedStem)-size]
			}
			candidate = filepath.Join(dir, trimmedStem+suffix)
		}
		out, err := root.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		identity, copyErr := out.Stat()
		if copyErr == nil {
			_, copyErr = io.CopyN(out, in, size)
		}
		if copyErr == nil {
			copyErr = out.Sync()
		}
		closeErr := out.Close()
		if copyErr != nil || closeErr != nil {
			removeDestinationCopy(root, candidate, identity)
			return "", nil, errors.Join(copyErr, closeErr)
		}
		return candidate, identity, nil
	}
	return "", nil, errors.New("too many conflicting destination files")
}

func removeDestinationCopy(root *os.Root, rel string, identity os.FileInfo) {
	if info, err := root.Lstat(rel); err == nil && identity != nil && os.SameFile(identity, info) {
		_ = root.Remove(rel)
	}
}
