//go:build windows

package capture

import (
	"os"
	"slices"
	"strconv"
	"testing"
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
		})
	}
	if _, ok := windowsLoopbackSpec("ffmpeg.exe", "capture.exe", AudioCaptureConfig{ExcludeProcessIDs: []int{11, 22}}); ok {
		t.Fatal("must not silently drop exclusions for independent process trees")
	}
}
