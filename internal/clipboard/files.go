package clipboard

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// FileSyncer is an optional native file-reference clipboard bridge. Callers
// pass only completed, verified transfer destinations, never temporary files.
type FileSyncer interface {
	WriteFiles(ctx context.Context, paths []string) error
}

func validateFilePaths(paths []string) error {
	if len(paths) == 0 || len(paths) > 512 {
		return errors.New("clipboard requires between 1 and 512 files")
	}
	for _, path := range paths {
		if !filepath.IsAbs(path) || len(path) > 32768 || strings.ContainsRune(path, 0) {
			return errors.New("clipboard file path must be absolute")
		}
		st, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return errors.New("clipboard file must be a regular file")
		}
	}
	return nil
}

func fileURIs(paths []string) []byte {
	var out strings.Builder
	for _, path := range paths {
		u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
		out.WriteString(u.String())
		out.WriteString("\r\n")
	}
	return []byte(out.String())
}
