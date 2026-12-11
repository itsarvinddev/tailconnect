package input

// USB HID Usage Page 0x07 (Keyboard/Keypad) -> Linux evdev KEY_* codes
// (from <linux/input-event-codes.h>).
var hidToLinuxEvdev = map[uint16]uint16{
	4: 30, 5: 48, 6: 46, 7: 32, 8: 18, 9: 33, 10: 34, 11: 35, 12: 23, 13: 36, // A-J
	14: 37, 15: 38, 16: 50, 17: 49, 18: 24, 19: 25, 20: 16, 21: 19, 22: 31, 23: 20, // K-T
	24: 22, 25: 47, 26: 17, 27: 45, 28: 21, 29: 44, // U-Z
	30: 2, 31: 3, 32: 4, 33: 5, 34: 6, 35: 7, 36: 8, 37: 9, 38: 10, 39: 11, // 1-0
	40: 28,                                                                                         // Enter
	41: 1,                                                                                          // Escape
	42: 14,                                                                                         // Backspace
	43: 15,                                                                                         // Tab
	44: 57,                                                                                         // Space
	45: 12,                                                                                         // Minus
	46: 13,                                                                                         // Equal
	47: 26,                                                                                         // LeftBrace
	48: 27,                                                                                         // RightBrace
	49: 43,                                                                                         // Backslash
	51: 39,                                                                                         // Semicolon
	52: 40,                                                                                         // Apostrophe
	53: 41,                                                                                         // Grave
	54: 51,                                                                                         // Comma
	55: 52,                                                                                         // Dot
	56: 53,                                                                                         // Slash
	57: 58,                                                                                         // CapsLock
	58: 59, 59: 60, 60: 61, 61: 62, 62: 63, 63: 64, 64: 65, 65: 66, 66: 67, 67: 68, 68: 87, 69: 88, // F1-F12
	70: 99,                                                                         // PrintScreen (KEY_SYSRQ)
	71: 70,                                                                         // ScrollLock
	72: 119,                                                                        // Pause
	73: 110,                                                                        // Insert
	74: 102,                                                                        // Home
	75: 104,                                                                        // PageUp
	76: 111,                                                                        // Delete
	77: 107,                                                                        // End
	78: 109,                                                                        // PageDown
	79: 106,                                                                        // Right
	80: 105,                                                                        // Left
	81: 108,                                                                        // Down
	82: 103,                                                                        // Up
	83: 69,                                                                         // NumLock
	84: 98,                                                                         // KP Slash
	85: 55,                                                                         // KP Asterisk
	86: 74,                                                                         // KP Minus
	87: 78,                                                                         // KP Plus
	88: 96,                                                                         // KP Enter
	89: 79, 90: 80, 91: 81, 92: 75, 93: 76, 94: 77, 95: 71, 96: 72, 97: 73, 98: 82, // KP 1-0
	99:  83,  // KP Dot
	100: 86,  // IntlBackslash (KEY_102ND)
	101: 127, // ContextMenu (KEY_COMPOSE)
	224: 29,  // LeftCtrl
	225: 42,  // LeftShift
	226: 56,  // LeftAlt
	227: 125, // LeftMeta
	228: 97,  // RightCtrl
	229: 54,  // RightShift
	230: 100, // RightAlt
	231: 126, // RightMeta
}

// USB HID Usage Page 0x07 -> Windows Virtual-Key (VK_*) codes.
var hidToWindowsVK = map[uint16]uint16{
	4: 0x41, 5: 0x42, 6: 0x43, 7: 0x44, 8: 0x45, 9: 0x46, 10: 0x47, 11: 0x48, 12: 0x49, 13: 0x4A,
	14: 0x4B, 15: 0x4C, 16: 0x4D, 17: 0x4E, 18: 0x4F, 19: 0x50, 20: 0x51, 21: 0x52, 22: 0x53, 23: 0x54,
	24: 0x55, 25: 0x56, 26: 0x57, 27: 0x58, 28: 0x59, 29: 0x5A,
	30: 0x31, 31: 0x32, 32: 0x33, 33: 0x34, 34: 0x35, 35: 0x36, 36: 0x37, 37: 0x38, 38: 0x39, 39: 0x30,
	40: 0x0D, 41: 0x1B, 42: 0x08, 43: 0x09, 44: 0x20,
	45: 0xBD, 46: 0xBB, 47: 0xDB, 48: 0xDD, 49: 0xDC,
	51: 0xBA, 52: 0xDE, 53: 0xC0, 54: 0xBC, 55: 0xBE, 56: 0xBF, 57: 0x14,
	58: 0x70, 59: 0x71, 60: 0x72, 61: 0x73, 62: 0x74, 63: 0x75, 64: 0x76, 65: 0x77, 66: 0x78, 67: 0x79, 68: 0x7A, 69: 0x7B,
	70: 0x2C, 71: 0x91, 72: 0x13,
	73: 0x2D, 74: 0x24, 75: 0x21, 76: 0x2E, 77: 0x23, 78: 0x22,
	79: 0x27, 80: 0x25, 81: 0x28, 82: 0x26,
	83: 0x90, 84: 0x6F, 85: 0x6A, 86: 0x6D, 87: 0x6B, 88: 0x0D,
	89: 0x61, 90: 0x62, 91: 0x63, 92: 0x64, 93: 0x65, 94: 0x66, 95: 0x67, 96: 0x68, 97: 0x69, 98: 0x60,
	99: 0x6E, 100: 0xE2, 101: 0x5D,
	224: 0xA2, 225: 0xA0, 226: 0xA4, 227: 0x5B,
	228: 0xA3, 229: 0xA1, 230: 0xA5, 231: 0x5C,
}

