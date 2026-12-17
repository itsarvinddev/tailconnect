package input

import "strings"

type PanicHotkeyConfig struct {
	Modifiers []string
	HIDCode   uint16
}

func DefaultPanicHotkey() PanicHotkeyConfig {
	return PanicHotkeyConfig{
		Modifiers: []string{"ctrl", "alt", "shift"},
		HIDCode:   hidKeyBackspace,
	}
}

func (c PanicHotkeyConfig) String() string {
	parts := make([]string, 0, len(c.Modifiers)+1)
	for _, m := range c.Modifiers {
		if m == "" {
			continue
		}
		parts = append(parts, strings.ToUpper(m[:1])+strings.ToLower(m[1:]))
	}
	keyName := "Key"
	if c.HIDCode == hidKeyBackspace {
		keyName = "Backspace"
	} else if c.HIDCode == hidKeyEscape {
		keyName = "Escape"
	}
	parts = append(parts, keyName)
	return strings.Join(parts, "+")
}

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
