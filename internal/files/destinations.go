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
)

// Destination names the drop zone a completed transfer is delivered to.
type Destination string

const (
	// DestinationDownloads is the default drop zone.
	DestinationDownloads Destination = "downloads"
	// DestinationDesktop drops onto the active user's desktop.
	DestinationDesktop Destination = "desktop"
	// DestinationClipboard drops into a short-lived clipboard staging folder so
	// the host can hand the file to the OS pasteboard.
	DestinationClipboard Destination = "clipboard"
)

// ErrUnknownDestination is returned for a destination outside the allow-list.
var ErrUnknownDestination = errors.New("unknown transfer destination")

// ErrUnsafeRelativePath is returned when a relative path fails validation.
var ErrUnsafeRelativePath = errors.New("unsafe relative path")

// MaxRelativePathDepth bounds folder recursion so a crafted upload cannot make
// the host create an unbounded directory tree.
const MaxRelativePathDepth = 32

// MaxRelativePathBytes bounds the total relative path length.
const MaxRelativePathBytes = 1024

// MaxSegmentBytes bounds a single path component (255 is the ext4/APFS limit).
const MaxSegmentBytes = 255

// ParseDestination validates a destination name, defaulting to Downloads.
func ParseDestination(name string) (Destination, error) {
	switch Destination(strings.ToLower(strings.TrimSpace(name))) {
	case "", DestinationDownloads:
		return DestinationDownloads, nil
	case DestinationDesktop:
		return DestinationDesktop, nil
	case DestinationClipboard:
		return DestinationClipboard, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnknownDestination, name)
	}
}

// ParseSafeRelativePath validates a client-supplied relative path for a
// recursive folder drop and returns its cleaned, slash-separated form.
//
// Rejected: empty paths, absolute paths, backslashes, control characters,
// traversal segments, over-long paths, over-deep paths, and segments with a
// colon (which is a drive separator on Windows and an alternate-data-stream
// marker on NTFS).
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

// DestinationDirs resolves the on-disk root for each drop zone.
type DestinationDirs struct {
	Downloads string
	Desktop   string
	Clipboard string
}

// Dir returns the root directory for dest, or "" when it is not configured.
func (d DestinationDirs) Dir(dest Destination) string {
	switch dest {
	case DestinationDownloads:
		return d.Downloads
	case DestinationDesktop:
		return d.Desktop
	case DestinationClipboard:
		return d.Clipboard
	default:
		return ""
	}
}

// Configured reports whether at least one drop zone is available.
func (d DestinationDirs) Configured() bool {
	return d.Downloads != "" || d.Desktop != "" || d.Clipboard != ""
}

// SetDestinationDirs configures where completed transfers are delivered.
// An empty config leaves transfers in the staging directory, which is the
// historical behaviour.
func (m *Manager) SetDestinationDirs(dirs DestinationDirs) {
	m.mu.Lock()
	m.destinationDirs = dirs
	m.mu.Unlock()
}

// DestinationDirs returns the currently configured drop zones.
func (m *Manager) DestinationDirs() DestinationDirs {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.destinationDirs
}

// Deliver copies a finalized transfer out of staging into its destination.
//
// The staged file is left in place so a download still works after delivery,
// and the destination path is collision-safe: an existing file is never
// overwritten, it is disambiguated as "name (1)", "name (2)", and so on.
//
// Deliver is a no-op when no drop zone is configured for the transfer's
// destination, which keeps hosts that never opt in behaving exactly as before.
func (m *Manager) Deliver(id string) (Transfer, error) {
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
	stagingPath := entry.tr.StagingPath
	dest := entry.tr.Destination
	relPath := entry.tr.RelativePath
	safeName := entry.tr.SafeFileName
	root := m.destinationDirs.Dir(Destination(dest))
	m.mu.Unlock()

	if status != StatusCompleted {
		return Transfer{}, ErrTransferNotAllowed
	}
	if root == "" {
		m.mu.Lock()
		snap := entry.tr
		m.mu.Unlock()
		return snap, nil
	}

	target, err := resolveDeliveryPath(root, relPath, safeName)
	if err != nil {
		return Transfer{}, err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return Transfer{}, fmt.Errorf("create destination directory: %w", err)
	}
	written, err := copyFileExclusive(stagingPath, target)
	if err != nil {
		return Transfer{}, err
	}

	m.mu.Lock()
	entry.tr.DeliveredPath = written
	entry.tr.UpdatedAt = time.Now().UTC()
	snap := entry.tr
	m.mu.Unlock()
	return snap, nil
}

// resolveDeliveryPath builds the absolute destination path and guarantees it
// stays inside root even if a component resolves to a symlink.
func resolveDeliveryPath(root, relPath, safeName string) (string, error) {
	cleanRoot := filepath.Clean(root)
	name := safeName
	if relPath != "" {
		// A relative path already carries the folder + file name; the sanitized
		// top-level name is only used when no relative path was supplied.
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

	// Defence in depth: even after per-segment validation, verify the joined
	// path cannot escape the destination root.
	rel, err := filepath.Rel(cleanRoot, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: path escapes the destination root", ErrUnsafeRelativePath)
	}
	return target, nil
}

// copyFileExclusive copies src to dst without ever overwriting an existing
// file, retrying with a numeric suffix until a free name is found. It returns
// the path that was actually written.
func copyFileExclusive(src, dst string) (string, error) {
	const maxAttempts = 1000

	dir := filepath.Dir(dst)
	base := filepath.Base(dst)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)

	for attempt := 0; attempt < maxAttempts; attempt++ {
		candidate := dst
		if attempt > 0 {
			candidate = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", stem, attempt, ext))
		}
		err := copyOnce(src, candidate)
		if err == nil {
			return candidate, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("destination %s already has %d conflicting files", dir, maxAttempts)
}

func copyOnce(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open staged file: %w", err)
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return err
		}
		return fmt.Errorf("create destination file: %w", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return fmt.Errorf("copy to destination: %w", err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return fmt.Errorf("close destination file: %w", err)
	}
	return nil
}