// USB HID Usage Page 0x07 -> macOS HIToolbox CGKeyCode (kVK_*) codes.
var hidToDarwinKeyCode = map[uint16]uint16{
	4: 0x00, 5: 0x0B, 6: 0x08, 7: 0x02, 8: 0x0E, 9: 0x03, 10: 0x05, 11: 0x04, 12: 0x22, 13: 0x26,
	14: 0x28, 15: 0x25, 16: 0x2E, 17: 0x2D, 18: 0x1F, 19: 0x23, 20: 0x0C, 21: 0x0F, 22: 0x01, 23: 0x11,
	24: 0x20, 25: 0x09, 26: 0x0D, 27: 0x07, 28: 0x10, 29: 0x06,
	30: 0x12, 31: 0x13, 32: 0x14, 33: 0x15, 34: 0x17, 35: 0x16, 36: 0x1A, 37: 0x1C, 38: 0x19, 39: 0x1D,
	40: 0x24, 41: 0x35, 42: 0x33, 43: 0x30, 44: 0x31,
	45: 0x1B, 46: 0x18, 47: 0x21, 48: 0x1E, 49: 0x2A,
	51: 0x29, 52: 0x27, 53: 0x32, 54: 0x2B, 55: 0x2F, 56: 0x2C, 57: 0x39,
	58: 0x7A, 59: 0x78, 60: 0x63, 61: 0x76, 62: 0x60, 63: 0x61, 64: 0x62, 65: 0x64, 66: 0x65, 67: 0x6D, 68: 0x67, 69: 0x6F,
	74: 0x73, 75: 0x74, 76: 0x75, 77: 0x77, 78: 0x79,
	79: 0x7C, 80: 0x7B, 81: 0x7D, 82: 0x7E,
	84: 0x4B, 85: 0x43, 86: 0x4E, 87: 0x45, 88: 0x4C,
	89: 0x53, 90: 0x54, 91: 0x55, 92: 0x56, 93: 0x57, 94: 0x58, 95: 0x59, 96: 0x5B, 97: 0x5C, 98: 0x52,
	99: 0x41, 100: 0x0A,
	224: 0x3B, 225: 0x38, 226: 0x3A, 227: 0x37,
	228: 0x3E, 229: 0x3C, 230: 0x3D, 231: 0x36,
}

// WindowsSet1Scan describes a PS/2 Set-1 hardware scan code and whether the
// Win32 SendInput KEYEVENTF_EXTENDEDKEY (0xE0 prefix) flag is required.
type WindowsSet1Scan struct {
	Scan     uint16
	Extended bool
}

