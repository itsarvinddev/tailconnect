package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
)

// Binary HID input frames replace JSON on the high-frequency mouse, wheel, and
// keyboard DataChannel hot path.
//
// Wire format v1 (all multi-byte fields little-endian). The first byte is the
// frame discriminator: values 0x01..0x06 are binary input frames, while every
// other leading byte (JSON always starts with '{', '[', '"', a digit, a
// literal, or whitespace) keeps the legacy JSON control/input path. This makes
// the encoding self-describing, so a single DataChannel can carry both binary
// frames and JSON messages without any out-of-band negotiation, and older
// peers that only speak JSON keep working unchanged.
//
//	0x01 MOUSE_MOVE   6 bytes  [0]=0x01 [1]=modifiers [2:4]=x u16 [4:6]=y u16
//	0x02 MOUSE_DOWN   7 bytes  [0]=0x02 [1]=modifiers [2]=button [3:5]=x u16 [5:7]=y u16
//	0x03 MOUSE_UP     7 bytes  [0]=0x03 [1]=modifiers [2]=button [3:5]=x u16 [5:7]=y u16
//	0x04 WHEEL       10 bytes  [0]=0x04 [1]=modifiers [2:6]=delta_x f32 [6:10]=delta_y f32
//	0x05 KEY_DOWN     5 bytes  [0]=0x05 [1]=modifiers [2]=flags [3:5]=hid_code u16
//	0x06 KEY_UP       5 bytes  [0]=0x06 [1]=modifiers [2]=flags [3:5]=hid_code u16
//
// Pointer coordinates are quantized to 16 bits over the normalized [0, 1]
// range, which bounds the worst-case quantization error at 1/65535 (about
// 0.06 px on a 3840 px wide display).
const (
	// BinMouseMove is a normalized pointer position frame (6 bytes).
	BinMouseMove byte = 0x01
	// BinMouseDown is a pointer button press frame (7 bytes).
	BinMouseDown byte = 0x02
	// BinMouseUp is a pointer button release frame (7 bytes).
	BinMouseUp byte = 0x03
	// BinWheel is a wheel/trackpad scroll frame (10 bytes).
	BinWheel byte = 0x04
	// BinKeyDown is a keyboard press frame (5 bytes).
	BinKeyDown byte = 0x05
	// BinKeyUp is a keyboard release frame (5 bytes).
	BinKeyUp byte = 0x06
)

// Binary input frame sizes, indexed by frame type.
const (
	binMouseMoveLen = 6
	binMouseBtnLen  = 7
	binWheelLen     = 10
	binKeyLen       = 5
)

// Modifier bitmask values shared by every binary input frame.
const (
	// BinModShift is the Shift modifier bit.
	BinModShift byte = 1 << 0
	// BinModCtrl is the Control modifier bit.
	BinModCtrl byte = 1 << 1
	// BinModAlt is the Alt/Option modifier bit.
	BinModAlt byte = 1 << 2
	// BinModMeta is the Meta/Command/Super modifier bit.
	BinModMeta byte = 1 << 3
)

// Pointer button codes used by MOUSE_DOWN/MOUSE_UP frames.
const (
	// BinButtonLeft is the primary pointer button.
	BinButtonLeft byte = 1
	// BinButtonMiddle is the middle/wheel-click pointer button.
	BinButtonMiddle byte = 4
	// BinButtonRight is the secondary pointer button.
	BinButtonRight byte = 2
	// BinButtonBack is the browser "back" side button.
	BinButtonBack byte = 8
	// BinButtonForward is the browser "forward" side button.
	BinButtonForward byte = 16
)

// BinKeyFlagRepeat marks an auto-repeated key press frame.
const BinKeyFlagRepeat byte = 1 << 0

// coordinateScale is the u16 quantization denominator for normalized [0, 1]
// pointer coordinates.
const coordinateScale = 65535.0

// ErrNotBinaryInputFrame is returned when a payload is not a binary input frame.
var ErrNotBinaryInputFrame = errors.New("payload is not a binary input frame")

// IsBinaryInputFrame reports whether payload begins with a binary input frame
// discriminator (0x01..0x06). JSON payloads never do, because RFC 8259 only
// permits '{', '[', '"', a digit, a literal, or whitespace as a first byte.
func IsBinaryInputFrame(payload []byte) bool {
	if len(payload) == 0 {
		return false
	}
	switch payload[0] {
	case BinMouseMove, BinMouseDown, BinMouseUp, BinWheel, BinKeyDown, BinKeyUp:
		return true
	default:
		return false
	}
}

