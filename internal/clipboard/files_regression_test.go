package clipboard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeFileURIPathWindowsDriveLetter(t *testing.T) {
	// RFC 8089 Windows drive file URI: /C:/Users/Alice/report.pdf must strip
	// the leading slash before converting slashes to backslashes.
	got := normalizeFileURIPath("/C:/Users/Alice/report.pdf", true)
	want := `C:\Users\Alice\report.pdf`
	if got != want {
		t.Fatalf("normalizeFileURIPath(windows) = %q, want %q", got, want)
	}
	if strings.HasPrefix(got, `\`) || strings.HasPrefix(got, "/") {
		t.Fatalf("windows drive URI retained leading slash: %q", got)
	}

	// Regular POSIX file URI stays absolute.
	tmp := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(tmp, []byte("hi"), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	item, err := fileReferenceItem([]string{tmp})
	if err != nil {
		t.Fatalf("fileReferenceItem: %v", err)
	}
	paths, err := DecodeFileReferences(item)
	if err != nil || len(paths) != 1 || paths[0] != tmp {
		t.Fatalf("DecodeFileReferences = (%v, %v), want [%q]", paths, err, tmp)
	}
}
