package capture

import (
	"slices"
	"testing"
)

func TestSelectLinuxAudioPlan(t *testing.T) {
	t.Run("pipewire_verified_sink_preferred", func(t *testing.T) {
		p := selectLinuxAudioPlan(linuxAudioProbeState{
			pwGstOK:       true,
			pwSinkTarget:  "761",
			pulseGstOK:    true,
			ffmpegOK:      true,
			pulseSinkName: "alsa_output.stereo",
			pulseSocketOK: true,
		})
		if p.method != linuxAudioPipeWireGst || p.backend != "pipewire-gstreamer-opus" || p.target != "761" {
			t.Fatalf("unexpected plan: %+v", p)
		}
	})

	t.Run("pulse_without_ffmpeg_uses_pulsesrc", func(t *testing.T) {
		p := selectLinuxAudioPlan(linuxAudioProbeState{
			pulseGstOK:    true,
			ffmpegOK:      false,
			pulseSinkName: "alsa_output.pci.analog-stereo",
			pulseSocketOK: true,
		})
		if p.method != linuxAudioPulseGst || p.backend != "pulseaudio-gstreamer-opus" || p.target != "alsa_output.pci.analog-stereo.monitor" {
			t.Fatalf("unexpected plan: %+v", p)
		}
	})

	t.Run("no_pactl_or_pw_tools_uses_default_monitor_over_pulse_socket", func(t *testing.T) {
		p := selectLinuxAudioPlan(linuxAudioProbeState{
			pwGstOK:          true,
			pulseGstOK:       true,
			pulseSocketOK:    true,
			pipewireSocketOK: true,
		})
		if p.method != linuxAudioPulseGst || p.target != "@DEFAULT_MONITOR@" {
			t.Fatalf("expected pulsesrc @DEFAULT_MONITOR@ fallback, got %+v", p)
		}

		pFF := selectLinuxAudioPlan(linuxAudioProbeState{
			ffmpegOK:      true,
			pulseSocketOK: true,
		})
		if pFF.method != linuxAudioPulseFFmpeg || pFF.target != "@DEFAULT_MONITOR@" {
			t.Fatalf("expected ffmpeg @DEFAULT_MONITOR@ fallback, got %+v", pFF)
		}
	})

	t.Run("pure_pipewire_without_tools_or_pulse_socket_uses_default_sink_capture", func(t *testing.T) {
		p := selectLinuxAudioPlan(linuxAudioProbeState{
			pwGstOK:          true,
			pipewireSocketOK: true,
		})
		if p.method != linuxAudioPipeWireGst || p.target != "" {
			t.Fatalf("expected targetless pipewiresrc fallback, got %+v", p)
		}
	})

	t.Run("nothing_available_reports_unavailable", func(t *testing.T) {
		p := selectLinuxAudioPlan(linuxAudioProbeState{})
		if p.method != linuxAudioNone || p.backend != "pipewire-or-pulseaudio" {
			t.Fatalf("expected unavailable plan, got %+v", p)
		}
	})
}

func TestBuildPipeWireAudioGstArgsLegacyPathFallback(t *testing.T) {
	modern := buildPipeWireAudioGstArgsWithProp("761", true, 48000, 2)
	if !slices.Contains(modern, "target-object=761") {
		t.Fatalf("modern pipewiresrc missing target-object: %v", modern)
	}
	legacy := buildPipeWireAudioGstArgsWithProp("761", false, 48000, 2)
	if !slices.Contains(legacy, "path=761") || slices.Contains(legacy, "target-object=761") {
		t.Fatalf("legacy pipewiresrc should use path=: %v", legacy)
	}
	auto := buildPipeWireAudioGstArgsWithProp("", true, 48000, 2)
	for _, a := range auto {
		if a == "target-object=" || a == "path=" {
			t.Fatalf("targetless pipewiresrc should omit target property: %v", auto)
		}
	}
}

func TestBuildPulseAudioGstArgs(t *testing.T) {
	args := buildPulseAudioGstArgs("@DEFAULT_MONITOR@", 48000, 2)
	for _, want := range []string{"pulsesrc", "device=@DEFAULT_MONITOR@", "opusenc", "oggmux", "fdsink"} {
		if !slices.Contains(args, want) {
			t.Fatalf("pulsesrc args missing %q: %v", want, args)
		}
	}
}
