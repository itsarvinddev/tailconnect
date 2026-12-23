package clipboard

import (
	"slices"
	"testing"
)

func TestWlCopyArgsForMIME(t *testing.T) {
	if args := wlCopyArgsForMIME("text/plain"); len(args) != 0 {
		t.Fatalf("plain text should omit --type, got %v", args)
	}
	if args := wlCopyArgsForMIME(""); len(args) != 0 {
		t.Fatalf("empty mime should omit --type, got %v", args)
	}
	if args := wlCopyArgsForMIME("image/png"); !slices.Equal(args, []string{"--type", "image/png"}) {
		t.Fatalf("image/png args = %v", args)
	}
}