// EncodeInputBinary serializes ev into its compact binary frame.
//
// It returns ErrNotBinaryInputFrame for events that have no binary encoding
// (type_text, release_all) or that carry routing metadata the fixed-size frames
// cannot represent (target_id, display_id), so callers fall back to JSON.
func EncodeInputBinary(ev InputEvent) ([]byte, error) {
	if ev.TargetID != "" || ev.DisplayID != "" {
		return nil, ErrNotBinaryInputFrame
	}
	mods := EncodeModifiers(ev.Modifiers)
	switch ev.Kind {
	case InputMouseMove:
		buf := make([]byte, binMouseMoveLen)
		buf[0] = BinMouseMove
		buf[1] = mods
		binary.LittleEndian.PutUint16(buf[2:4], quantizeCoord(ev.X))
		binary.LittleEndian.PutUint16(buf[4:6], quantizeCoord(ev.Y))
		return buf, nil
	case InputMouseButton:
		code, ok := EncodeMouseButton(ev.Button)
		if !ok {
			return nil, ErrNotBinaryInputFrame
		}
		buf := make([]byte, binMouseBtnLen)
		if ev.Pressed {
			buf[0] = BinMouseDown
		} else {
			buf[0] = BinMouseUp
		}
		buf[1] = mods
		buf[2] = code
		binary.LittleEndian.PutUint16(buf[3:5], quantizeCoord(ev.X))
		binary.LittleEndian.PutUint16(buf[5:7], quantizeCoord(ev.Y))
		return buf, nil
	case InputMouseWheel:
		buf := make([]byte, binWheelLen)
		buf[0] = BinWheel
		buf[1] = mods
		binary.LittleEndian.PutUint32(buf[2:6], math.Float32bits(float32(clampDelta(ev.DeltaX))))
		binary.LittleEndian.PutUint32(buf[6:10], math.Float32bits(float32(clampDelta(ev.DeltaY))))
		return buf, nil
	case InputKeyDown, InputKeyUp:
		if ev.HIDCode == 0 {
			return nil, ErrNotBinaryInputFrame
		}
		buf := make([]byte, binKeyLen)
		if ev.Kind == InputKeyDown {
			buf[0] = BinKeyDown
		} else {
			buf[0] = BinKeyUp
		}
		buf[1] = mods
		buf[2] = 0
		binary.LittleEndian.PutUint16(buf[3:5], ev.HIDCode)
		return buf, nil
	default:
		return nil, ErrNotBinaryInputFrame
	}
}

// DecodeInputBinary parses a compact binary input frame into an InputEvent.
//
// The returned event always validates: coordinates are quantized into [0, 1],
// buttons and modifier names are canonical, and HID codes are non-zero by
// construction. target_id and display_id are left empty because the fixed-size
// frames cannot carry them.
func DecodeInputBinary(payload []byte) (event InputEvent, err error) {
	defer func() {
		if err == nil {
			err = event.Validate()
		}
	}()
	if !IsBinaryInputFrame(payload) {
		return InputEvent{}, ErrNotBinaryInputFrame
	}
	// Every frame carries the modifier bitmask in byte 1, so reject truncated
	// frames before indexing past the discriminator.
	if len(payload) < 2 {
		return InputEvent{}, fmt.Errorf("binary input frame truncated at %d bytes", len(payload))
	}
	mods := DecodeModifiers(payload[1])
	switch payload[0] {
	case BinMouseMove:
		if len(payload) != binMouseMoveLen {
			return InputEvent{}, fmt.Errorf("mouse_move frame must be %d bytes, got %d", binMouseMoveLen, len(payload))
		}
		return InputEvent{
			Kind:      InputMouseMove,
			X:         dequantizeCoord(binary.LittleEndian.Uint16(payload[2:4])),
			Y:         dequantizeCoord(binary.LittleEndian.Uint16(payload[4:6])),
			Modifiers: mods,
		}, nil
	case BinMouseDown, BinMouseUp:
		if len(payload) != binMouseBtnLen {
			return InputEvent{}, fmt.Errorf("mouse button frame must be %d bytes, got %d", binMouseBtnLen, len(payload))
		}
		button, ok := DecodeMouseButton(payload[2])
		if !ok {
			return InputEvent{}, fmt.Errorf("unknown mouse button code %d", payload[2])
		}
		return InputEvent{
			Kind:      InputMouseButton,
			X:         dequantizeCoord(binary.LittleEndian.Uint16(payload[3:5])),
			Y:         dequantizeCoord(binary.LittleEndian.Uint16(payload[5:7])),
			Button:    button,
			Pressed:   payload[0] == BinMouseDown,
			Modifiers: mods,
		}, nil
	case BinWheel:
		if len(payload) != binWheelLen {
			return InputEvent{}, fmt.Errorf("wheel frame must be %d bytes, got %d", binWheelLen, len(payload))
		}
		return InputEvent{
			Kind:      InputMouseWheel,
			DeltaX:    float64(math.Float32frombits(binary.LittleEndian.Uint32(payload[2:6]))),
			DeltaY:    float64(math.Float32frombits(binary.LittleEndian.Uint32(payload[6:10]))),
			Modifiers: mods,
		}, nil
	case BinKeyDown, BinKeyUp:
		if len(payload) != binKeyLen {
			return InputEvent{}, fmt.Errorf("key frame must be %d bytes, got %d", binKeyLen, len(payload))
		}
		hid := binary.LittleEndian.Uint16(payload[3:5])
		if hid == 0 {
			return InputEvent{}, errors.New("key frame hid_code must be non-zero")
		}
		kind := InputKeyDown
		if payload[0] == BinKeyUp {
			kind = InputKeyUp
		}
		return InputEvent{
			Kind:      kind,
			HIDCode:   hid,
			Modifiers: mods,
		}, nil
	default:
		return InputEvent{}, ErrNotBinaryInputFrame
	}
}

