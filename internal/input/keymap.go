package input

const (
	hidKeyA             uint16 = 4
	hidKeyB             uint16 = 5
	hidKeyC             uint16 = 6
	hidKeyD             uint16 = 7
	hidKeyE             uint16 = 8
	hidKeyF             uint16 = 9
	hidKeyG             uint16 = 10
	hidKeyH             uint16 = 11
	hidKeyI             uint16 = 12
	hidKeyJ             uint16 = 13
	hidKeyK             uint16 = 14
	hidKeyL             uint16 = 15
	hidKeyM             uint16 = 16
	hidKeyN             uint16 = 17
	hidKeyO             uint16 = 18
	hidKeyP             uint16 = 19
	hidKeyQ             uint16 = 20
	hidKeyR             uint16 = 21
	hidKeyS             uint16 = 22
	hidKeyT             uint16 = 23
	hidKeyU             uint16 = 24
	hidKeyV             uint16 = 25
	hidKeyW             uint16 = 26
	hidKeyX             uint16 = 27
	hidKeyY             uint16 = 28
	hidKeyZ             uint16 = 29
	hidKey1             uint16 = 30
	hidKey2             uint16 = 31
	hidKey3             uint16 = 32
	hidKey4             uint16 = 33
	hidKey5             uint16 = 34
	hidKey6             uint16 = 35
	hidKey7             uint16 = 36
	hidKey8             uint16 = 37
	hidKey9             uint16 = 38
	hidKey0             uint16 = 39
	hidKeyEnter         uint16 = 40
	hidKeyEscape        uint16 = 41
	hidKeyBackspace     uint16 = 42
	hidKeyTab           uint16 = 43
	hidKeySpace         uint16 = 44
	hidKeyMinus         uint16 = 45
	hidKeyEqual         uint16 = 46
	hidKeyLeftBrace     uint16 = 47
	hidKeyRightBrace    uint16 = 48
	hidKeyBackslash     uint16 = 49
	hidKeyNonUSHash     uint16 = 50
	hidKeySemicolon     uint16 = 51
	hidKeyApostrophe    uint16 = 52
	hidKeyGrave         uint16 = 53
	hidKeyComma         uint16 = 54
	hidKeyDot           uint16 = 55
	hidKeySlash         uint16 = 56
	hidKeyCapsLock      uint16 = 57
	hidKeyF1            uint16 = 58
	hidKeyF2            uint16 = 59
	hidKeyF3            uint16 = 60
	hidKeyF4            uint16 = 61
	hidKeyF5            uint16 = 62
	hidKeyF6            uint16 = 63
	hidKeyF7            uint16 = 64
	hidKeyF8            uint16 = 65
	hidKeyF9            uint16 = 66
	hidKeyF10           uint16 = 67
	hidKeyF11           uint16 = 68
	hidKeyF12           uint16 = 69
	hidKeyPrintScreen   uint16 = 70
	hidKeyScrollLock    uint16 = 71
	hidKeyPause         uint16 = 72
	hidKeyInsert        uint16 = 73
	hidKeyHome          uint16 = 74
	hidKeyPageUp        uint16 = 75
	hidKeyDelete        uint16 = 76
	hidKeyEnd           uint16 = 77
	hidKeyPageDown      uint16 = 78
	hidKeyRight         uint16 = 79
	hidKeyLeft          uint16 = 80
	hidKeyDown          uint16 = 81
	hidKeyUp            uint16 = 82
	hidKeyNumLock       uint16 = 83
	hidKeyKPSlash       uint16 = 84
	hidKeyKPAsterisk    uint16 = 85
	hidKeyKPMinus       uint16 = 86
	hidKeyKPPlus        uint16 = 87
	hidKeyKPEnter       uint16 = 88
	hidKeyKP1           uint16 = 89
	hidKeyKP2           uint16 = 90
	hidKeyKP3           uint16 = 91
	hidKeyKP4           uint16 = 92
	hidKeyKP5           uint16 = 93
	hidKeyKP6           uint16 = 94
	hidKeyKP7           uint16 = 95
	hidKeyKP8           uint16 = 96
	hidKeyKP9           uint16 = 97
	hidKeyKP0           uint16 = 98
	hidKeyKPDot         uint16 = 99
	hidKeyIntlBackslash uint16 = 100
	hidKeyContextMenu   uint16 = 101
	hidKeyIntlRo        uint16 = 135
	hidKeyIntlYen       uint16 = 137
	hidKeyLeftCtrl      uint16 = 224
	hidKeyLeftShift     uint16 = 225
	hidKeyLeftAlt       uint16 = 226
	hidKeyLeftMeta      uint16 = 227
	hidKeyRightCtrl     uint16 = 228
	hidKeyRightShift    uint16 = 229
	hidKeyRightAlt      uint16 = 230
	hidKeyRightMeta     uint16 = 231
)

