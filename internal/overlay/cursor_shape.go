package overlay

const winCursorShowing = 0x00000001

func windowsCursorShape(std map[uintptr]string, flags uint32, cursor uintptr) string {
	if flags&winCursorShowing == 0 || cursor == 0 {
		return "default"
	}
	if name := std[cursor]; name != "" {
		return name
	}
	return "default"
}
