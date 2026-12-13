package capture

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"testing"
	"testing/synctest"
	"time"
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

	modern := `[dshow @ 0x1] "Loopback camera" (video)
[dshow @ 0x1] "Microphone (Loopback)" (audio)
[dshow @ 0x1] Alternative name "virtual-audio-capturer" (audio)
[dshow @ 0x1] "Stereo Mix (Realtek)" (audio)`
	if name := parseDShowAudioDevice(modern); name != "Stereo Mix (Realtek)" {
		t.Fatalf("modern device list selected %q", name)
	}
}

func TestFFmpegAudioPageDuration(t *testing.T) {
	spec := ffmpegAudioSpec("ffmpeg", nil, AudioCaptureConfig{}, "", "")
	for flag, value := range map[string]string{"-frame_duration": "20", "-page_duration": "20000"} {
		i := slices.Index(spec.args, flag)
		if i < 0 || i+1 >= len(spec.args) || spec.args[i+1] != value {
			t.Fatalf("expected one 20ms Opus packet per page, got %v", spec.args)
		}
	}
}

func TestAudioPCMProducerCleanup(t *testing.T) {
	if os.Getenv("TAILASSIST_AUDIO_PIPE_HELPER") == "1" {
		time.Sleep(20 * time.Second)
		return
	}
	for _, mode := range []string{"missing-encoder", "missing-producer", "cancel", "early-exit"} {
		t.Run(mode, func(t *testing.T) {
			var producer *exec.Cmd
			spec := audioCommandSpec{
				binPath: os.Args[0],
				args:    []string{"-test.run=^$"},
				pcmSource: func(ctx context.Context) *exec.Cmd {
					exe := os.Args[0]
					if mode == "missing-producer" {
						exe = t.TempDir() + "/missing"
					}
					producer = exec.CommandContext(ctx, exe, "-test.run=^TestAudioPCMProducerCleanup$")
					producer.Env = append(os.Environ(), "TAILASSIST_AUDIO_PIPE_HELPER=1")
					return producer
				},
			}
			if mode == "missing-encoder" {
				spec.binPath = t.TempDir() + "/missing"
			}
			pipeline, err := startAudioCommand(t.Context(), spec, CaptureOptions{})
			if mode == "missing-encoder" || mode == "missing-producer" {
				if err == nil || pipeline != nil {
					t.Fatal("unexpected success with a missing child")
				}
				if producer.Process != nil {
					t.Fatal("loopback started without a working encoder")
				}
				return
			} else {
				if err != nil {
					t.Fatal(err)
				}
				defer pipeline.stop()
				if mode == "cancel" {
					pipeline.cancel()
				}
				select {
				case <-pipeline.done:
				case <-time.After(5 * time.Second):
					t.Fatal("audio pipeline did not stop")
				}
			}
			if producer == nil || producer.ProcessState == nil {
				t.Fatal("PCM producer was not reaped")
			}
		})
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

type testAudioExclusion struct{ refreshed, restored int }

func (e *testAudioExclusion) reapply(context.Context) { e.refreshed++ }
func (e *testAudioExclusion) restore(context.Context) { e.restored++ }

func TestAudioPipelineLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p := &audioPipeline{done: make(chan struct{})}
		p.cancel = func() { close(p.done) }
		go p.runUntilStopped(ctx, nil)
		synctest.Wait()
		select {
		case <-p.done:
			t.Fatal("audio without exclusion stopped after startup")
		default:
		}
		cancel()
		synctest.Wait()
		select {
		case <-p.done:
		default:
			t.Fatal("capture cancellation did not stop audio")
		}
	})
	synctest.Test(t, func(t *testing.T) {
		p := &audioPipeline{done: make(chan struct{}), cancel: func() {}}
		exclusion := &testAudioExclusion{}
		go p.runUntilStopped(t.Context(), exclusion)
		time.Sleep(2100 * time.Millisecond)
		close(p.done)
		synctest.Wait()
		if exclusion.refreshed != 1 || exclusion.restored != 1 {
			t.Fatalf("exclusion lifetime after encoder exit: %+v", exclusion)
		}
	})
}
