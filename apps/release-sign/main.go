// Command release-sign finalizes reviewed TailConnect packages on the signing
// machine. GnuPG owns the private key. Verification uses the updater's pin.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/releasesign"
	"github.com/itsarvinddev/tailconnect/internal/updater"
)

const (
	checksums = "SHA256SUMS.txt"
	manifest  = "update-manifest.json"
	keyName   = "tailconnect-release.asc"
)

func main() {
	dir := flag.String("dir", "", "directory containing the final reviewed builds")
	version := flag.String("version", "", "version, with the exact v prefix used in filenames")
	linux := flag.Bool("linux-only", false, "process just the four Linux artifacts")
	native := flag.Bool("native-verified", false, "confirm that Windows and macOS signing and notarization were independently verified")
	unsignedNative := flag.Bool("unsigned-native", false, "sign a preview whose Windows and macOS packages lack Authenticode and Developer ID; only the OpenPGP manifest authenticates them")
	verify := flag.Bool("verify", false, "verify existing signatures and every package without invoking GnuPG")
	stdin := flag.Bool("passphrase-stdin", false, "read the signing passphrase from a password manager pipe")
	flag.Parse()
	if *dir == "" || flag.NArg() != 0 || !regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(-[a-zA-Z0-9.-]+)?$`).MatchString(*version) {
		flag.Usage()
		os.Exit(2)
	}
	if *native && *unsignedNative {
		fail(fmt.Errorf("-native-verified and -unsigned-native contradict each other"))
	}
	if !*linux && !*verify && !*native && !*unsignedNative {
		fail(fmt.Errorf("verify Authenticode and Apple notarization before using -native-verified, use -unsigned-native for a preview without them, or use -linux-only"))
	}
	if *verify && *stdin {
		fail(fmt.Errorf("verification never needs a passphrase"))
	}
	if !*verify {
		fail(sign(*dir, *version, *linux, *stdin))
	}
	fail(verifyRelease(*dir, *version, *linux))
	fmt.Println("Verified all packages, checksums and update manifest for", *version)
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "release-sign:", err)
		os.Exit(1)
	}
}

func packageNames(version string, linuxOnly bool) []string {
	prefix := "tailconnect_" + version + "_"
	var names []string
	for _, arch := range []string{"amd64", "arm64"} {
		names = append(names, prefix+"linux_"+arch+".deb", prefix+"linux_"+arch+".tar.gz")
		if !linuxOnly {
			names = append(names, prefix+"windows_"+arch+".zip", prefix+"windows_"+arch+"-setup.exe")
		}
	}
	if !linuxOnly {
		names = append(names, prefix+"darwin_universal.app.tar.gz", prefix+"darwin_universal.dmg")
	}
	sort.Strings(names)
	return names
}

func regular(path string, maxBytes int64) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > maxBytes {
		return fmt.Errorf("expected a nonempty regular file within the size limit: %s", path)
	}
	return nil
}

func collect(dir, version string, linuxOnly bool) (updater.Manifest, []byte, error) {
	m := updater.Manifest{SchemaVersion: 1, Version: version, Artifacts: make(map[string]updater.ArtifactInfo)}
	var sums bytes.Buffer
	for _, name := range packageNames(version, linuxOnly) {
		path := filepath.Join(dir, name)
		if err := regular(path, 512<<20); err != nil {
			return m, nil, err
		}
		f, err := os.Open(path)
		if err != nil {
			return m, nil, err
		}
		hash := sha256.New()
		_, err = io.Copy(hash, f)
		_ = f.Close()
		if err != nil {
			return m, nil, err
		}
		digest := fmt.Sprintf("%x", hash.Sum(nil))
		m.Artifacts[name] = updater.ArtifactInfo{SHA256: digest}
		fmt.Fprintf(&sums, "%s  %s\n", digest, name)
	}
	return m, sums.Bytes(), nil
}

func sign(dir, version string, linuxOnly, fromPipe bool) error {
	m, sums, err := collect(dir, version, linuxOnly)
	if err != nil {
		return err
	}
	m.PublishedAt = time.Now().UTC().Format(time.RFC3339)
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if _, err := updater.ParseManifest(data); err != nil {
		return err
	}
	for _, name := range []string{manifest + ".asc", checksums + ".asc", keyName} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			return fmt.Errorf("refusing to replace an existing release file %s, verify it or use a fresh directory", name)
		}
	}
	args := []string{"--no-options", "--armor", "--detach-sign", "--local-user", releasesign.Fingerprint, "--output", "-"}
	var pass []byte
	if fromPipe {
		pass, err = io.ReadAll(io.LimitReader(os.Stdin, 4097))
		if err != nil || len(pass) > 4096 || len(bytes.TrimSpace(pass)) == 0 {
			return fmt.Errorf("expected one passphrase on stdin")
		}
		defer clear(pass)
		args = append(args, "--batch", "--no-tty", "--pinentry-mode", "loopback", "--passphrase-fd", "0")
	}
	stage, err := os.MkdirTemp(dir, ".metadata-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	for _, file := range []struct {
		name string
		body []byte
	}{{checksums, sums}, {manifest, data}} {
		path := filepath.Join(stage, file.name)
		if err := os.WriteFile(path, file.body, 0644); err != nil {
			return err
		}
		cmd := exec.Command("gpg", append(args, path)...)
		cmd.Stderr = os.Stderr
		if fromPipe {
			cmd.Stdin = bytes.NewReader(pass)
		}
		sig, err := cmd.Output()
		if err != nil {
			return fmt.Errorf("GnuPG signing failed for %s: %w", file.name, err)
		}
		if err := releasesign.Verify(releasesign.PublicKey, file.body, sig); err != nil {
			return err
		}
		if err := os.WriteFile(path+".asc", sig, 0644); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(stage, keyName), []byte(releasesign.PublicKey), 0644); err != nil {
		return err
	}
	if err := verifyFiles(dir, stage, version, linuxOnly); err != nil {
		return err
	}
	for _, name := range []string{keyName, checksums, checksums + ".asc", manifest + ".asc", manifest} {
		if err := os.Rename(filepath.Join(stage, name), filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

func verifyRelease(dir, version string, linuxOnly bool) error {
	return verifyFiles(dir, dir, version, linuxOnly)
}

func verifyFiles(dir, metadata, version string, linuxOnly bool) error {
	read := func(name string, limit int64) ([]byte, error) {
		path := filepath.Join(metadata, name)
		if err := regular(path, limit); err != nil {
			return nil, err
		}
		return os.ReadFile(path)
	}
	publicKey, err := read(keyName, 16<<10)
	if err != nil || string(publicKey) != releasesign.PublicKey {
		return fmt.Errorf("missing or unexpected release key")
	}
	signed := func(name string) ([]byte, error) {
		body, err := read(name, 256<<10)
		if err != nil {
			return nil, err
		}
		sig, err := read(name+".asc", 16<<10)
		if err != nil {
			return nil, err
		}
		return body, releasesign.Verify(releasesign.PublicKey, body, sig)
	}
	data, err := signed(manifest)
	if err != nil {
		return err
	}
	m, err := updater.ParseManifest(data)
	if err != nil {
		return err
	}
	sums, err := signed(checksums)
	if err != nil {
		return err
	}
	want, hashes, err := collect(dir, version, linuxOnly)
	if err != nil {
		return err
	}
	if m.Version != version || len(m.Artifacts) != len(want.Artifacts) || !bytes.Equal(hashes, sums) {
		return fmt.Errorf("version, package set or SHA-256 checksum mismatch")
	}
	for name, v := range want.Artifacts {
		if !strings.EqualFold(m.Artifacts[name].SHA256, v.SHA256) {
			return fmt.Errorf("manifest digest mismatch for %s", name)
		}
	}
	return nil
}