// USB HID Usage Page 0x07 -> PS/2 Set-1 hardware make codes for Win32 SendInput
// KEYEVENTF_SCANCODE. Sending hardware scan codes lets Windows translate keys
// through the host's active keyboard layout (AZERTY, QWERTZ, Dvorak, JIS, etc.)
// instead of forcing US-QWERTY virtual keys.
//
// Pause (HID 72, E1 1D 45) is intentionally omitted so injector_windows falls
// back to VK_PAUSE (0x13).
var hidToWindowsSet1Scan = map[uint16]WindowsSet1Scan{
	// A-Z
	4: {0x1E, false}, 5: {0x30, false}, 6: {0x2E, false}, 7: {0x20, false}, 8: {0x12, false},
	9: {0x21, false}, 10: {0x22, false}, 11: {0x23, false}, 12: {0x17, false}, 13: {0x24, false},
	14: {0x25, false}, 15: {0x26, false}, 16: {0x32, false}, 17: {0x31, false}, 18: {0x18, false},
	19: {0x19, false}, 20: {0x10, false}, 21: {0x13, false}, 22: {0x1F, false}, 23: {0x14, false},
	24: {0x16, false}, 25: {0x2F, false}, 26: {0x11, false}, 27: {0x2D, false}, 28: {0x15, false},
	29: {0x2C, false},
	// 1-0
	30: {0x02, false}, 31: {0x03, false}, 32: {0x04, false}, 33: {0x05, false}, 34: {0x06, false},
	35: {0x07, false}, 36: {0x08, false}, 37: {0x09, false}, 38: {0x0A, false}, 39: {0x0B, false},
	// Control & punctuation
	40: {0x1C, false}, // Enter
	41: {0x01, false}, // Escape
	42: {0x0E, false}, // Backspace
	43: {0x0F, false}, // Tab
	44: {0x39, false}, // Space
	45: {0x0C, false}, // Minus
	46: {0x0D, false}, // Equal
	47: {0x1A, false}, // LeftBrace
	48: {0x1B, false}, // RightBrace
	49: {0x2B, false}, // Backslash
	50: {0x2B, false}, // NonUSHash (ISO physical key shares 0x2B)
	51: {0x27, false}, // Semicolon
	52: {0x28, false}, // Apostrophe
	53: {0x29, false}, // Grave
	54: {0x33, false}, // Comma
	55: {0x34, false}, // Dot
	56: {0x35, false}, // Slash
	57: {0x3A, false}, // CapsLock
	// F1-F12
	58: {0x3B, false}, 59: {0x3C, false}, 60: {0x3D, false}, 61: {0x3E, false},
	62: {0x3F, false}, 63: {0x40, false}, 64: {0x41, false}, 65: {0x42, false},
	66: {0x43, false}, 67: {0x44, false}, 68: {0x57, false}, 69: {0x58, false},
	// System & navigation
	70: {0x37, true},  // PrintScreen (E0 37)
	71: {0x46, false}, // ScrollLock
	73: {0x52, true},  // Insert
	74: {0x47, true},  // Home
	75: {0x49, true},  // PageUp
	76: {0x53, true},  // Delete
	77: {0x4F, true},  // End
	78: {0x51, true},  // PageDown
	79: {0x4D, true},  // Right
	80: {0x4B, true},  // Left
	81: {0x50, true},  // Down
	82: {0x48, true},  // Up
	// Numeric keypad
	83: {0x45, true},  // NumLock (E0 45 in Win32 SendInput)
	84: {0x35, true},  // KP Slash
	85: {0x37, false}, // KP Asterisk
	86: {0x4A, false}, // KP Minus
	87: {0x4E, false}, // KP Plus
	88: {0x1C, true},  // KP Enter
	89: {0x4F, false}, 90: {0x50, false}, 91: {0x51, false},
	92: {0x4B, false}, 93: {0x4C, false}, 94: {0x4D, false},
	95: {0x47, false}, 96: {0x48, false}, 97: {0x49, false},
	98: {0x52, false}, 99: {0x53, false}, // KP 0, KP Dot
	// International & menu keys
	100: {0x56, false}, // IntlBackslash (ISO 102nd key)
	101: {0x5D, true},  // ContextMenu
	135: {0x73, false}, // IntlRo (JIS/ABNT2)
	137: {0x7D, false}, // IntlYen (JIS)
	// Modifiers
	224: {0x1D, false}, // LeftCtrl
	225: {0x2A, false}, // LeftShift
	226: {0x38, false}, // LeftAlt
	227: {0x5B, true},  // LeftMeta (LWin)
	228: {0x1D, true},  // RightCtrl
	229: {0x36, false}, // RightShift
	230: {0x38, true},  // RightAlt (AltGr)
	231: {0x5C, true},  // RightMeta (RWin)
}

// HIDToLinuxEvdev translates a USB HID scancode to a Linux evdev KEY_* code.
func HIDToLinuxEvdev(hidCode uint16) (uint16, bool) {
	code, ok := hidToLinuxEvdev[hidCode]
	return code, ok
}

// HIDToWindowsVK translates a USB HID scancode to a Windows Virtual-Key code.
func HIDToWindowsVK(hidCode uint16) (uint16, bool) {
	code, ok := hidToWindowsVK[hidCode]
	return code, ok
}

// HIDToWindowsSet1ScanCode translates a USB HID scancode to a PS/2 Set-1
// hardware scan code and extended-key flag for Win32 SendInput KEYEVENTF_SCANCODE.
func HIDToWindowsSet1ScanCode(hidCode uint16) (scan uint16, extended bool, ok bool) {
	entry, found := hidToWindowsSet1Scan[hidCode]
	if !found {
		return 0, false, false
	}
	return entry.Scan, entry.Extended, true
}

// HIDToDarwinKeyCode translates a USB HID scancode to a macOS CGKeyCode.
func HIDToDarwinKeyCode(hidCode uint16) (uint16, bool) {
	code, ok := hidToDarwinKeyCode[hidCode]
	return code, ok
}