var hidToLinuxEvdev = map[uint16]uint16{
	hidKeyA: 30, hidKeyB: 48, hidKeyC: 46, hidKeyD: 32, hidKeyE: 18,
	hidKeyF: 33, hidKeyG: 34, hidKeyH: 35, hidKeyI: 23, hidKeyJ: 36,
	hidKeyK: 37, hidKeyL: 38, hidKeyM: 50, hidKeyN: 49, hidKeyO: 24,
	hidKeyP: 25, hidKeyQ: 16, hidKeyR: 19, hidKeyS: 31, hidKeyT: 20,
	hidKeyU: 22, hidKeyV: 47, hidKeyW: 17, hidKeyX: 45, hidKeyY: 21,
	hidKeyZ: 44,
	hidKey1: 2, hidKey2: 3, hidKey3: 4, hidKey4: 5, hidKey5: 6,
	hidKey6: 7, hidKey7: 8, hidKey8: 9, hidKey9: 10, hidKey0: 11,
	hidKeyEnter:         28,
	hidKeyEscape:        1,
	hidKeyBackspace:     14,
	hidKeyTab:           15,
	hidKeySpace:         57,
	hidKeyMinus:         12,
	hidKeyEqual:         13,
	hidKeyLeftBrace:     26,
	hidKeyRightBrace:    27,
	hidKeyBackslash:     43,
	hidKeyNonUSHash:     43,
	hidKeySemicolon:     39,
	hidKeyApostrophe:    40,
	hidKeyGrave:         41,
	hidKeyComma:         51,
	hidKeyDot:           52,
	hidKeySlash:         53,
	hidKeyCapsLock:      58,
	hidKeyF1:            59,
	hidKeyF2:            60,
	hidKeyF3:            61,
	hidKeyF4:            62,
	hidKeyF5:            63,
	hidKeyF6:            64,
	hidKeyF7:            65,
	hidKeyF8:            66,
	hidKeyF9:            67,
	hidKeyF10:           68,
	hidKeyF11:           87,
	hidKeyF12:           88,
	hidKeyPrintScreen:   99,
	hidKeyScrollLock:    70,
	hidKeyPause:         119,
	hidKeyInsert:        110,
	hidKeyHome:          102,
	hidKeyPageUp:        104,
	hidKeyDelete:        111,
	hidKeyEnd:           107,
	hidKeyPageDown:      109,
	hidKeyRight:         106,
	hidKeyLeft:          105,
	hidKeyDown:          108,
	hidKeyUp:            103,
	hidKeyNumLock:       69,
	hidKeyKPSlash:       98,
	hidKeyKPAsterisk:    55,
	hidKeyKPMinus:       74,
	hidKeyKPPlus:        78,
	hidKeyKPEnter:       96,
	hidKeyKP1:           79,
	hidKeyKP2:           80,
	hidKeyKP3:           81,
	hidKeyKP4:           75,
	hidKeyKP5:           76,
	hidKeyKP6:           77,
	hidKeyKP7:           71,
	hidKeyKP8:           72,
	hidKeyKP9:           73,
	hidKeyKP0:           82,
	hidKeyKPDot:         83,
	hidKeyIntlBackslash: 86,
	hidKeyContextMenu:   127,
	hidKeyIntlRo:        89,
	hidKeyIntlYen:       124,
	hidKeyLeftCtrl:      29,
	hidKeyLeftShift:     42,
	hidKeyLeftAlt:       56,
	hidKeyLeftMeta:      125,
	hidKeyRightCtrl:     97,
	hidKeyRightShift:    54,
	hidKeyRightAlt:      100,
	hidKeyRightMeta:     126,
}

