package capture

import (
	"context"
	"testing"
)

func TestParseAVFoundationAudioDevice(t *testing.T) {
	output := `[AVFoundation indev @ 0x7f8] AVFoundation video devices:
[AVFoundation indev @ 0x7f8] [0] FaceTime HD Camera
[AVFoundation indev @ 0x7f8] AVFoundation audio devices:
[AVFoundation indev @ 0x7f8] [0] Built-in Microphone
[AVFoundation indev @ 0x7f8] [1] BlackHole 2ch
`

	index, name := parseAVFoundationAudioDevice(output)
	if index != "1" || name != "BlackHole 2ch" {
		t.Fatalf("parseAVFoundationAudioDevice = (%q, %q), want (1, BlackHole 2ch)", index, name)
	}

	// No loopback driver installed → no audio source.
	noLoopback := `[AVFoundation indev] AVFoundation audio devices:
[AVFoundation indev] [0] Built-in Microphone
`
	if index, _ := parseAVFoundationAudioDevice(noLoopback); index != "" {
		t.Fatalf("expected no device without a loopback driver, got %q", index)
	}

	if index, _ := parseAVFoundationAudioDevice(""); index != "" {
		t.Fatalf("empty output must not resolve a device, got %q", index)
	}
}

func TestParseDShowAudioDevice(t *testing.T) {
	output := `[dshow @ 0x1] DirectShow video devices
[dshow @ 0x1]  "Integrated Camera"
[dshow @ 0x1] DirectShow audio devices
[dshow @ 0x1]  "Microphone (Realtek)"
[dshow @ 0x1]  "CABLE Output (VB-Audio Virtual Cable)"
`

	if name := parseDShowAudioDevice(output); name != "CABLE Output (VB-Audio Virtual Cable)" {
		t.Fatalf("parseDShowAudioDevice = %q", name)
	}

	noLoopback := `[dshow @ 0x1] DirectShow audio devices
[dshow @ 0x1]  "Microphone (Realtek)"
[dshow @ 0x1]     Alternative name "@device_cm_1234"
`
	if name := parseDShowAudioDevice(noLoopback); name != "" {
		t.Fatalf("a plain microphone must not be treated as loopback, got %q", name)
	}
}

func TestStartPlatformAudioSkipsWhenDisabled(t *testing.T) {
	called := false
	opts := CaptureOptions{
		Audio:        AudioCaptureConfig{Enabled: false},
		OnAudioFrame: func(AudioFrame) { called = true },
	}
	pipeline, exclusion := startPlatformAudio(context.Background(), opts)
	if pipeline != nil || exclusion != nil {
		t.Fatal("audio must stay off when Audio.Enabled is false")
	}

	opts.Audio.Enabled = true
	opts.OnAudioFrame = nil
	pipeline, exclusion = startPlatformAudio(context.Background(), opts)
	if pipeline != nil || exclusion != nil {
		t.Fatal("audio must stay off without an OnAudioFrame sink")
	}
	if called {
		t.Fatal("no frame should have been emitted")
	}
}

func TestAudioPipelineStopIsNilSafe(t *testing.T) {
	var p *audioPipeline
	p.stop() // must not panic
}

func TestParseAVFoundationScreenDevices(t *testing.T) {
	output := `[AVFoundation indev @ 0x7f8] AVFoundation video devices:
[AVFoundation indev @ 0x7f8] [0] FaceTime HD Camera
[AVFoundation indev @ 0x7f8] [1] Capture screen 0
[AVFoundation indev @ 0x7f8] [2] Capture screen 1
[AVFoundation indev @ 0x7f8] AVFoundation audio devices:
[AVFoundation indev @ 0x7f8] [0] Built-in Microphone
[AVFoundation indev @ 0x7f8] [1] BlackHole 2ch
`
	screens := parseAVFoundationScreenDevices(output)
	if len(screens) != 2 || screens[0] != "1" || screens[1] != "2" {
		t.Fatalf("parseAVFoundationScreenDevices = %v, want [1 2]", screens)
	}
}
