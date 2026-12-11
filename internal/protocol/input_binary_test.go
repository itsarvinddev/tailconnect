package protocol

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"testing"
)

func TestIsBinaryInputFrameDiscriminatesJSON(t *testing.T) {
	t.Parallel()

	binaryPayloads := [][]byte{
		{0x01, 0, 0, 0, 0, 0},
		{0x02, 0, 1, 0, 0, 0, 0},
		{0x03, 0, 1, 0, 0, 0, 0},
		{0x04, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		{0x05, 0, 0, 0, 0},
		{0x06, 0, 0, 0, 0},
	}
	for _, payload := range binaryPayloads {
		if !IsBinaryInputFrame(payload) {
			t.Fatalf("expected %x to be recognized as a binary input frame", payload)
		}
	}

	jsonPayloads := [][]byte{
		[]byte(`{"kind":"mouse_move"}`),
		[]byte(`  {"kind":"mouse_move"}`),
		[]byte(`[1,2,3]`),
		[]byte(`"mouse_move"`),
		[]byte(`123`),
		[]byte(`true`),
		[]byte(`null`),
		{},
	}
	for _, payload := range jsonPayloads {
		if IsBinaryInputFrame(payload) {
			t.Fatalf("expected %q to be treated as non-binary", payload)
		}
	}
}

func TestEncodeDecodeInputBinaryRoundTrip(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		ev   InputEvent
	}{
		{
			name: "mouse move origin",
			ev:   InputEvent{Kind: InputMouseMove, X: 0, Y: 0},
		},
		{
			name: "mouse move far corner",
			ev:   InputEvent{Kind: InputMouseMove, X: 1, Y: 1},
		},
		{
			name: "mouse move mid with modifiers",
			ev:   InputEvent{Kind: InputMouseMove, X: 0.25, Y: 0.75, Modifiers: []string{"ctrl", "shift"}},
		},
		{
			name: "left button down",
			ev:   InputEvent{Kind: InputMouseButton, X: 0.5, Y: 0.5, Button: MouseLeft, Pressed: true},
		},
		{
			name: "right button up",
			ev:   InputEvent{Kind: InputMouseButton, X: 0.1, Y: 0.9, Button: MouseRight, Pressed: false},
		},
		{
			name: "middle button down",
			ev:   InputEvent{Kind: InputMouseButton, X: 0.3, Y: 0.3, Button: MouseMiddle, Pressed: true},
		},
		{
			name: "back button down",
			ev:   InputEvent{Kind: InputMouseButton, X: 0.3, Y: 0.3, Button: MouseBack, Pressed: true},
		},
		{
			name: "forward button up",
			ev:   InputEvent{Kind: InputMouseButton, X: 0.3, Y: 0.3, Button: MouseForward, Pressed: false},
		},
		{
			name: "wheel",
			ev:   InputEvent{Kind: InputMouseWheel, DeltaX: -12.5, DeltaY: 99.25},
		},
		{
			name: "wheel with modifiers",
			ev:   InputEvent{Kind: InputMouseWheel, DeltaX: 0, DeltaY: -1, Modifiers: []string{"alt"}},
		},
		{
			name: "key down",
			ev:   InputEvent{Kind: InputKeyDown, HIDCode: 4, Modifiers: []string{"meta"}},
		},
		{
			name: "key up",
			ev:   InputEvent{Kind: InputKeyUp, HIDCode: 231},
		},
		{
			name: "max hid code",
			ev:   InputEvent{Kind: InputKeyDown, HIDCode: 65535},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := EncodeInputBinary(tc.ev)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if !IsBinaryInputFrame(raw) {
				t.Fatalf("encoded frame is not recognized as binary: %x", raw)
			}
			got, err := DecodeInputBinary(raw)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if err := got.Validate(); err != nil {
				t.Fatalf("decoded event failed validation: %v", err)
			}
			if got.Kind != tc.ev.Kind {
				t.Fatalf("kind = %q, want %q", got.Kind, tc.ev.Kind)
			}
			if got.TargetID != "" || got.DisplayID != "" {
				t.Fatalf("binary frames must not carry routing metadata: %+v", got)
			}
			assertClose(t, "x", got.X, tc.ev.X)
			assertClose(t, "y", got.Y, tc.ev.Y)
			assertClose(t, "delta_x", got.DeltaX, tc.ev.DeltaX)
			assertClose(t, "delta_y", got.DeltaY, tc.ev.DeltaY)
			if got.Button != tc.ev.Button {
				t.Fatalf("button = %q, want %q", got.Button, tc.ev.Button)
			}
			if got.Pressed != tc.ev.Pressed {
				t.Fatalf("pressed = %v, want %v", got.Pressed, tc.ev.Pressed)
			}
			if got.HIDCode != tc.ev.HIDCode {
				t.Fatalf("hid_code = %d, want %d", got.HIDCode, tc.ev.HIDCode)
			}
			assertSameModifiers(t, got.Modifiers, EncodeModifiers(tc.ev.Modifiers))
		})
	}
}

