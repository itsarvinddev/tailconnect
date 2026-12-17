package display

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"testing"
)

func archiveForTest(t *testing.T, name string) ([]byte, string) {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, e := z.Create(name)
	if e != nil {
		t.Fatal(e)
	}
	w.Write([]byte("driver"))
	z.Close()
	data := b.Bytes()
	return data, fmt.Sprintf("%x", sha256.Sum256(data))
}
func TestDriverArchiveConfinement(t *testing.T) {
	for _, name := range []string{"../escape", "/absolute", "C:/driver.dll", "safe/../../escape", `safe\..\escape`, "driver.dll:payload", "NUL.dll", "driver. ", "safe/CON/file", "bad\x01name.inf", "bad\nname.inf", "bad\x1fname.inf", "bad\x00name.inf"} {
		b, h := archiveForTest(t, name)
		if validateDriverArchive(b, h) == nil {
			t.Fatalf("accepted %q", name)
		}
	}
	b, h := archiveForTest(t, "MttVDD.inf")
	if e := validateDriverArchive(b, h); e != nil {
		t.Fatal(e)
	}
	if validateDriverArchive(b, "00") == nil {
		t.Fatal("accepted tampered hash")
	}
}
func TestPinnedDriverMetadata(t *testing.T) {
	for _, h := range []string{VDDAMD64SHA256, VDDARM64SHA256, VDDHelperSHA256} {
		if len(h) != 64 {
			t.Fatal("invalid pin")
		}
	}
	for _, u := range []string{VDDAMD64URL, VDDARM64URL, VDDHelperURL} {
		if !strings.HasPrefix(u, "https://github.com/") || strings.Contains(strings.ToLower(u), "/latest") {
			t.Fatalf("unpinned driver URL: %s", u)
		}
	}
}

func TestDriverArchiveRejectsSymlinkAndCaseAlias(t *testing.T) {
	for _, symlink := range []bool{true, false} {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		if symlink {
			h := &zip.FileHeader{Name: "driver-link"}
			h.SetMode(os.ModeSymlink | 0777)
			w, e := z.CreateHeader(h)
			if e != nil {
				t.Fatal(e)
			}
			w.Write([]byte("../escape"))
		} else {
			z.Create("MttVDD.inf")
			z.Create("mttvdd.INF")
		}
		z.Close()
		sum := fmt.Sprintf("%x", sha256.Sum256(b.Bytes()))
		if validateDriverArchive(b.Bytes(), sum) == nil {
			t.Fatal("accepted symlink/case alias")
		}
	}
}
func TestPackagedDriverPinsMatch(t *testing.T) {
	script, e := os.ReadFile("../../apps/desktop/build/windows/Install-VirtualDisplay.ps1")
	if e != nil {
		t.Fatal(e)
	}
	for _, pin := range []string{VDDAMD64SHA256, VDDARM64SHA256, VDDHelperSHA256} {
		if !bytes.Contains(script, []byte(pin)) {
			t.Fatalf("elevated installer missing pinned digest %s", pin)
		}
	}
}
