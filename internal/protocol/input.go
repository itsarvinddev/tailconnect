package protocol

import (
	"errors"
	"fmt"
	"math"
)

// InputKind identifies a remote HID input event.
type InputKind string

const (
	InputMouseMove   InputKind = "mouse_move"
	InputMouseButton InputKind = "mouse_button"
	InputMouseWheel  InputKind = "mouse_wheel"
	InputKeyDown     InputKind = "key_down"
	InputKeyUp       InputKind = "key_up"
	InputTypeText    InputKind = "type_text"
	InputReleaseAll  InputKind = "release_all"
	// InputSecureAttention asks a Windows host to send the secure attention
	// sequence (Ctrl+Alt+Del). It carries no coordinates, keys or text.
	InputSecureAttention InputKind = "secure_attention"
)

// MouseButton enumerates pointer buttons.
type MouseButton string

const (
	MouseLeft    MouseButton = "left"
	MouseMiddle  MouseButton = "middle"
	MouseRight   MouseButton = "right"
	MouseBack    MouseButton = "back"
	MouseForward MouseButton = "forward"
)

// InputEvent represents a normalized pointer or USB HID keyboard event.
type InputEvent struct {
	Kind      InputKind   `json:"kind"`
	TargetID  string      `json:"target_id,omitempty"`
	DisplayID string      `json:"display_id,omitempty"`
	X         float64     `json:"x,omitempty"`
	Y         float64     `json:"y,omitempty"`
	Button    MouseButton `json:"button,omitempty"`
	Pressed   bool        `json:"pressed,omitempty"`
	DeltaX    float64     `json:"delta_x,omitempty"`
	DeltaY    float64     `json:"delta_y,omitempty"`
	HIDCode   uint16      `json:"hid_code,omitempty"`
	Modifiers []string    `json:"modifiers,omitempty"`
	Text      string      `json:"text,omitempty"`
}

// Validate verifies coordinate bounds and required fields for an InputEvent.
func (e InputEvent) Validate() error {
	for _, value := range []float64{e.X, e.Y, e.DeltaX, e.DeltaY} {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return errors.New("input coordinates and scroll deltas must be finite")
		}
	}

	switch e.Kind {
	case InputMouseMove:
		if e.X < 0 || e.X > 1 || e.Y < 0 || e.Y > 1 {
			return errors.New("mouse_move coordinates must be normalized in [0, 1]")
		}
	case InputMouseButton:
		if e.X < 0 || e.X > 1 || e.Y < 0 || e.Y > 1 {
			return errors.New("mouse_button coordinates must be normalized in [0, 1]")
		}
		switch e.Button {
		case MouseLeft, MouseMiddle, MouseRight, MouseBack, MouseForward:
		default:
			return fmt.Errorf("invalid mouse button %q", e.Button)
		}
	case InputMouseWheel:
		// Any finite delta is valid.
	case InputKeyDown, InputKeyUp:
		if e.HIDCode == 0 {
			return errors.New("hid_code must be non-zero for key events")
		}
	case InputTypeText:
		if len(e.Text) == 0 {
			return errors.New("text must be non-empty for type_text events")
		}
		if len(e.Text) > 4096 {
			return errors.New("text exceeds 4096 byte limit")
		}
	case InputReleaseAll:
		// Always valid.
	case InputSecureAttention:
		if e.X != 0 || e.Y != 0 || e.DeltaX != 0 || e.DeltaY != 0 || e.HIDCode != 0 || e.Button != "" || e.Pressed || len(e.Modifiers) != 0 || e.Text != "" {
			return errors.New("secure_attention carries no input fields")
		}
	default:
		return fmt.Errorf("unsupported input kind %q", e.Kind)
	}
	return nil
}