func TestEncodeInputBinaryRejectsUnsupportedEvents(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		ev   InputEvent
	}{
		{name: "type_text", ev: InputEvent{Kind: InputTypeText, Text: "hello"}},
		{name: "release_all", ev: InputEvent{Kind: InputReleaseAll}},
		{name: "targeted at peer", ev: InputEvent{Kind: InputMouseMove, X: 0.5, Y: 0.5, TargetID: "p_abc"}},
		{name: "display scoped", ev: InputEvent{Kind: InputMouseMove, X: 0.5, Y: 0.5, DisplayID: "display-0"}},
		{name: "unknown kind", ev: InputEvent{Kind: InputKind("nope")}},
		{name: "missing button", ev: InputEvent{Kind: InputMouseButton, X: 0.5, Y: 0.5, Pressed: true}},
		{name: "zero hid code", ev: InputEvent{Kind: InputKeyDown}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := EncodeInputBinary(tc.ev); err == nil {
				t.Fatalf("expected encode to fail for %+v", tc.ev)
			}
		})
	}
}

func TestDecodeInputBinaryRejectsMalformedFrames(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		payload []byte
	}{
		{name: "empty", payload: nil},
		{name: "json", payload: []byte(`{"kind":"mouse_move"}`)},
		{name: "unknown type", payload: []byte{0x07, 0, 0, 0, 0, 0}},
		{name: "truncated discriminator only", payload: []byte{0x01}},
		{name: "short mouse move", payload: []byte{0x01, 0, 0, 0, 0}},
		{name: "long mouse move", payload: []byte{0x01, 0, 0, 0, 0, 0, 0}},
		{name: "short button", payload: []byte{0x02, 0, 1, 0, 0, 0}},
		{name: "unknown button code", payload: []byte{0x02, 0, 99, 0, 0, 0, 0}},
		{name: "short wheel", payload: []byte{0x04, 0, 0, 0, 0, 0, 0, 0, 0}},
		{name: "short key", payload: []byte{0x05, 0, 0, 0}},
		{name: "zero hid key", payload: []byte{0x05, 0, 0, 0, 0}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeInputBinary(tc.payload); err == nil {
				t.Fatalf("expected decode to fail for %x", tc.payload)
			}
		})
	}
}

func TestEncodeInputBinaryClampsOutOfRangeCoordinates(t *testing.T) {
	t.Parallel()

	raw, err := EncodeInputBinary(InputEvent{Kind: InputMouseMove, X: -5, Y: 42})
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	got, err := DecodeInputBinary(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.X != 0 || got.Y != 1 {
		t.Fatalf("clamped coords = (%v, %v), want (0, 1)", got.X, got.Y)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("clamped event failed validation: %v", err)
	}
}

func TestEncodeInputBinaryCollapsesNonFiniteCoordinates(t *testing.T) {
	t.Parallel()

	// Both the Go and TypeScript encoders must map NaN and ±Inf to the origin so
	// a frame produced on either side decodes identically.
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		raw, err := EncodeInputBinary(InputEvent{Kind: InputMouseMove, X: v, Y: v})
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		got, err := DecodeInputBinary(raw)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got.X != 0 || got.Y != 0 {
			t.Fatalf("non-finite coord %v decoded to (%v, %v), want origin", v, got.X, got.Y)
		}
		if err := got.Validate(); err != nil {
			t.Fatalf("non-finite event failed validation: %v", err)
		}
	}
}

