package commentlint

import (
	"strings"
	"testing"
)

func TestCheckGoAllowedComments(t *testing.T) {
	src := `//go:build linux

// SPDX-License-Identifier: GPL-3.0-only
package sample

/*
#cgo LDFLAGS: -framework CoreGraphics
#include <CoreGraphics/CoreGraphics.h>
*/
import "C"

//go:noinline
// Linux evdev drops duplicate value=1 events for an already-held key,
// so repeated presses must emit a synthetic release first.
func pressKey() {
	url := "https://example.com // not a comment"
	_ = url
}
`
	vs, err := CheckBytes("sample.go", []byte(src))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(vs) != 0 {
		t.Fatalf("expected 0 violations, got %d: %v", len(vs), vs)
	}
}

func TestCheckGoDisallowedComments(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "package doc comment even mentioning external term",
			src:  "// Package netwrap wraps Linux sockets for testing.\npackage netwrap\n",
		},
		{
			name: "function doc comment restating symbol name",
			src:  "package p\n// DialLinux opens a Linux socket connection.\nfunc DialLinux() {}\n",
		},
		{
			name: "type doc comment restating symbol name",
			src:  "package p\n// Socket wraps a Linux file descriptor.\ntype Socket struct{}\n",
		},
		{
			name: "trailing inline comment",
			src:  "package p\nfunc f() { x := 1 // Linux default timeout value\n _ = x }\n",
		},
		{
			name: "synthetic external prefix",
			src:  "package p\n// External (Linux): evdev drops duplicate key press events.\nfunc a() {}\n",
		},
		{
			name: "internal lock rule",
			src:  "package p\n// Caller must hold mu before calling Linux ioctl.\nfunc locked() {}\n",
		},
		{
			name: "keep in sync rule",
			src:  "package p\n// Keep in sync with the Chromium protocol definition.\nfunc sync() {}\n",
		},
		{
			name: "banner divider",
			src:  "package p\n// ------ Linux Helpers ------\nfunc a() {}\n",
		},
		{
			name: "numbered step",
			src:  "package p\n// 1. Open the Linux uinput device.\nfunc a() {}\n",
		},
		{
			name: "todo comment",
			src:  "package p\n// TODO: remove after Linux 6.12 fixes this\nfunc a() {}\n",
		},
		{
			name: "workaround comment",
			src:  "package p\n// Workaround for Linux pipe behavior.\nfunc a() {}\n",
		},
		{
			name: "commented out code",
			src:  "package p\n// if err != nil { return err }\nfunc a() {}\n",
		},
		{
			name: "exceeds max lines",
			src:  "package p\n// Linux line one explaining a constraint.\n// Line two continues.\n// Line three continues.\n// Line four is too long.\nfunc a() {}\n",
		},
		{
			name: "short label comment",
			src:  "package p\n// Linux quirk\nfunc a() {}\n",
		},
		{
			name: "useless narration without external authority",
			src:  "package p\n// Reset the retry counter before starting.\nfunc a() {}\n",
		},
		{
			name: "smuggled comment under directive",
			src:  "//go:build linux\n// Build only on this target\npackage p\n",
		},
		{
			name: "jsdoc block",
			src:  "package p\n/** Linux evdev drops duplicate key events. */\nfunc a() {}\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vs, err := CheckBytes("bad.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(vs) != 1 {
				t.Fatalf("expected 1 violation, got %d: %v", len(vs), vs)
			}
		})
	}
}

