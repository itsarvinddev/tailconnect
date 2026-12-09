package input

import "strings"

// PanicHotkeyConfig defines the local host keyboard chord that immediately
// executes PermissionGuard.PanicRevoke (default: Ctrl+Alt+Shift+Backspace).
type PanicHotkeyConfig struct {
	Modifiers []string
	HIDCode   uint16 // 42 == USB HID Backspace
}

// DefaultPanicHotkey returns the cross-platform panic revoke chord
// (Ctrl+Alt+Shift+Backspace).
func DefaultPanicHotkey() PanicHotkeyConfig {
	return PanicHotkeyConfig{
		Modifiers: []string{"ctrl", "alt", "shift"},
		HIDCode:   42,
	}
}

// MatchPanicChord reports whether the observed modifier set and USB HID key
// match cfg.
func MatchPanicChord(cfg PanicHotkeyConfig, modifiers []string, hidCode uint16) bool {
	if hidCode == 0 || hidCode != cfg.HIDCode {
		return false
	}
	present := make(map[string]struct{}, len(modifiers))
	for _, m := range modifiers {
		present[strings.ToLower(strings.TrimSpace(m))] = struct{}{}
	}
	for _, req := range cfg.Modifiers {
		if _, ok := present[strings.ToLower(strings.TrimSpace(req))]; !ok {
			return false
		}
	}
	return true
}
