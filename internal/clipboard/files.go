package clipboard

import (
	"context"
	"encoding/binary"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

// FileReferenceMIME is a local watcher marker, never a supported remote
// clipboard MIME. Files leave a host only through approved file transfers.
const FileReferenceMIME = "text/uri-list"
const MaxReferencedFileBytes int64 = 4 * 1024 * 1024 * 1024

// ClipboardFileReader reads only file references explicitly present in the OS
// clipboard. It never enumerates directories or opens referenced contents.
type ClipboardFileReader interface {
	ReadFiles(ctx context.Context) ([]string, error)
}

// FileSyncer is an optional native file-reference clipboard bridge. Callers
// pass only completed, verified transfer destinations, never temporary files.
type FileSyncer interface {
	WriteFiles(ctx context.Context, paths []string) error
}

func validateFilePaths(paths []string) error {
	if len(paths) == 0 || len(paths) > 512 {
		return errors.New("clipboard requires between 1 and 512 files")
	}
	var total int64
	for _, path := range paths {
		if !filepath.IsAbs(path) || len(path) > 32768 || strings.ContainsRune(path, 0) {
			return errors.New("clipboard file path must be absolute")
		}
		if strings.HasPrefix(path, `\\`) || strings.HasPrefix(path, "//") {
			return errors.New("network clipboard file references are not supported")
		}
		st, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return errors.New("clipboard file must be a regular file")
		}
		if st.Size() > MaxReferencedFileBytes-total {
			return ErrPayloadTooLarge
		}
		total += st.Size()
	}
	return nil
}

func fileURIs(paths []string) []byte {
	var out strings.Builder
	for _, path := range paths {
		uriPath := filepath.ToSlash(path)
		if filepath.VolumeName(path) != "" && !strings.HasPrefix(uriPath, "/") {
			uriPath = "/" + uriPath
		}
		u := url.URL{Scheme: "file", Path: uriPath}
		out.WriteString(u.String())
		out.WriteString("\r\n")
	}
	return []byte(out.String())
}

func fileReferenceItem(paths []string) (Item, error) {
	if err := validateFilePaths(paths); err != nil {
		return Item{}, err
	}
	return Item{MIMEType: FileReferenceMIME, Data: fileURIs(paths)}, nil
}

// DecodeFileReferences validates a local-only watcher item. It is deliberately
// not used for remote clipboard messages, which reject text/uri-list.
func DecodeFileReferences(item Item) ([]string, error) {
	if item.Sensitive {
		return nil, ErrSensitiveContent
	}
	if item.MIMEType != FileReferenceMIME {
		return nil, ErrUnsupportedMIME
	}
	if len(item.Data) > MaxPlatformBytes {
		return nil, ErrPayloadTooLarge
	}
	var paths []string
	for _, line := range strings.Split(strings.ReplaceAll(string(item.Data), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		u, err := url.Parse(line)
		if err != nil || u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			return nil, errors.New("only local clipboard file URLs are supported")
		}
		path := normalizeFileURIPath(u.Path, filepath.Separator == '\\')
		paths = append(paths, path)
		if len(paths) > 512 {
			return nil, ErrPayloadTooLarge
		}
	}
	if err := validateFilePaths(paths); err != nil {
		return nil, err
	}
	return paths, nil
}

func normalizeFileURIPath(rawPath string, windowsStyle bool) string {
	if windowsStyle && len(rawPath) > 3 && rawPath[0] == '/' && rawPath[2] == ':' {
		rawPath = rawPath[1:]
	}
	if windowsStyle {
		return strings.ReplaceAll(rawPath, "/", `\`)
	}
	return filepath.FromSlash(rawPath)
}

func nativeFileReferenceItem(data []byte, mime string) (Item, error) {
	if mime == "x-special/gnome-copied-files" {
		_, rest, ok := strings.Cut(string(data), "\n")
		if !ok {
			return Item{}, errors.New("invalid GNOME clipboard file list")
		}
		data = []byte(rest)
	}
	item := Item{MIMEType: FileReferenceMIME, Data: data}
	paths, err := DecodeFileReferences(item)
	if err != nil {
		return Item{}, err
	}
	return fileReferenceItem(paths)
}

func fileMIME(types string) (string, bool) {
	for _, preferred := range []string{"text/uri-list", "x-special/gnome-copied-files"} {
		for _, offered := range strings.Fields(types) {
			if offered == preferred {
				return offered, true
			}
		}
	}
	return "", false
}

func encodeHDROP(paths []string) []byte {
	data := make([]byte, 20)
	binary.LittleEndian.PutUint32(data, 20)
	binary.LittleEndian.PutUint32(data[16:], 1)
	for _, path := range paths {
		for _, unit := range append(utf16.Encode([]rune(path)), 0) {
			data = append(data, byte(unit), byte(unit>>8))
		}
	}
	return append(data, 0, 0)
}

func decodeHDROP(data []byte) ([]string, error) {
	if len(data) < 22 {
		return nil, errors.New("truncated Windows clipboard file list")
	}
	offset := uint32LE(data, 0)
	if offset < 20 || uint64(offset) > uint64(len(data)-2) || uint32LE(data, 16) == 0 {
		return nil, errors.New("unsupported Windows clipboard file list")
	}
	data = data[offset:]
	var paths []string
	var units []uint16
	for i := 0; i+1 < len(data); i += 2 {
		v := binary.LittleEndian.Uint16(data[i : i+2])
		if v != 0 {
			units = append(units, v)
			if len(units) > 32768 {
				return nil, ErrPayloadTooLarge
			}
			continue
		}
		if len(units) == 0 {
			return paths, nil
		}
		paths = append(paths, string(utf16.Decode(units)))
		units = nil
		if len(paths) > 512 {
			return nil, ErrPayloadTooLarge
		}
	}
	return nil, errors.New("unterminated Windows clipboard file list")
}
