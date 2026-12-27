package main

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "tailconnect-desktop-test")
	if err != nil {
		panic(err)
	}
	// Resolving the Chromium app window command creates its browser profile directory, which must not land in the real home.
	if err := os.Setenv("TAILCONNECT_DATA_DIR", dir); err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