// EncodeModifiers folds canonical modifier names into the 4-bit wire bitmask.
// Both sides accept the same aliases as the platform injectors.
func EncodeModifiers(modifiers []string) byte {
	var bits byte
	for _, m := range modifiers {
		switch strings.ToLower(strings.TrimSpace(m)) {
		case "shift":
			bits |= BinModShift
		case "ctrl", "control":
			bits |= BinModCtrl
		case "alt", "option":
			bits |= BinModAlt
		case "meta", "cmd", "command", "super":
			bits |= BinModMeta
		}
	}
	return bits
}

// DecodeModifiers expands the wire bitmask into canonical modifier names in a
// stable order (ctrl, shift, alt, meta).
func DecodeModifiers(bits byte) []string {
	if bits&(BinModShift|BinModCtrl|BinModAlt|BinModMeta) == 0 {
		return nil
	}
	out := make([]string, 0, 4)
	if bits&BinModCtrl != 0 {
		out = append(out, "ctrl")
	}
	if bits&BinModShift != 0 {
		out = append(out, "shift")
	}
	if bits&BinModAlt != 0 {
		out = append(out, "alt")
	}
	if bits&BinModMeta != 0 {
		out = append(out, "meta")
	}
	return out
}

// EncodeMouseButton maps a canonical button name onto its wire code.
func EncodeMouseButton(b MouseButton) (byte, bool) {
	switch b {
	case MouseLeft:
		return BinButtonLeft, true
	case MouseMiddle:
		return BinButtonMiddle, true
	case MouseRight:
		return BinButtonRight, true
	case MouseBack:
		return BinButtonBack, true
	case MouseForward:
		return BinButtonForward, true
	default:
		return 0, false
	}
}

// DecodeMouseButton maps a wire button code onto its canonical button name.
func DecodeMouseButton(code byte) (MouseButton, bool) {
	switch code {
	case BinButtonLeft:
		return MouseLeft, true
	case BinButtonMiddle:
		return MouseMiddle, true
	case BinButtonRight:
		return MouseRight, true
	case BinButtonBack:
		return MouseBack, true
	case BinButtonForward:
		return MouseForward, true
	default:
		return "", false
	}
}

// quantizeCoord clamps v into [0, 1] and scales it onto the u16 wire range.
// Non-finite input (NaN, ±Inf) collapses to the origin so both encoders agree.
func quantizeCoord(v float64) uint16 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	if v >= 1 {
		return 65535
	}
	return uint16(math.Round(v * coordinateScale))
}

// dequantizeCoord converts a u16 wire coordinate back into [0, 1].
func dequantizeCoord(v uint16) float64 {
	return float64(v) / coordinateScale
}

// clampDelta bounds wheel deltas to the float32-safe range and rejects NaN.
func clampDelta(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v > 1e6 {
		return 1e6
	}
	if v < -1e6 {
		return -1e6
	}
	return v
}
