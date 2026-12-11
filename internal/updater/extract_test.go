package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type testEntry struct {
	name, body string
	kind       byte
	size       int64
}

func testTar(t *testing.T, entries ...testEntry) []byte {
	t.Helper()
	var data bytes.Buffer
	gz := gzip.NewWriter(&data)
	archive := tar.NewWriter(gz)
	for _, entry := range entries {
		kind := entry.kind
		if kind == 0 {
			kind = tar.TypeReg
		}
		size := int64(len(entry.body))
		if entry.size != 0 {
			size = entry.size
		}
		header := &tar.Header{Name: entry.name, Mode: 0755, Typeflag: kind, Size: size}
		if kind != tar.TypeReg {
			header.Size = 0
		}
		if kind == tar.TypeSymlink || kind == tar.TypeLink {
			header.Linkname = "../outside"
		}
		if err := archive.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write([]byte(entry.body)); err != nil {
			t.Fatal(err)
		}
		if entry.size != 0 {
			return append(data.Bytes(), make([]byte, 1)...)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}
func extractTestData(t *testing.T, data []byte, name string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	source := filepath.Join(dir, "artifact")
	if err := os.WriteFile(source, data, 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	destination := filepath.Join(dir, "payload")
	return destination, extractArchive(context.Background(), file, name, destination)
}

func TestExtractArchiveRejectsTraversalLinksDuplicatesAndSpecialFiles(t *testing.T) {
	cases := []struct {
		name    string
		entries []testEntry
	}{
		{"traversal", []testEntry{{name: "../outside", body: "bad"}}},
		{"absolute", []testEntry{{name: "/outside", body: "bad"}}},
		{"windows separator", []testEntry{{name: `dir\outside`, body: "bad"}}},
		{"drive", []testEntry{{name: "C:/outside", body: "bad"}}},
		{"alternate stream", []testEntry{{name: "file:stream", body: "bad"}}},
		{"reserved", []testEntry{{name: "dir/CON.txt", body: "bad"}}},
		{"symlink", []testEntry{{name: "link", kind: tar.TypeSymlink}}},
		{"hardlink", []testEntry{{name: "link", kind: tar.TypeLink}}},
		{"fifo", []testEntry{{name: "pipe", kind: tar.TypeFifo}}},
		{"duplicate", []testEntry{{name: "app", body: "one"}, {name: "app", body: "two"}}},
		{"case collision", []testEntry{{name: "App", body: "one"}, {name: "app", body: "two"}}},
		{"unsafe trailing dot", []testEntry{{name: "file.", body: "bad"}}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if _, err := extractTestData(t, testTar(t, test.entries...), "release.tar.gz"); err == nil {
				t.Fatal("unsafe archive accepted")
			}
		})
	}
}

func TestExtractTarBoundsExpansionAndVerifiesGzipTrailer(t *testing.T) {
	var data bytes.Buffer
	gz := gzip.NewWriter(&data)
	archive := tar.NewWriter(gz)
	if err := archive.WriteHeader(&tar.Header{Name: "huge", Mode: 0600, Size: maxExpandedBytes + 1}); err != nil {
		t.Fatal(err)
	}
	if err := gz.Flush(); err != nil {
		t.Fatal(err)
	}
	if _, err := extractTestData(t, data.Bytes(), "release.tar.gz"); err == nil {
		t.Fatal("oversized entry accepted")
	}
	valid := testTar(t, testEntry{name: "./tailassist-agent", body: "executable"}, testEntry{name: "./share/", kind: tar.TypeDir})
	dir, err := extractTestData(t, valid, "release.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dir, "tailassist-agent")); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0755) {
		t.Fatalf("mode: %v %v", info, err)
	}
	corrupt := append([]byte(nil), valid...)
	corrupt[len(corrupt)-8] ^= 1
	if _, err := extractTestData(t, corrupt, "release.tar.gz"); err == nil {
		t.Fatal("corrupt gzip CRC accepted")
	}
}

func TestExtractZipCRCAndSymlinks(t *testing.T) {
	makeZip := func(mode os.FileMode) []byte {
		var data bytes.Buffer
		writer := zip.NewWriter(&data)
		header := &zip.FileHeader{Name: "tailassist-agent", Method: zip.Store}
		header.SetMode(mode)
		entry, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = entry.Write([]byte("unique-payload-bytes"))
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return data.Bytes()
	}
	valid := makeZip(0755)
	if _, err := extractTestData(t, valid, "release.zip"); err != nil {
		t.Fatal(err)
	}
	corrupt := append([]byte(nil), valid...)
	offset := bytes.Index(corrupt, []byte("unique-payload-bytes"))
	corrupt[offset] ^= 1
	if _, err := extractTestData(t, corrupt, "release.zip"); err == nil {
		t.Fatal("corrupt ZIP CRC accepted")
	}
	if _, err := extractTestData(t, makeZip(os.ModeSymlink|0755), "release.zip"); err == nil {
		t.Fatal("zip symlink accepted")
	}
}

func TestExtractArchiveHonorsCancellation(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "artifact")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	_, _ = file.Write(testTar(t, testEntry{name: "app", body: strings.Repeat("x", 1024)}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := extractArchive(ctx, file, "release.tar.gz", filepath.Join(t.TempDir(), "payload")); err == nil {
		t.Fatal("cancelled extraction succeeded")
	}
}
