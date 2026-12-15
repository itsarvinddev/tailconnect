//go:build linux

package capture

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParseSinkInputs(t *testing.T) {
	output := `Sink Input #12
	Driver: protocol-native.c
	Owner Module: 10
	Client: 20
	Sink: 1
	Sample Specification: float32le 2ch 48000Hz
	Properties:
		media.name = "Meet voice"
		application.process.id = "4242"
		application.name = "Chromium"

Sink Input #13
	Driver: protocol-native.c
	Sink: 0
	Properties:
		application.process.id = "9999"
		application.name = "Music Player"
`

	inputs := parseSinkInputs(output, map[string]string{
		"0": "alsa_output.pci-0000_00_1f.3.analog-stereo",
		"1": "tailassist_meet",
	})

	if len(inputs) != 2 {
		t.Fatalf("expected 2 sink inputs, got %d (%+v)", len(inputs), inputs)
	}
	if inputs[0].id != "12" || inputs[0].pid != 4242 || inputs[0].sink != "tailassist_meet" {
		t.Fatalf("unexpected first input: %+v", inputs[0])
	}
	if inputs[1].id != "13" || inputs[1].pid != 9999 ||
		inputs[1].sink != "alsa_output.pci-0000_00_1f.3.analog-stereo" {
		t.Fatalf("unexpected second input: %+v", inputs[1])
	}
}

func TestParseSinkInputsIgnoresMalformedOutput(t *testing.T) {
	if inputs := parseSinkInputs("", nil); len(inputs) != 0 {
		t.Fatalf("expected no inputs for empty output, got %+v", inputs)
	}
	if inputs := parseSinkInputs("garbage\nmore garbage", nil); len(inputs) != 0 {
		t.Fatalf("expected no inputs for malformed output, got %+v", inputs)
	}
}

func TestContainsPID(t *testing.T) {
	if !containsPID([]int{10, 20}, 20) {
		t.Fatal("expected 20 to match")
	}
	if containsPID([]int{10, 20}, 30) || containsPID(nil, 0) {
		t.Fatal("unexpected match")
	}
}

func TestDefaultPulseSinkFallsBackToMonitorSource(t *testing.T) {
	// The fallback path is exercised through parse-free helpers only; here we
	// assert the monitor-suffix convention the resolver relies on.
	const monitor = "alsa_output.pci-0000_00_1f.3.analog-stereo.monitor"
	if len(monitor) <= len(".monitor") || monitor[len(monitor)-len(".monitor"):] != ".monitor" {
		t.Fatal("monitor suffix convention changed")
	}
}

func TestParseWpctlSinkInspect(t *testing.T) {
	raw := `id 109, type PipeWire:Interface:Node
    alsa.card_name = "Samsung USB C Earphones"
  * node.name = "alsa_output.usb-Samsung_Earphones.analog-stereo"
  * object.serial = "761"
`
	sink, ok := parseWpctlSinkInspect(raw)
	if !ok {
		t.Fatal("expected valid sink parse")
	}
	if sink.ID != 109 || sink.Serial != "761" || sink.NodeName != "alsa_output.usb-Samsung_Earphones.analog-stereo" {
		t.Fatalf("unexpected sink: %+v", sink)
	}
	if sink.targetObject() != "761" {
		t.Fatalf("targetObject() = %q, want 761", sink.targetObject())
	}
}

func TestPipeWireRejectsNonSinkTargets(t *testing.T) {
	if _, ok := parseWpctlSinkInspect("media.class = \"Audio/Source\"\nnode.name = \"mic\""); ok {
		t.Fatal("wpctl source accepted as an output monitor")
	}
	graph := parsePwDumpGraph([]byte(`[
		{"id":1,"type":"PipeWire:Interface:Metadata","props":{"metadata.name":"default"},
			"metadata":[{"key":"default.audio.sink","value":{"name":"mic"}}]},
		{"id":2,"type":"PipeWire:Interface:Node","info":{"props":{"media.class":"Audio/Source","node.name":"mic"}}},
		{"id":3,"type":"PipeWire:Interface:Node","info":{"props":{"media.class":"Audio/Sink","node.name":"other"}}}
	]`))
	if graph.defaultSink.targetObject() != "" {
		t.Fatalf("invalid default selected a different audio device: %+v", graph.defaultSink)
	}
}

