package clipboard

func wlCopyArgsForMIME(mime string) []string {
	// Omitting --type for plain text lets wl-copy advertise UTF8_STRING, text/plain;charset=utf-8, and text/plain for Wayland and XWayland apps.
	if mime == "" || mime == "text/plain" {
		return nil
	}
	return []string{"--type", mime}
}
