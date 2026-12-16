//go:build windows

package capture

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

func TestWindowsLoopbackSpec(t *testing.T) {
	for _, test := range []struct {
		name string
		cfg  AudioCaptureConfig
		pid  int
	}{
		{"full", AudioCaptureConfig{}, 0},
		{"self", AudioCaptureConfig{ExcludeSelfAudio: true, ExcludeProcessIDs: []int{os.Getpid()}}, os.Getpid()},
		{"other", AudioCaptureConfig{ExcludeProcessIDs: []int{1234, 1234}}, 1234},
	} {
		t.Run(test.name, func(t *testing.T) {
			spec, ok := windowsLoopbackSpec("ffmpeg.exe", "capture.exe", test.cfg)
			if !ok || spec.backend != winLoopbackBackend || spec.pcmSource == nil {
				t.Fatalf("no render loopback source: %+v", spec)
			}
			source := spec.pcmSource(t.Context())
			want := []string{"capture.exe", "--audio-loopback", strconv.Itoa(test.pid)}
			if !slices.Equal(source.Args, want) || source.SysProcAttr == nil || !source.SysProcAttr.HideWindow {
				t.Fatalf("invalid loopback command %v", source.Args)
			}
			for flag, value := range map[string]string{"-f": "s16le", "-ar": "48000", "-ac": "2", "-i": "pipe:0"} {
				i := slices.Index(spec.args, flag)
				if i < 0 || i+1 >= len(spec.args) || spec.args[i+1] != value {
					t.Fatalf("invalid PCM input %v", spec.args)
				}
			}

			native, ok := windowsNativeOpusSpec("capture.exe", test.cfg)
			wantArgs := []string{"--audio-opus", strconv.Itoa(test.pid), strconv.Itoa(audioBitrateKbps)}
			if !ok || native.backend != winNativeOpusBackend || native.binPath != "capture.exe" ||
				native.pcmSource != nil || !slices.Equal(native.args, wantArgs) ||
				native.sysProcAttr == nil || !native.sysProcAttr.HideWindow {
				t.Fatalf("invalid native Opus command %+v", native)
			}
		})
	}
	bad := AudioCaptureConfig{ExcludeProcessIDs: []int{11, 22}}
	if _, ok := windowsLoopbackSpec("ffmpeg.exe", "capture.exe", bad); ok {
		t.Fatal("must not silently drop exclusions for independent process trees")
	}
	if _, ok := windowsNativeOpusSpec("capture.exe", bad); ok {
		t.Fatal("native Opus must not silently drop exclusions for independent process trees")
	}
}

// Runs the helper's device-free Opus encoder (TAILASSIST_WIN_CAPTURE_SMOKE
// and TAILASSIST_WIN_CAPTURE_BIN as for TestWindowsSyntheticCapture) and
// checks the stream the Go audio pipeline would parse.
func TestWindowsNativeOpusSelfTest(t *testing.T) {
	if os.Getenv("TAILASSIST_WIN_CAPTURE_SMOKE") == "" {
		t.Skip("set TAILASSIST_WIN_CAPTURE_SMOKE and TAILASSIST_WIN_CAPTURE_BIN")
	}
	helper := os.Getenv("TAILASSIST_WIN_CAPTURE_BIN")
	if !filepath.IsAbs(helper) {
		t.Fatal("set TAILASSIST_WIN_CAPTURE_BIN to the absolute helper path")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var stdout bytes.Buffer
	cmd := exec.CommandContext(ctx, helper, "--self-test-opus")
	cmd.Stdout, cmd.Stderr = &stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("--self-test-opus: %v", err)
	}
	packets, err := checkNativeOpusStream(stdout.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	// One second of 20 ms frames.
	if packets != 50 {
		t.Fatalf("%d audio packets, want 50", packets)
	}
	t.Logf("libopus self-test: %d bytes, %d packets", stdout.Len(), packets)
}
