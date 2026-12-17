package updater

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	maxExpandedBytes    int64 = 2 << 30
	maxArchiveFiles           = 20000
	maxGzipTrailerBytes int64 = 1 << 20
	maxArchivePathBytes       = 4096
)

func extractArchive(ctx context.Context, source *os.File, name, destination string) error {
	if err := os.Mkdir(destination, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(destination)
	if err != nil {
		return err
	}
	defer root.Close()
	seen := make(map[string]bool)
	var expanded int64
	count := 0
	write := func(name string, size int64, mode os.FileMode, reader io.Reader, directory bool) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		name = strings.TrimSuffix(name, "/")
		for strings.HasPrefix(name, "./") {
			name = strings.TrimPrefix(name, "./")
		}
		if name == "." && directory {
			return nil
		}
		if err := safeArchiveName(name); err != nil {
			return err
		}
		key := strings.ToLower(name)
		if seen[key] {
			return fmt.Errorf("duplicate archive path %q", name)
		}
		seen[key] = true
		count++
		if count > maxArchiveFiles || size < 0 || size > maxExpandedBytes-expanded {
			return errors.New("update archive expansion limit exceeded")
		}
		if mode&os.ModeType != 0 && !directory {
			return fmt.Errorf("archive links and special files are prohibited: %q", name)
		}
		if directory {
			return root.MkdirAll(filepath.FromSlash(name), 0755)
		}
		if err := root.MkdirAll(filepath.FromSlash(path.Dir(name)), 0755); err != nil {
			return err
		}
		file, err := root.OpenFile(filepath.FromSlash(name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		copied, copyErr := io.Copy(file, io.LimitReader(&contextReader{ctx: ctx, reader: reader}, size+1))
		if copyErr == nil && copied != size {
			copyErr = errors.New("update archive entry size mismatch")
		}
		if copyErr == nil {
			copyErr = file.Chmod(0644 | (mode.Perm() & 0111))
		}
		if copyErr == nil {
			copyErr = file.Sync()
		}
		closeErr := file.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		expanded += copied
		return nil
	}
	if _, err := source.Seek(0, io.SeekStart); err != nil {
		return err
	}
	switch {
	case strings.HasSuffix(name, ".zip"):
		info, err := source.Stat()
		if err != nil {
			return err
		}
		archive, err := zip.NewReader(source, info.Size())
		if err != nil {
			return err
		}
		for _, entry := range archive.File {
			if entry.UncompressedSize64 > uint64(maxExpandedBytes) {
				return errors.New("update zip entry exceeds expansion limit")
			}
			if entry.Mode()&os.ModeSymlink != 0 {
				return errors.New("update zip contains a symbolic link")
			}
			reader, err := entry.Open()
			if err != nil {
				return err
			}
			err = write(entry.Name, int64(entry.UncompressedSize64), entry.Mode(), reader, entry.FileInfo().IsDir())
			closeErr := reader.Close()
			if err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
		}
	case strings.HasSuffix(name, ".tar.gz"):
		gzipReader, err := gzip.NewReader(source)
		if err != nil {
			return err
		}
		defer gzipReader.Close()
		gzipReader.Multistream(false)
		archive := tar.NewReader(gzipReader)
		for {
			entry, err := archive.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			if entry.Typeflag != tar.TypeReg && entry.Typeflag != tar.TypeDir {
				return fmt.Errorf("update tar contains a link or special file %q", entry.Name)
			}
			if err := write(entry.Name, entry.Size, os.FileMode(entry.Mode), archive, entry.Typeflag == tar.TypeDir); err != nil {
				return err
			}
		}
		// Go archive/tar.Reader stops at the zero-block marker before the gzip stream ends, so drain gzipReader to verify its CRC32 and length trailer.
		tail, err := io.Copy(io.Discard, io.LimitReader(gzipReader, maxGzipTrailerBytes+1))
		if err != nil {
			return err
		}
		if tail > maxGzipTrailerBytes {
			return errors.New("excessive trailing archive data")
		}
	default:
		return errors.New("update requires a portable tar.gz or zip archive")
	}
	return nil
}

func safeArchiveName(name string) error {
	if name == "" || len(name) > maxArchivePathBytes || strings.ContainsAny(name, "\\:\x00") || strings.HasPrefix(name, "/") || path.Clean(name) != name {
		return fmt.Errorf("unsafe update archive path %q", name)
	}
	for _, component := range strings.Split(name, "/") {
		if component == ".." || component == "." || strings.TrimRight(component, " .") != component {
			return fmt.Errorf("unsafe update archive path %q", name)
		}
		if isWindowsReservedName(component) {
			return fmt.Errorf("reserved update archive path %q", name)
		}
	}
	return nil
}

func isWindowsReservedName(component string) bool {
	base := strings.ToUpper(strings.SplitN(component, ".", 2)[0])
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	return len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9'
}