var hidToWindowsVK = map[uint16]uint16{
	hidKeyA: 0x41, hidKeyB: 0x42, hidKeyC: 0x43, hidKeyD: 0x44, hidKeyE: 0x45,
	hidKeyF: 0x46, hidKeyG: 0x47, hidKeyH: 0x48, hidKeyI: 0x49, hidKeyJ: 0x4A,
	hidKeyK: 0x4B, hidKeyL: 0x4C, hidKeyM: 0x4D, hidKeyN: 0x4E, hidKeyO: 0x4F,
	hidKeyP: 0x50, hidKeyQ: 0x51, hidKeyR: 0x52, hidKeyS: 0x53, hidKeyT: 0x54,
	hidKeyU: 0x55, hidKeyV: 0x56, hidKeyW: 0x57, hidKeyX: 0x58, hidKeyY: 0x59,
	hidKeyZ: 0x5A,
	hidKey1: 0x31, hidKey2: 0x32, hidKey3: 0x33, hidKey4: 0x34, hidKey5: 0x35,
	hidKey6: 0x36, hidKey7: 0x37, hidKey8: 0x38, hidKey9: 0x39, hidKey0: 0x30,
	hidKeyEnter:         0x0D,
	hidKeyEscape:        0x1B,
	hidKeyBackspace:     0x08,
	hidKeyTab:           0x09,
	hidKeySpace:         0x20,
	hidKeyMinus:         0xBD,
	hidKeyEqual:         0xBB,
	hidKeyLeftBrace:     0xDB,
	hidKeyRightBrace:    0xDD,
	hidKeyBackslash:     0xDC,
	hidKeySemicolon:     0xBA,
	hidKeyApostrophe:    0xDE,
	hidKeyGrave:         0xC0,
	hidKeyComma:         0xBC,
	hidKeyDot:           0xBE,
	hidKeySlash:         0xBF,
	hidKeyCapsLock:      0x14,
	hidKeyF1:            0x70,
	hidKeyF2:            0x71,
	hidKeyF3:            0x72,
	hidKeyF4:            0x73,
	hidKeyF5:            0x74,
	hidKeyF6:            0x75,
	hidKeyF7:            0x76,
	hidKeyF8:            0x77,
	hidKeyF9:            0x78,
	hidKeyF10:           0x79,
	hidKeyF11:           0x7A,
	hidKeyF12:           0x7B,
	hidKeyPrintScreen:   0x2C,
	hidKeyScrollLock:    0x91,
	hidKeyPause:         0x13,
	hidKeyInsert:        0x2D,
	hidKeyHome:          0x24,
	hidKeyPageUp:        0x21,
	hidKeyDelete:        0x2E,
	hidKeyEnd:           0x23,
	hidKeyPageDown:      0x22,
	hidKeyRight:         0x27,
	hidKeyLeft:          0x25,
	hidKeyDown:          0x28,
	hidKeyUp:            0x26,
	hidKeyNumLock:       0x90,
	hidKeyKPSlash:       0x6F,
	hidKeyKPAsterisk:    0x6A,
	hidKeyKPMinus:       0x6D,
	hidKeyKPPlus:        0x6B,
	hidKeyKPEnter:       0x0D,
	hidKeyKP1:           0x61,
	hidKeyKP2:           0x62,
	hidKeyKP3:           0x63,
	hidKeyKP4:           0x64,
	hidKeyKP5:           0x65,
	hidKeyKP6:           0x66,
	hidKeyKP7:           0x67,
	hidKeyKP8:           0x68,
	hidKeyKP9:           0x69,
	hidKeyKP0:           0x60,
	hidKeyKPDot:         0x6E,
	hidKeyIntlBackslash: 0xE2,
	hidKeyContextMenu:   0x5D,
	hidKeyLeftCtrl:      0xA2,
	hidKeyLeftShift:     0xA0,
	hidKeyLeftAlt:       0xA4,
	hidKeyLeftMeta:      0x5B,
	hidKeyRightCtrl:     0xA3,
	hidKeyRightShift:    0xA1,
	hidKeyRightAlt:      0xA5,
	hidKeyRightMeta:     0x5C,
}

