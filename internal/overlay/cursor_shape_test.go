package overlay

import "testing"

func TestWindowsCursorShape(t *testing.T) {
	std := map[uintptr]string{
		0x10003: "default",
		0x10005: "text",
		0x10011: "pointer",
		0x10013: "ew-resize",
		0x10019: "progress",
	}
	cases := []struct {
		name   string
		flags  uint32
		handle uintptr
		want   string
	}{
		{"arrow", winCursorShowing, 0x10003, "default"},
		{"ibeam", winCursorShowing, 0x10005, "text"},
		{"hand", winCursorShowing, 0x10011, "pointer"},
		{"resize", winCursorShowing, 0x10013, "ew-resize"},
		{"app starting", winCursorShowing, 0x10019, "progress"},
		{"custom application cursor", winCursorShowing, 0x2a0b31, "default"},
		{"hidden", 0, 0x10005, "default"},
		{"suppressed touch cursor", 0x2, 0x10005, "default"},
		{"no cursor", winCursorShowing, 0, "default"},
	}
	for _, tc := range cases {
		if got := windowsCursorShape(std, tc.flags, tc.handle); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := windowsCursorShape(nil, winCursorShowing, 0x10005); got != "default" {
		t.Errorf("nil table: got %q", got)
	}
}
