package clipboard

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	img.SetNRGBA(0, 0, color.NRGBA{R: 215, G: 25, B: 12, A: 255})
	img.SetNRGBA(1, 0, color.NRGBA{B: 200, A: 0})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestRichClipboardValidationAndMIME(t *testing.T) {
	for _, item := range []Item{{MIMEType: "text/html; charset=utf-8", Data: []byte("<b>日本語 🐈</b>")}, {MIMEType: "image/png", Data: testPNG(t)}, {MIMEType: "text/plain", Data: []byte{}}} {
		if err := ValidateItem(item); err != nil {
			t.Fatalf("valid %s: %v", item.MIMEType, err)
		}
	}
	for _, item := range []Item{{MIMEType: "text/uri-list", Data: []byte("file:///etc/passwd")}, {MIMEType: "text/html", Data: []byte{255}}, {MIMEType: "image/png", Data: []byte("not PNG")}, {MIMEType: "text/plain", Data: make([]byte, MaxPlatformBytes+1)}, {MIMEType: "text/plain", Sensitive: true}} {
		if err := ValidateItem(item); err == nil {
			t.Fatalf("accepted invalid item %s", item.MIMEType)
		}
	}
}

func TestLoopGuardDistinguishesMIMEAndPermitsFailedWriteRetry(t *testing.T) {
	g := NewLoopGuard(LoopGuardConfig{})
	plain := Item{MIMEType: "text/plain", Data: []byte("<b>hello</b>")}
	html := Item{MIMEType: "text/html", Data: plain.Data}
	if _, err := g.CheckAndRecord(plain); err != nil {
		t.Fatal(err)
	}
	if _, err := g.CheckAndRecord(html); err != nil {
		t.Fatalf("MIME change suppressed: %v", err)
	}
	if _, err := g.CheckAndRecord(html); !errors.Is(err, ErrLoopSuppressed) {
		t.Fatalf("echo not suppressed: %v", err)
	}
	g.Forget(html)
	if _, err := g.CheckAndRecord(html); err != nil {
		t.Fatalf("failed write retry suppressed: %v", err)
	}
	if _, err := g.CheckAndRecord(plain); !errors.Is(err, ErrLoopSuppressed) {
		t.Fatal("forget removed unrelated format")
	}
}

func TestCFHTMLUTF8RoundTripAndMalformedOffsets(t *testing.T) {
	fragment := []byte("<p>café, 日本語 🐈</p>\r\n")
	encoded := encodeCFHTML(fragment)
	decoded, err := decodeCFHTML(encoded)
	if err != nil || !bytes.Equal(decoded, fragment) {
		t.Fatalf("roundtrip %q: %v", decoded, err)
	}
	for _, bad := range []string{"<p>no offsets</p>", "StartFragment:-1\r\nEndFragment:10\r\n", "StartFragment:5000\r\nEndFragment:5001\r\n", "StartFragment:10\r\nEndFragment:1\r\n"} {
		if _, err := decodeCFHTML([]byte(bad)); err == nil {
			t.Fatalf("accepted malformed CF_HTML %q", bad)
		}
	}
}

func TestDIBPNGPixelRoundTripAndBounds(t *testing.T) {
	dib, err := encodeDIB(testPNG(t))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := decodeDIB(dib)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	first := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA)
	if first != (color.NRGBA{R: 215, G: 25, B: 12, A: 255}) {
		t.Fatalf("BGRA conversion changed pixel: %+v", first)
	}
	white := color.NRGBAModel.Convert(img.At(1, 0)).(color.NRGBA)
	if white != (color.NRGBA{R: 255, G: 255, B: 255, A: 255}) {
		t.Fatalf("alpha composite: %+v", white)
	}
	if _, err := decodeDIB(dib[:len(dib)-1]); err == nil {
		t.Fatal("truncated bitmap accepted")
	}
	binary.LittleEndian.PutUint32(dib[4:], 0x7fffffff)
	if _, err := decodeDIB(dib); err == nil {
		t.Fatal("huge bitmap accepted")
	}
}

func TestClipboardFilePathsAndURIEncoding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "日本語 #photo.txt")
	if err := os.WriteFile(path, []byte("verified upload"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := validateFilePaths([]string{path}); err != nil {
		t.Fatal(err)
	}
	if uris := string(fileURIs([]string{path})); !strings.Contains(uris, "%23photo.txt\r\n") || strings.Contains(uris, "日本語") {
		t.Fatalf("unescaped URI %q", uris)
	}
	for _, paths := range [][]string{nil, {"relative.txt"}, {filepath.Dir(path)}, {path + "-missing"}} {
		if err := validateFilePaths(paths); err == nil {
			t.Fatalf("invalid paths accepted: %v", paths)
		}
	}
	link := filepath.Join(filepath.Dir(path), "link")
	if err := os.Symlink(path, link); err == nil {
		if err := validateFilePaths([]string{link}); err == nil {
			t.Fatal("symbolic link accepted")
		}
	}
}

func TestFileReferenceDecodeRejectsRemoteDirectoriesSymlinksAndOversize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "copy #日本語.txt")
	if err := os.WriteFile(path, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	item, err := fileReferenceItem([]string{path})
	if err != nil {
		t.Fatal(err)
	}
	paths, err := DecodeFileReferences(item)
	if err != nil || len(paths) != 1 || paths[0] != path {
		t.Fatalf("file URL roundtrip: %v %v", paths, err)
	}
	for _, raw := range []string{"https://example.com/file", "file://server/share/private.txt", string(fileURIs([]string{filepath.Dir(path)})), "file:///tmp/x?secret=true"} {
		if _, err := DecodeFileReferences(Item{MIMEType: FileReferenceMIME, Data: []byte(raw)}); err == nil {
			t.Fatalf("unsafe file references accepted %q", raw)
		}
	}
	if _, err := DecodeFileReferences(Item{MIMEType: FileReferenceMIME, Data: item.Data, Sensitive: true}); !errors.Is(err, ErrSensitiveContent) {
		t.Fatal("concealed file list accepted")
	}
	if err := os.Truncate(path, MaxReferencedFileBytes+1); err == nil {
		if _, err := DecodeFileReferences(item); !errors.Is(err, ErrPayloadTooLarge) {
			t.Fatalf("oversized file accepted: %v", err)
		}
	}
}

func TestWindowsHDROPUnicodeRoundTripAndBounds(t *testing.T) {
	paths := []string{`C:\Users\user\café 🐈.txt`, `D:\日本語\second.txt`}
	encoded := encodeHDROP(paths)
	decoded, err := decodeHDROP(encoded)
	if err != nil || len(decoded) != 2 || decoded[0] != paths[0] || decoded[1] != paths[1] {
		t.Fatalf("HDROP roundtrip: %v %v", decoded, err)
	}
	if _, err := decodeHDROP(encoded[:len(encoded)-2]); err == nil {
		t.Fatal("unterminated HDROP accepted")
	}
	binary.LittleEndian.PutUint32(encoded, 0xffffffff)
	if _, err := decodeHDROP(encoded); err == nil {
		t.Fatal("invalid HDROP offset accepted")
	}
}