func TestCheckCLikeAndScripts(t *testing.T) {
	cSrc := `// Mesa radeonsi CBR pads static frames with filler NAL units up to the full bitrate.
const char *url = "https://example.com // literal";
/* NOLINTNEXTLINE */
int x = 1;
`
	if vs, err := CheckBytes("helper.c", []byte(cSrc)); err != nil || len(vs) != 0 {
		t.Fatalf("C allowed failed: err=%v vs=%v", err, vs)
	}
	if vs, err := CheckBytes("helper.c", []byte("// helper function\nint x = 1;\n")); err != nil || len(vs) != 1 {
		t.Fatalf("C disallowed failed: err=%v vs=%v", err, vs)
	}
	if vs, err := CheckBytes("helper.c", []byte("int x = 1; // Mesa default value here\n")); err != nil || len(vs) != 1 {
		t.Fatalf("C trailing disallowed failed: err=%v vs=%v", err, vs)
	}

	shSrc := `#!/usr/bin/env bash
# shellcheck disable=SC2034
# macOS codesign requires a stable certificate to preserve TCC grants across rebuilds.
count=${#arr[@]}
echo "http://example.com # literal"
cat <<'EOF'
# inside heredoc is not a shell comment
EOF
`
	if vs, err := CheckBytes("run.sh", []byte(shSrc)); err != nil || len(vs) != 0 {
		t.Fatalf("Shell allowed failed: err=%v vs=%v", err, vs)
	}
	if vs, err := CheckBytes("run.sh", []byte("#!/usr/bin/env bash\n# Build the project\necho hi\n")); err != nil || len(vs) != 1 {
		t.Fatalf("Shell disallowed failed: err=%v vs=%v", err, vs)
	}

	psSrc := `#Requires -Version 5.1
# Windows PowerShell Set-StrictMode rejects unset automatic variables.
$s = "not # a comment"
`
	if vs, err := CheckBytes("install.ps1", []byte(psSrc)); err != nil || len(vs) != 0 {
		t.Fatalf("PowerShell allowed failed: err=%v vs=%v", err, vs)
	}
	if vs, err := CheckBytes("install.ps1", []byte("<# helper docs #>\nWrite-Host 'ok'\n")); err != nil || len(vs) != 1 {
		t.Fatalf("PowerShell disallowed failed: err=%v vs=%v", err, vs)
	}

	sqlSrc := `-- SQLite requires explicit integer primary keys for rowid aliasing.
CREATE TABLE t (id INTEGER PRIMARY KEY);
`
	if vs, err := CheckBytes("schema.sql", []byte(sqlSrc)); err != nil || len(vs) != 0 {
		t.Fatalf("SQL allowed failed: err=%v vs=%v", err, vs)
	}
	if vs, err := CheckBytes("schema.sql", []byte("-- schema table\nCREATE TABLE t (id INT);\n")); err != nil || len(vs) != 1 {
		t.Fatalf("SQL disallowed failed: err=%v vs=%v", err, vs)
	}

	nsiSrc := `; GPL-3.0-only
!define URL "https://example.com ; literal"
`
	if vs, err := CheckBytes("installer.nsi", []byte(nsiSrc)); err != nil || len(vs) != 0 {
		t.Fatalf("NSI allowed failed: err=%v vs=%v", err, vs)
	}
	if vs, err := CheckBytes("installer.nsi", []byte("; Section 1\nSection\nSectionEnd\n")); err != nil || len(vs) != 1 {
		t.Fatalf("NSI disallowed failed: err=%v vs=%v", err, vs)
	}

	pySrc := `#!/usr/bin/env python3
# macOS launchd agents inherit a minimal PATH without Homebrew.
s = """# not a comment"""
x = 1 # type: ignore
`
	if vs, err := CheckBytes("test.py", []byte(pySrc)); err != nil || len(vs) != 0 {
		t.Fatalf("Python allowed failed: err=%v vs=%v", err, vs)
	}
	if vs, err := CheckBytes("test.py", []byte("# helper\nx = 1\n")); err != nil || len(vs) != 1 {
		t.Fatalf("Python disallowed failed: err=%v vs=%v", err, vs)
	}

	if vs, _ := CheckBytes("bad.go", []byte("package p\n// Increment counter before retry.\n")); len(vs) != 1 || !strings.Contains(vs[0].Reason, "external") {
		t.Fatalf("expected actionable error message, got %v", vs)
	}
}