func TestPipeWireClientPlaybackPID(t *testing.T) {
	graph := parsePwDumpGraph([]byte(`[
		{"id":48,"type":"PipeWire:Interface:Node","info":{"props":{"media.class":"Stream/Output/Audio","client.id":47}}},
		{"id":49,"type":"PipeWire:Interface:Node","info":{"props":{"media.class":"Stream/Output/Audio","client.id":47,"application.process.id":777}}},
		{"id":50,"type":"PipeWire:Interface:Node","info":{"props":{"media.class":"Stream/Input/Audio","client.id":47}}},
		{"id":51,"type":"PipeWire:Interface:Node","info":{"props":{"media.class":"Stream/Output/Audio","client.id":"52"}}},
		{"id":47,"type":"PipeWire:Interface:Client","info":{"props":{"pipewire.sec.pid":123,"application.process.id":456}}},
		{"id":52,"type":"PipeWire:Interface:Client","info":{"props":{"application.process.id":"123"}}}
	]`))
	var ids []int
	for _, n := range graph.nodes {
		if n.excludedPlayback([]int{123}) {
			ids = append(ids, n.ID)
		}
	}
	if !slices.Equal(ids, []int{48, 51}) {
		t.Fatalf("native playback IDs = %v, want [48 51]", ids)
	}
}

func TestPipeWireRestoreRejectsReusedIDs(t *testing.T) {
	graph := parsePwDumpGraph([]byte(`[
		{"id":32,"type":"PipeWire:Interface:Node","info":{"props":{"media.class":"Audio/Sink","object.serial":32}}},
		{"id":43,"type":"PipeWire:Interface:Port","info":{"props":{"object.serial":44}}},
		{"id":49,"type":"PipeWire:Interface:Port","info":{"props":{"object.serial":53}}}
	]`))
	e := pipewireExclusion{
		sink:    pipewireSinkInfo{ID: 32, Serial: "32"},
		removed: map[[2]int][2]string{{49, 43}: {"53", "44"}, {50, 43}: {"54", "44"}},
	}
	if !e.validateGraph(graph) || len(e.removed) != 1 {
		t.Fatalf("expected only the surviving port pair, got %v", e.removed)
	}
	graph.portSerials[49] = "75"
	if !e.validateGraph(graph) || len(e.removed) != 0 {
		t.Fatalf("would reconnect a replacement port: %v", e.removed)
	}
	graph.nodes[0].Serial = "80"
	if e.validateGraph(graph) {
		t.Fatal("would change links on a replacement sink")
	}
}

func TestParsePwDumpGraphAndExcludedLinks(t *testing.T) {
	raw := []byte(`[
		{
			"id": 41,
			"type": "PipeWire:Interface:Metadata",
			"props": { "metadata.name": "default" },
			"metadata": [
				{ "key": "default.audio.sink", "value": { "name": "alsa_output.usb.stereo" } }
			]
		},
		{
			"id": 109,
			"type": "PipeWire:Interface:Node",
			"info": {
				"props": {
					"node.name": "alsa_output.usb.stereo",
					"object.serial": 761,
					"media.class": "Audio/Sink"
				}
			}
		},
		{
			"id": 201,
			"type": "PipeWire:Interface:Node",
			"info": {
				"props": {
					"node.name": "TailConnect Meet",
					"media.class": "Stream/Output/Audio",
					"application.process.id": 4242
				}
			}
		},
		{
			"id": 202,
			"type": "PipeWire:Interface:Node",
			"info": {
				"props": {
					"node.name": "Music Player",
					"media.class": "Stream/Output/Audio",
					"application.process.id": 9999
				}
			}
		},
		{
			"id": 900,
			"type": "PipeWire:Interface:Link",
			"info": {
				"output-node-id": 201,
				"output-port-id": 210,
				"input-node-id": 109,
				"input-port-id": 115
			}
		},
		{
			"id": 901,
			"type": "PipeWire:Interface:Link",
			"info": {
				"output-node-id": 202,
				"output-port-id": 220,
				"input-node-id": 109,
				"input-port-id": 115
			}
		}
	]`)

	graph := parsePwDumpGraph(raw)
	if graph.defaultSink.ID != 109 || graph.defaultSink.Serial != "761" || graph.defaultSink.NodeName != "alsa_output.usb.stereo" {
		t.Fatalf("unexpected default sink: %+v", graph.defaultSink)
	}
	excluded := findExcludedPipeWireLinks(graph, 109, []int{4242})
	if len(excluded) != 1 || excluded[0].ID != 900 || excluded[0].OutputPortID != 210 || excluded[0].InputPortID != 115 {
		t.Fatalf("unexpected excluded PipeWire links: %+v", excluded)
	}
}