var hidToDarwinKeyCode = map[uint16]uint16{
	hidKeyA: 0x00, hidKeyB: 0x0B, hidKeyC: 0x08, hidKeyD: 0x02, hidKeyE: 0x0E,
	hidKeyF: 0x03, hidKeyG: 0x05, hidKeyH: 0x04, hidKeyI: 0x22, hidKeyJ: 0x26,
	hidKeyK: 0x28, hidKeyL: 0x25, hidKeyM: 0x2E, hidKeyN: 0x2D, hidKeyO: 0x1F,
	hidKeyP: 0x23, hidKeyQ: 0x0C, hidKeyR: 0x0F, hidKeyS: 0x01, hidKeyT: 0x11,
	hidKeyU: 0x20, hidKeyV: 0x09, hidKeyW: 0x0D, hidKeyX: 0x07, hidKeyY: 0x10,
	hidKeyZ: 0x06,
	hidKey1: 0x12, hidKey2: 0x13, hidKey3: 0x14, hidKey4: 0x15, hidKey5: 0x17,
	hidKey6: 0x16, hidKey7: 0x1A, hidKey8: 0x1C, hidKey9: 0x19, hidKey0: 0x1D,
	hidKeyEnter:         0x24,
	hidKeyEscape:        0x35,
	hidKeyBackspace:     0x33,
	hidKeyTab:           0x30,
	hidKeySpace:         0x31,
	hidKeyMinus:         0x1B,
	hidKeyEqual:         0x18,
	hidKeyLeftBrace:     0x21,
	hidKeyRightBrace:    0x1E,
	hidKeyBackslash:     0x2A,
	hidKeySemicolon:     0x29,
	hidKeyApostrophe:    0x27,
	hidKeyGrave:         0x32,
	hidKeyComma:         0x2B,
	hidKeyDot:           0x2F,
	hidKeySlash:         0x2C,
	hidKeyCapsLock:      0x39,
	hidKeyF1:            0x7A,
	hidKeyF2:            0x78,
	hidKeyF3:            0x63,
	hidKeyF4:            0x76,
	hidKeyF5:            0x60,
	hidKeyF6:            0x61,
	hidKeyF7:            0x62,
	hidKeyF8:            0x64,
	hidKeyF9:            0x65,
	hidKeyF10:           0x6D,
	hidKeyF11:           0x67,
	hidKeyF12:           0x6F,
	hidKeyHome:          0x73,
	hidKeyPageUp:        0x74,
	hidKeyDelete:        0x75,
	hidKeyEnd:           0x77,
	hidKeyPageDown:      0x79,
	hidKeyRight:         0x7C,
	hidKeyLeft:          0x7B,
	hidKeyDown:          0x7D,
	hidKeyUp:            0x7E,
	hidKeyKPSlash:       0x4B,
	hidKeyKPAsterisk:    0x43,
	hidKeyKPMinus:       0x4E,
	hidKeyKPPlus:        0x45,
	hidKeyKPEnter:       0x4C,
	hidKeyKP1:           0x53,
	hidKeyKP2:           0x54,
	hidKeyKP3:           0x55,
	hidKeyKP4:           0x56,
	hidKeyKP5:           0x57,
	hidKeyKP6:           0x58,
	hidKeyKP7:           0x59,
	hidKeyKP8:           0x5B,
	hidKeyKP9:           0x5C,
	hidKeyKP0:           0x52,
	hidKeyKPDot:         0x41,
	hidKeyIntlBackslash: 0x0A,
	hidKeyLeftCtrl:      0x3B,
	hidKeyLeftShift:     0x38,
	hidKeyLeftAlt:       0x3A,
	hidKeyLeftMeta:      0x37,
	hidKeyRightCtrl:     0x3E,
	hidKeyRightShift:    0x3C,
	hidKeyRightAlt:      0x3D,
	hidKeyRightMeta:     0x36,
}

type WindowsSet1Scan struct {
	Scan     uint16
	Extended bool
}

