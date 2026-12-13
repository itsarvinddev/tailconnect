package overlay

// winCursorShowing mirrors the Win32 CURSOR_SHOWING flag of CURSORINFO.
const winCursorShowing = 0x00000001

// windowsCursorShape maps a GetCursorInfo result to a cursor shape name by
// comparing the handle with the shared system cursors in std (handle -> name).
// Hidden, missing or unknown cursors report "default".
func windowsCursorShape(std map[uintptr]string, flags uint32, cursor uintptr) string {
	if flags&winCursorShowing == 0 || cursor == 0 {
		return "default"
	}
	if name := std[cursor]; name != "" {
		return name
	}
	return "default"
}