func TestEncodeInputBinarySanitizesNonFiniteDeltas(t *testing.T) {
	t.Parallel()

	for _, delta := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		raw, err := EncodeInputBinary(InputEvent{Kind: InputMouseWheel, DeltaX: delta, DeltaY: delta})
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		got, err := DecodeInputBinary(raw)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got.DeltaX != 0 || got.DeltaY != 0 {
			t.Fatalf("non-finite delta %v decoded to (%v, %v), want zeros", delta, got.DeltaX, got.DeltaY)
		}
	}
}

func TestBinaryFrameSizesBeatJSON(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		ev   InputEvent
		want int
	}{
		{name: "mouse_move", ev: InputEvent{Kind: InputMouseMove, X: 0.5, Y: 0.5}, want: binMouseMoveLen},
		{
			name: "mouse_button",
			ev:   InputEvent{Kind: InputMouseButton, X: 0.5, Y: 0.5, Button: MouseLeft, Pressed: true},
			want: binMouseBtnLen,
		},
		{name: "wheel", ev: InputEvent{Kind: InputMouseWheel, DeltaX: 1, DeltaY: 2}, want: binWheelLen},
		{name: "key_down", ev: InputEvent{Kind: InputKeyDown, HIDCode: 4}, want: binKeyLen},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := EncodeInputBinary(tc.ev)
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			if len(raw) != tc.want {
				t.Fatalf("frame size = %d, want %d", len(raw), tc.want)
			}
			jsonRaw, err := json.Marshal(tc.ev)
			if err != nil {
				t.Fatalf("marshal json: %v", err)
			}
			if len(raw) >= len(jsonRaw) {
				t.Fatalf("binary frame (%d B) is not smaller than JSON (%d B)", len(raw), len(jsonRaw))
			}
		})
	}
}

func TestModifierRoundTripAliases(t *testing.T) {
	t.Parallel()

	cases := []struct {
		names []string
		want  byte
	}{
		{names: nil, want: 0},
		{names: []string{"shift"}, want: BinModShift},
		{names: []string{"Shift"}, want: BinModShift},
		{names: []string{"ctrl"}, want: BinModCtrl},
		{names: []string{"control"}, want: BinModCtrl},
		{names: []string{"Control"}, want: BinModCtrl},
		{names: []string{"alt"}, want: BinModAlt},
		{names: []string{"option"}, want: BinModAlt},
		{names: []string{"meta"}, want: BinModMeta},
		{names: []string{"cmd"}, want: BinModMeta},
		{names: []string{"command"}, want: BinModMeta},
		{names: []string{"super"}, want: BinModMeta},
		{names: []string{"ctrl", "shift", "alt", "meta"}, want: BinModCtrl | BinModShift | BinModAlt | BinModMeta},
		{names: []string{"hyper", "fn"}, want: 0},
	}
	for _, tc := range cases {
		if got := EncodeModifiers(tc.names); got != tc.want {
			t.Fatalf("EncodeModifiers(%v) = %d, want %d", tc.names, got, tc.want)
		}
	}
	if DecodeModifiers(0) != nil {
		t.Fatal("DecodeModifiers(0) should be nil")
	}
}

func assertClose(t *testing.T, field string, got, want float64) {
	t.Helper()
	// u16 quantization bounds coordinate error at 1/65535; float32 wheel deltas
	// carry ~7 significant digits.
	const coordTolerance = 1.0 / 65535.0
	tolerance := coordTolerance
	if math.Abs(want) > 1 {
		tolerance = math.Abs(want) * 1e-6
	}
	if math.Abs(got-want) > tolerance {
		t.Fatalf("%s = %v, want %v (tolerance %v)", field, got, want, tolerance)
	}
}

func assertSameModifiers(t *testing.T, got []string, wantBits byte) {
	t.Helper()
	if EncodeModifiers(got) != wantBits {
		t.Fatalf("modifiers %v decode to %d, want %d", got, EncodeModifiers(got), wantBits)
	}
}

func TestBinaryWheelRejectsNonFiniteInput(t *testing.T) {
	for _, bits := range []uint32{0x7f800000, 0xff800000, 0x7fc00000} {
		frame := make([]byte, 10)
		frame[0] = BinWheel
		binary.LittleEndian.PutUint32(frame[2:6], bits)
		if _, err := DecodeInputBinary(frame); err == nil {
			t.Fatal("non-finite wheel delta accepted")
		}
	}
}
