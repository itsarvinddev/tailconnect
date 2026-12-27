package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestReleasePackageSet(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		linux bool
		count int
	}{{true, 10}, {false, 20}} {
		names := packageNames("v1.2.3", tc.linux)
		if len(names) != tc.count {
			t.Fatal(names)
		}
		if _, _, err := collect(dir, "v1.2.3", tc.linux); err == nil {
			t.Fatal("accepted incomplete release")
		}
		for _, name := range names {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "unrelated"), []byte("excluded"), 0600); err != nil {
			t.Fatal(err)
		}
		m, sums, err := collect(dir, "v1.2.3", tc.linux)
		if err != nil || len(m.Artifacts) != tc.count || bytes.Count(sums, []byte("\n")) != tc.count || bytes.Contains(sums, []byte("unrelated")) {
			t.Fatalf("%v %s", err, sums)
		}
		if err := verifyRelease(dir, "v1.2.3", tc.linux); err == nil {
			t.Fatal("accepted unsigned packages")
		}
	}
}
