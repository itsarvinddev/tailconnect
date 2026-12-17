package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
)

const (
	BinMouseMove byte = 0x01

	BinMouseDown byte = 0x02

	BinMouseUp byte = 0x03

	BinWheel byte = 0x04

	BinKeyDown byte = 0x05

	BinKeyUp byte = 0x06
)

const (
	binMouseMoveLen = 6
	binMouseBtnLen  = 7
	binWheelLen     = 10
	binKeyLen       = 5
)

const (
	BinModShift byte = 1 << 0

	BinModCtrl byte = 1 << 1

	BinModAlt byte = 1 << 2

	BinModMeta byte = 1 << 3
)

const (
	BinButtonLeft byte = 1

	BinButtonMiddle byte = 4

	BinButtonRight byte = 2

	BinButtonBack byte = 8

	BinButtonForward byte = 16
)

const BinKeyFlagRepeat byte = 1 << 0

const coordinateScale = float64(math.MaxUint16)

var ErrNotBinaryInputFrame = errors.New("payload is not a binary input frame")

// RFC 8259 valid JSON never begins with 0x01..0x06, so binary input frames share the DataChannel with legacy JSON payloads without negotiation.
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

func DecodeInputBinary(payload []byte) (event InputEvent, err error) {
	defer func() {
		if err == nil {
			err = event.Validate()
		}
	}()
	if !IsBinaryInputFrame(payload) {
		return InputEvent{}, ErrNotBinaryInputFrame
	}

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

func quantizeCoord(v float64) uint16 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	if v >= 1 {
		return 65535
	}
	return uint16(math.Round(v * coordinateScale))
}

func dequantizeCoord(v uint16) float64 {
	return float64(v) / coordinateScale
}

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