// Win32 KEYEVENTF_SCANCODE routes via the active layout; NumLock requires KEYEVENTF_EXTENDEDKEY (E0 45),
// and Pause (E1 1D 45) is omitted because it has no single-word scan code and falls back to VK_PAUSE.
var hidToWindowsSet1Scan = map[uint16]WindowsSet1Scan{
	hidKeyA: {0x1E, false}, hidKeyB: {0x30, false}, hidKeyC: {0x2E, false}, hidKeyD: {0x20, false}, hidKeyE: {0x12, false},
	hidKeyF: {0x21, false}, hidKeyG: {0x22, false}, hidKeyH: {0x23, false}, hidKeyI: {0x17, false}, hidKeyJ: {0x24, false},
	hidKeyK: {0x25, false}, hidKeyL: {0x26, false}, hidKeyM: {0x32, false}, hidKeyN: {0x31, false}, hidKeyO: {0x18, false},
	hidKeyP: {0x19, false}, hidKeyQ: {0x10, false}, hidKeyR: {0x13, false}, hidKeyS: {0x1F, false}, hidKeyT: {0x14, false},
	hidKeyU: {0x16, false}, hidKeyV: {0x2F, false}, hidKeyW: {0x11, false}, hidKeyX: {0x2D, false}, hidKeyY: {0x15, false},
	hidKeyZ: {0x2C, false},
	hidKey1: {0x02, false}, hidKey2: {0x03, false}, hidKey3: {0x04, false}, hidKey4: {0x05, false}, hidKey5: {0x06, false},
	hidKey6: {0x07, false}, hidKey7: {0x08, false}, hidKey8: {0x09, false}, hidKey9: {0x0A, false}, hidKey0: {0x0B, false},
	hidKeyEnter:         {0x1C, false},
	hidKeyEscape:        {0x01, false},
	hidKeyBackspace:     {0x0E, false},
	hidKeyTab:           {0x0F, false},
	hidKeySpace:         {0x39, false},
	hidKeyMinus:         {0x0C, false},
	hidKeyEqual:         {0x0D, false},
	hidKeyLeftBrace:     {0x1A, false},
	hidKeyRightBrace:    {0x1B, false},
	hidKeyBackslash:     {0x2B, false},
	hidKeyNonUSHash:     {0x2B, false},
	hidKeySemicolon:     {0x27, false},
	hidKeyApostrophe:    {0x28, false},
	hidKeyGrave:         {0x29, false},
	hidKeyComma:         {0x33, false},
	hidKeyDot:           {0x34, false},
	hidKeySlash:         {0x35, false},
	hidKeyCapsLock:      {0x3A, false},
	hidKeyF1:            {0x3B, false},
	hidKeyF2:            {0x3C, false},
	hidKeyF3:            {0x3D, false},
	hidKeyF4:            {0x3E, false},
	hidKeyF5:            {0x3F, false},
	hidKeyF6:            {0x40, false},
	hidKeyF7:            {0x41, false},
	hidKeyF8:            {0x42, false},
	hidKeyF9:            {0x43, false},
	hidKeyF10:           {0x44, false},
	hidKeyF11:           {0x57, false},
	hidKeyF12:           {0x58, false},
	hidKeyPrintScreen:   {0x37, true},
	hidKeyScrollLock:    {0x46, false},
	hidKeyInsert:        {0x52, true},
	hidKeyHome:          {0x47, true},
	hidKeyPageUp:        {0x49, true},
	hidKeyDelete:        {0x53, true},
	hidKeyEnd:           {0x4F, true},
	hidKeyPageDown:      {0x51, true},
	hidKeyRight:         {0x4D, true},
	hidKeyLeft:          {0x4B, true},
	hidKeyDown:          {0x50, true},
	hidKeyUp:            {0x48, true},
	hidKeyNumLock:       {0x45, true},
	hidKeyKPSlash:       {0x35, true},
	hidKeyKPAsterisk:    {0x37, false},
	hidKeyKPMinus:       {0x4A, false},
	hidKeyKPPlus:        {0x4E, false},
	hidKeyKPEnter:       {0x1C, true},
	hidKeyKP1:           {0x4F, false},
	hidKeyKP2:           {0x50, false},
	hidKeyKP3:           {0x51, false},
	hidKeyKP4:           {0x4B, false},
	hidKeyKP5:           {0x4C, false},
	hidKeyKP6:           {0x4D, false},
	hidKeyKP7:           {0x47, false},
	hidKeyKP8:           {0x48, false},
	hidKeyKP9:           {0x49, false},
	hidKeyKP0:           {0x52, false},
	hidKeyKPDot:         {0x53, false},
	hidKeyIntlBackslash: {0x56, false},
	hidKeyContextMenu:   {0x5D, true},
	hidKeyIntlRo:        {0x73, false},
	hidKeyIntlYen:       {0x7D, false},
	hidKeyLeftCtrl:      {0x1D, false},
	hidKeyLeftShift:     {0x2A, false},
	hidKeyLeftAlt:       {0x38, false},
	hidKeyLeftMeta:      {0x5B, true},
	hidKeyRightCtrl:     {0x1D, true},
	hidKeyRightShift:    {0x36, false},
	hidKeyRightAlt:      {0x38, true},
	hidKeyRightMeta:     {0x5C, true},
}

func HIDToLinuxEvdev(hidCode uint16) (uint16, bool) {
	code, ok := hidToLinuxEvdev[hidCode]
	return code, ok
}

func HIDToWindowsVK(hidCode uint16) (uint16, bool) {
	code, ok := hidToWindowsVK[hidCode]
	return code, ok
}

func HIDToWindowsSet1ScanCode(hidCode uint16) (scan uint16, extended bool, ok bool) {
	entry, found := hidToWindowsSet1Scan[hidCode]
	if !found {
		return 0, false, false
	}
	return entry.Scan, entry.Extended, true
}

func HIDToDarwinKeyCode(hidCode uint16) (uint16, bool) {
	code, ok := hidToDarwinKeyCode[hidCode]
	return code, ok
}
