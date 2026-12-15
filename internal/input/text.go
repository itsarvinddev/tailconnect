package input

import (
	"unicode/utf16"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
)

const hidLeftShift uint16 = 225

type hidKeyStroke struct {
	code  uint16
	shift bool
}

var asciiToHID = map[rune]hidKeyStroke{
	'a': {4, false}, 'b': {5, false}, 'c': {6, false}, 'd': {7, false},
	'e': {8, false}, 'f': {9, false}, 'g': {10, false}, 'h': {11, false},
	'i': {12, false}, 'j': {13, false}, 'k': {14, false}, 'l': {15, false},
	'm': {16, false}, 'n': {17, false}, 'o': {18, false}, 'p': {19, false},
	'q': {20, false}, 'r': {21, false}, 's': {22, false}, 't': {23, false},
	'u': {24, false}, 'v': {25, false}, 'w': {26, false}, 'x': {27, false},
	'y': {28, false}, 'z': {29, false},

	'A': {4, true}, 'B': {5, true}, 'C': {6, true}, 'D': {7, true},
	'E': {8, true}, 'F': {9, true}, 'G': {10, true}, 'H': {11, true},
	'I': {12, true}, 'J': {13, true}, 'K': {14, true}, 'L': {15, true},
	'M': {16, true}, 'N': {17, true}, 'O': {18, true}, 'P': {19, true},
	'Q': {20, true}, 'R': {21, true}, 'S': {22, true}, 'T': {23, true},
	'U': {24, true}, 'V': {25, true}, 'W': {26, true}, 'X': {27, true},
	'Y': {28, true}, 'Z': {29, true},

	'1': {30, false}, '2': {31, false}, '3': {32, false}, '4': {33, false},
	'5': {34, false}, '6': {35, false}, '7': {36, false}, '8': {37, false},
	'9': {38, false}, '0': {39, false},

	'!': {30, true}, '@': {31, true}, '#': {32, true}, '$': {33, true},
	'%': {34, true}, '^': {35, true}, '&': {36, true}, '*': {37, true},
	'(': {38, true}, ')': {39, true},

	'\n': {40, false},
	'\t': {43, false},
	' ':  {44, false},
	'-':  {45, false}, '_': {45, true},
	'=': {46, false}, '+': {46, true},
	'[': {47, false}, '{': {47, true},
	']': {48, false}, '}': {48, true},
	'\\': {49, false}, '|': {49, true},
	';': {51, false}, ':': {51, true},
	'\'': {52, false}, '"': {52, true},
	'`': {53, false}, '~': {53, true},
	',': {54, false}, '<': {54, true},
	'.': {55, false}, '>': {55, true},
	'/': {56, false}, '?': {56, true},
}

// TextToKeyEvents translates printable US-ASCII text (including newlines and
// tabs) into deterministic USB HID key_down/key_up sequences so TypeText works
// identically across Linux /dev/uinput, macOS CGEvent, and Windows SendInput.
func TextToKeyEvents(text string) []protocol.InputEvent {
	out := make([]protocol.InputEvent, 0, len(text)*2)
	for _, r := range text {
		if r == '\r' {
			continue
		}
		stroke, ok := asciiToHID[r]
		if !ok {
			continue
		}
		if stroke.shift {
			out = append(out, protocol.InputEvent{
				Kind:    protocol.InputKeyDown,
				HIDCode: hidLeftShift,
			})
		}
		out = append(out,
			protocol.InputEvent{Kind: protocol.InputKeyDown, HIDCode: stroke.code},
			protocol.InputEvent{Kind: protocol.InputKeyUp, HIDCode: stroke.code},
		)
		if stroke.shift {
			out = append(out, protocol.InputEvent{
				Kind:    protocol.InputKeyUp,
				HIDCode: hidLeftShift,
			})
		}
	}
	return out
}

// UnicodeKeyStep represents one atomic Win32 SendInput keyboard step produced
// when injecting arbitrary UTF-8 text (including international dead keys,
// accents, CJK, and emoji surrogate pairs).
type UnicodeKeyStep struct {
	IsScanCode bool
	Code       uint16 // Set-1 scan code when IsScanCode, otherwise UTF-16 code unit
}

// TextToWindowsUnicodeSteps converts arbitrary UTF-8 text into Win32 SendInput
// steps: CR/LF newlines become hardware Enter (Set-1 0x1C), tabs become
// hardware Tab (Set-1 0x0F), and all other runes become UTF-16 code units for
// KEYEVENTF_UNICODE (preserving surrogate pairs for non-BMP characters).
func TextToWindowsUnicodeSteps(text string) []UnicodeKeyStep {
	runes := []rune(text)
	steps := make([]UnicodeKeyStep, 0, len(runes))
	for idx := 0; idx < len(runes); idx++ {
		r := runes[idx]
		switch r {
		case '\r':
			if idx+1 < len(runes) && runes[idx+1] == '\n' {
				idx++
			}
			steps = append(steps, UnicodeKeyStep{IsScanCode: true, Code: 0x1C})
		case '\n':
			steps = append(steps, UnicodeKeyStep{IsScanCode: true, Code: 0x1C})
		case '\t':
			steps = append(steps, UnicodeKeyStep{IsScanCode: true, Code: 0x0F})
		default:
			if r < 0x20 {
				continue
			}
			for _, u := range utf16.Encode([]rune{r}) {
				steps = append(steps, UnicodeKeyStep{Code: u})
			}
		}
	}
	return steps
}