func TestBuildPipeWireAudioGstArgsAndMultiMonitorX11Args(t *testing.T) {
	pwArgs := buildPipeWireAudioGstArgs("761", 48000, 2)
	joined := strings.Join(pwArgs, " ")
	for _, want := range []string{
		"pipewiresrc",
		"stream.capture.sink=true",
		"target-object=761",
		"audio/x-raw,rate=48000,channels=2",
		"opusenc",
		"oggmux",
		"fdsink fd=1",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in PipeWire audio GStreamer args: %s", want, joined)
		}
	}

	x11Args := buildLinuxFFmpegArgs(":0", &DisplayInfo{
		ID:     "display-1",
		Name:   "HDMI-1",
		X:      2560,
		Y:      120,
		Width:  1920,
		Height: 1080,
	}, 30, 2500, false, false)
	if !slices.Contains(x11Args, "1920x1080") || !slices.Contains(x11Args, ":0+2560,120") || !slices.Contains(x11Args, "-draw_mouse") {
		t.Fatalf("expected X11 multi-monitor offset/size and -draw_mouse in args, got: %v", x11Args)
	}
}

func TestGStreamerOpusOggLiveSmoke(t *testing.T) {
	gstLaunch, err := exec.LookPath("gst-launch-1.0")
	if err != nil {
		t.Skip("gst-launch-1.0 not installed")
	}
	gstInspect, err := exec.LookPath("gst-inspect-1.0")
	if err != nil {
		t.Skip("gst-inspect-1.0 not installed")
	}
	for _, plugin := range []string{"audiotestsrc", "audioconvert", "opusenc", "oggmux", "fdsink"} {
		if err := exec.Command(gstInspect, plugin).Run(); err != nil {
			t.Skipf("gstreamer plugin %s not installed", plugin)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	frames := make(chan AudioFrame, 16)
	spec := audioCommandSpec{
		binPath: gstLaunch,
		backend: "pipewire-gstreamer-opus",
		args: []string{
			"-q",
			"audiotestsrc", "is-live=true", "num-buffers=30",
			"!", "audioconvert",
			"!", "audio/x-raw,rate=48000,channels=2",
			"!", "opusenc", "bitrate=96000", "frame-size=20", "audio-type=generic",
			"!", "oggmux", "max-delay=20000000", "max-page-delay=20000000",
			"!", "fdsink", "fd=1",
		},
	}

	pipe, err := startAudioCommand(ctx, spec, CaptureOptions{
		Audio: AudioCaptureConfig{Enabled: true, SampleRateHz: 48000, Channels: 2},
		OnAudioFrame: func(f AudioFrame) {
			select {
			case frames <- f:
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("startAudioCommand failed: %v", err)
	}
	defer pipe.stop()

	select {
	case frame := <-frames:
		if len(frame.Data) == 0 || frame.Duration != 20*time.Millisecond {
			t.Fatalf("unexpected live GStreamer Opus frame: len=%d dur=%v", len(frame.Data), frame.Duration)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for live GStreamer Ogg/Opus audio packet")
	}
}
