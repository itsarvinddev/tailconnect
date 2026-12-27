package capture

import (
	"fmt"
	"strings"
)

type linuxAudioMethod int

const (
	linuxAudioNone linuxAudioMethod = iota
	linuxAudioPipeWireGst
	linuxAudioPulseFFmpeg
	linuxAudioPulseGst
)

type linuxAudioProbeState struct {
	pwGstOK          bool
	pwSinkTarget     string
	pulseGstOK       bool
	ffmpegOK         bool
	pulseSinkName    string
	pulseSocketOK    bool
	pipewireSocketOK bool
}

type linuxAudioPlan struct {
	method  linuxAudioMethod
	backend string
	target  string
}

func selectLinuxAudioPlan(st linuxAudioProbeState) linuxAudioPlan {
	if st.pwGstOK && strings.TrimSpace(st.pwSinkTarget) != "" {
		return linuxAudioPlan{
			method:  linuxAudioPipeWireGst,
			backend: "pipewire-gstreamer-opus",
			target:  strings.TrimSpace(st.pwSinkTarget),
		}
	}
	if sink := strings.TrimSpace(st.pulseSinkName); sink != "" {
		monitor := sink + ".monitor"
		if st.ffmpegOK {
			return linuxAudioPlan{
				method:  linuxAudioPulseFFmpeg,
				backend: "pulseaudio-ffmpeg-opus",
				target:  monitor,
			}
		}
		if st.pulseGstOK {
			return linuxAudioPlan{
				method:  linuxAudioPulseGst,
				backend: "pulseaudio-gstreamer-opus",
				target:  monitor,
			}
		}
	}
	// When pactl, wpctl, and pw-dump are absent, prefer the PulseAudio/pipewire-pulse socket with @DEFAULT_MONITOR@ so Ubuntu 22.04/Zorin 17 PulseAudio hosts do not capture silence from video-only PipeWire.
	if st.pulseSocketOK {
		if st.pulseGstOK {
			return linuxAudioPlan{
				method:  linuxAudioPulseGst,
				backend: "pulseaudio-gstreamer-opus",
				target:  "@DEFAULT_MONITOR@",
			}
		}
		if st.ffmpegOK {
			return linuxAudioPlan{
				method:  linuxAudioPulseFFmpeg,
				backend: "pulseaudio-ffmpeg-opus",
				target:  "@DEFAULT_MONITOR@",
			}
		}
	}
	if st.pipewireSocketOK && st.pwGstOK {
		return linuxAudioPlan{
			method:  linuxAudioPipeWireGst,
			backend: "pipewire-gstreamer-opus",
			target:  "",
		}
	}
	return linuxAudioPlan{
		method:  linuxAudioNone,
		backend: "pipewire-or-pulseaudio",
	}
}

func buildPipeWireAudioGstArgsWithProp(targetObject string, supportsTargetObject bool, sampleRate, channels int) []string {
	if sampleRate <= 0 {
		sampleRate = defaultAudioSampleRateHz
	}
	if channels <= 0 {
		channels = defaultAudioChannels
	}
	args := []string{
		"-q",
		"pipewiresrc",
		"do-timestamp=true",
		"stream-properties=props,stream.capture.sink=true,node.name=tailconnect-audio-capture",
	}
	if target := strings.TrimSpace(targetObject); target != "" {
		// PipeWire 0.3.4x (Ubuntu 22.04 / Zorin OS 17) exposes path instead of target-object on pipewiresrc.
		if supportsTargetObject {
			args = append(args, "target-object="+target)
		} else {
			args = append(args, "path="+target)
		}
	}
	return appendOpusOggGstSink(args, sampleRate, channels)
}

func buildPulseAudioGstArgs(device string, sampleRate, channels int) []string {
	if sampleRate <= 0 {
		sampleRate = defaultAudioSampleRateHz
	}
	if channels <= 0 {
		channels = defaultAudioChannels
	}
	args := []string{
		"-q",
		"pulsesrc",
		"do-timestamp=true",
	}
	if dev := strings.TrimSpace(device); dev != "" {
		args = append(args, "device="+dev)
	}
	return appendOpusOggGstSink(args, sampleRate, channels)
}

func appendOpusOggGstSink(args []string, sampleRate, channels int) []string {
	pageDelayNs := opusFrameDuration.Nanoseconds()
	return append(args,
		"!", "audioconvert",
		"!", "audioresample",
		"!", fmt.Sprintf("audio/x-raw,rate=%d,channels=%d", sampleRate, channels),
		"!", "opusenc",
		fmt.Sprintf("bitrate=%d", audioBitrateKbps*1000),
		fmt.Sprintf("frame-size=%d", opusFrameDuration.Milliseconds()),
		"audio-type=generic",
		"!", "oggmux",
		fmt.Sprintf("max-delay=%d", pageDelayNs),
		fmt.Sprintf("max-page-delay=%d", pageDelayNs),
		"!", "fdsink", "fd=1",
	)
}
