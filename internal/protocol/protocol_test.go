package protocol

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSignalingEnvelopeRoundTrip(t *testing.T) {
	env := SignalEnvelope{
		Version:  Version,
		Type:     SignalSDPOffer,
		RoomID:   "rm_test123",
		SenderID: "p_host",
		TargetID: "p_guest",
		SentAt:   time.Now().UTC().Truncate(time.Second),
		Payload:  json.RawMessage(`{"sdp":"v=0"}`),
	}
	if err := env.Validate(); err != nil {
		t.Fatalf("Validate() failed: %v", err)
	}

	raw, err := EncodeJSON(env)
	if err != nil {
		t.Fatalf("EncodeJSON() failed: %v", err)
	}

	var decoded SignalEnvelope
	if err := DecodeJSON(raw, &decoded); err != nil {
		t.Fatalf("DecodeJSON() failed: %v", err)
	}
	if decoded.RoomID != env.RoomID || decoded.Type != env.Type {
		t.Fatalf("roundtrip mismatch: got %+v, want %+v", decoded, env)
	}
}

func TestInputEventValidation(t *testing.T) {
	validMove := InputEvent{Kind: InputMouseMove, X: 0.5, Y: 0.75}
	if err := validMove.Validate(); err != nil {
		t.Fatalf("expected valid mouse_move, got %v", err)
	}

	invalidMove := InputEvent{Kind: InputMouseMove, X: 1.5, Y: 0.5}
	if err := invalidMove.Validate(); err == nil {
		t.Fatal("expected error for out-of-range coordinate")
	}

	invalidKey := InputEvent{Kind: InputKeyDown, HIDCode: 0}
	if err := invalidKey.Validate(); err == nil {
		t.Fatal("expected error for zero hid_code")
	}

	release := InputEvent{Kind: InputReleaseAll}
	if err := release.Validate(); err != nil {
		t.Fatalf("expected valid release_all, got %v", err)
	}
}

func TestClipboardChatAndFileValidation(t *testing.T) {
	cb := ClipboardEvent{
		EventID:      "cb_1",
		OriginPeerID: "p_1",
		MIMEType:     "text/plain",
		ByteSize:     4,
		SHA256:       strings.Repeat("a", 64),
		SentAt:       time.Now().UTC(),
	}
	if err := cb.Validate(); err != nil {
		t.Fatalf("valid ClipboardEvent rejected: %v", err)
	}

	msg := ChatMessage{
		MessageID:  "m_1",
		RoomID:     "rm_1",
		SenderID:   "p_1",
		SenderName: "Host",
		Body:       "Hello",
		SentAt:     time.Now().UTC(),
	}
	if err := msg.Validate(); err != nil {
		t.Fatalf("valid ChatMessage rejected: %v", err)
	}

	offer := FileTransferEvent{
		Kind:       FileTransferOffer,
		TransferID: "tr_1",
		FileName:   "logs.zip",
		SizeBytes:  1024,
	}
	if err := offer.Validate(); err != nil {
		t.Fatalf("valid FileTransferEvent rejected: %v", err)
	}
}

func TestNormalizeCursorShape(t *testing.T) {
	for _, name := range CursorShapeNames {
		if got := NormalizeCursorShape(name); got != name {
			t.Fatalf("NormalizeCursorShape(%q) = %q, want unchanged", name, got)
		}
	}
	for _, name := range []string{"", "vertical-text", "Pointer", " text", "url(x)", "evil;url(x)", "cell"} {
		if got := NormalizeCursorShape(name); got != "default" {
			t.Fatalf("NormalizeCursorShape(%q) = %q, want default", name, got)
		}
	}
}

func TestSecureAttentionCarriesNoInputFields(t *testing.T) {
	if err := (InputEvent{Kind: InputSecureAttention}).Validate(); err != nil {
		t.Fatal(err)
	}
	for _, ev := range []InputEvent{
		{Kind: InputSecureAttention, HIDCode: 4},
		{Kind: InputSecureAttention, X: 0.5},
		{Kind: InputSecureAttention, Modifiers: []string{"ctrl"}},
		{Kind: InputSecureAttention, Pressed: true},
		{Kind: InputSecureAttention, Text: "x"},
	} {
		if ev.Validate() == nil {
			t.Fatalf("accepted %+v", ev)
		}
	}
}

func TestStreamPreferencesFastPathAndCapabilitiesRoundTrip(t *testing.T) {
	tr := true
	msg := ControlMessage{
		Kind: "stream_prefs",
		StreamPrefs: &StreamPreferences{
			PreferredCodec:          "av1",
			Chroma444:               &tr,
			ViewerSupportsAV1:       &tr,
			ViewerSupportsChroma444: &tr,
			HostSupportsAV1:         &tr,
			HostSupportsChroma444:   &tr,
			FastPath: &FastPathOffer{
				Enabled:      true,
				Transport:    "tailcat_udp",
				UDPPort:      7446,
				SessionToken: 424242,
				FECEnabled:   true,
			},
		},
	}
	raw, err := EncodeJSON(msg)
	if err != nil {
		t.Fatalf("EncodeJSON: %v", err)
	}
	var got ControlMessage
	if err := DecodeJSON(raw, &got); err != nil {
		t.Fatalf("DecodeJSON: %v", err)
	}
	if got.StreamPrefs == nil || got.StreamPrefs.FastPath == nil {
		t.Fatalf("expected FastPath preserved, got %+v", got.StreamPrefs)
	}
	if got.StreamPrefs.FastPath.Transport != "tailcat_udp" || got.StreamPrefs.FastPath.UDPPort != 7446 || !got.StreamPrefs.FastPath.FECEnabled {
		t.Fatalf("FastPath mismatch: %+v", got.StreamPrefs.FastPath)
	}
	if got.StreamPrefs.Chroma444 == nil || !*got.StreamPrefs.Chroma444 {
		t.Fatalf("expected Chroma444=true, got %+v", got.StreamPrefs.Chroma444)
	}
}
