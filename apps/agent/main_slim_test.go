//go:build slim_agent

package main

import (
	"reflect"
	"testing"
)

func TestSlimAgentBuildHeadlessDesktopArgs(t *testing.T) {
	// Default (no flags, no TAILASSIST_MODE) preserves standalone agent's dev-local default.
	if got := buildHeadlessDesktopArgs(nil, ""); !reflect.DeepEqual(got, []string{"--headless", "--dev-local=true"}) {
		t.Fatalf("default args = %v, want [--headless --dev-local=true]", got)
	}

	// Explicit --dev-local=false (systemd service) must not be overridden.
	in := []string{"--dev-local=false", "--addr", "127.0.0.1:7443"}
	want := []string{"--headless", "--dev-local=false", "--addr", "127.0.0.1:7443"}
	if got := buildHeadlessDesktopArgs(in, ""); !reflect.DeepEqual(got, want) {
		t.Fatalf("explicit dev-local=false args = %v, want %v", got, want)
	}

	// TAILASSIST_MODE=tailnet suppresses implicit --dev-local=true.
	if got := buildHeadlessDesktopArgs([]string{"--addr", "127.0.0.1:8443"}, "tailnet"); !reflect.DeepEqual(got, []string{"--headless", "--addr", "127.0.0.1:8443"}) {
		t.Fatalf("env TAILASSIST_MODE args = %v", got)
	}
}
