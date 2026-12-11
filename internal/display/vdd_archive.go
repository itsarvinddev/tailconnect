package display

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

// Pinned upstream signed releases. Deliberate upgrades require replacing both URL
// and SHA256 from the official release metadata, never a mutable /latest URL.
const VDDVersion = "26.12.3"
const VDDAMD64URL = "https://github.com/VirtualDrivers/Virtual-Display-Driver/releases/download/26.12.3/VirtualDisplayDriver-x64.Driver.Only.zip"
const VDDAMD64SHA256 = "9238068c6288e05445381e7bfb111d71e1a554d44f5f9293d5156d181c83c066"
const VDDARM64URL = "https://github.com/VirtualDrivers/Virtual-Display-Driver/releases/download/26.12.3/VirtualDisplayDriver-ARM64.Driver.Only.zip"
const VDDARM64SHA256 = "7cab01391c58219fd37d04d01114a1f9b55241c321b3b0b074ffbaa3868c2274"
const VDDHelperURL = "https://github.com/nefarius/nefcon/releases/download/v1.14.0/nefcon_v1.14.0.zip"
const VDDHelperSHA256 = "a15557da24a9efca203158de3b43b0eaf982db231f0194031f1ed428bc13e669"
const maxDriverArchive = 32 << 20

// validateDriverArchive rejects path traversal, reparse/symlink entries, NTFS ADS,
// aliases and expansion bombs before any artifact is passed to an elevated setup.
// The elevated installer independently hashes and validates its protected copy.
func validateDriverArchive(data []byte, want string) error {
	hash := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(hash[:]), want) {
		return errors.New("driver archive SHA256 mismatch")
	}
	z, e := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if e != nil {
		return e
	}
	if len(z.File) == 0 || len(z.File) > 128 {
		return errors.New("unexpected archive entry count")
	}
	seen := map[string]bool{}
	var total uint64
	for _, f := range z.File {
		name := strings.ReplaceAll(f.Name, `\`, "/")
		clean := path.Clean(name)
		if strings.HasPrefix(name, "/") || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(name, ":") || f.Mode().Type()&^os.ModeDir != 0 {
			return fmt.Errorf("unsafe archive path %q", name)
		}
		for _, part := range strings.Split(strings.TrimSuffix(name, "/"), "/") {
			upper := strings.ToUpper(part)
			stem := strings.SplitN(upper, ".", 2)[0]
			if strings.ContainsAny(part, `<>"|?*`) || hasASCIIControl(part) || part == "" || part == "." || part == ".." || strings.TrimRight(part, " .") != part || stem == "CON" || stem == "PRN" || stem == "AUX" || stem == "NUL" || (len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '0' && stem[3] <= '9') {
				return fmt.Errorf("unsafe Windows archive segment %q", part)
			}
		}
		key := strings.ToLower(clean)
		if seen[key] {
			return errors.New("duplicate archive path")
		}
		seen[key] = true
		total += f.UncompressedSize64
		if total > 64<<20 || f.UncompressedSize64 > 32<<20 {
			return errors.New("driver archive expansion limit exceeded")
		}
		if f.FileInfo().IsDir() {
			continue
		}
		r, e := f.Open()
		if e != nil {
			return e
		}
		n, e := io.Copy(io.Discard, io.LimitReader(r, int64(f.UncompressedSize64)+1))
		r.Close()
		if e != nil {
			return e
		}
		if n != int64(f.UncompressedSize64) {
			return errors.New("archive size mismatch")
		}
	}
	return nil
}

func hasASCIIControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 {
			return true
		}
	}
	return false
}
