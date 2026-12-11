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
	if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") || strings.ContainsAny(seg, `<>"|?*`) {
		return fmt.Errorf("%w: reserved filename characters", ErrUnsafeRelativePath)
	}
	reserved := strings.ToUpper(strings.SplitN(seg, ".", 2)[0])
	if reserved == "CON" || reserved == "PRN" || reserved == "AUX" || reserved == "NUL" ||
		len(reserved) == 4 && (strings.HasPrefix(reserved, "COM") || strings.HasPrefix(reserved, "LPT")) && reserved[3] >= '1' && reserved[3] <= '9' {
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
	if entry.tr.DeliveredPath != "" {
		snap := entry.tr
		m.mu.Unlock()
		return snap, nil
	}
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
	// Root pins every filesystem operation to the destination even when a
	// folder is replaced with a symlink concurrently with this transfer.
	if err := os.MkdirAll(root, 0o700); err != nil {
		return Transfer{}, err
	}
	sandbox, err := os.OpenRoot(root)
	if err != nil {
		return Transfer{}, err
	}
	defer sandbox.Close()
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return Transfer{}, err
	}
	if err := sandbox.MkdirAll(filepath.Dir(rel), 0o700); err != nil {
		return Transfer{}, err
	}
	writtenRel, err := copyFileInRoot(sandbox, stagingPath, rel)
	written := filepath.Join(root, writtenRel)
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
// stays lexically inside root. Deliver uses os.Root to enforce filesystem confinement.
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

func copyFileInRoot(root *os.Root, src, dst string) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	dir, base := filepath.Dir(dst), filepath.Base(dst)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for attempt := 0; attempt < 1000; attempt++ {
		candidate := dst
		if attempt > 0 {
			suffix := fmt.Sprintf(" (%d)%s", attempt, ext)
			trimmedStem := stem
			maxStemBytes := 255 - len(suffix)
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
			return "", err
		}
		_, copyErr := io.Copy(out, in)
		if copyErr == nil {
			copyErr = out.Sync()
		}
		closeErr := out.Close()
		if copyErr != nil || closeErr != nil {
			_ = root.Remove(candidate)
			return "", errors.Join(copyErr, closeErr)
		}
		return candidate, nil
	}
	return "", errors.New("too many conflicting destination files")
}
