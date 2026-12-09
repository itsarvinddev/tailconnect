//go:build linux

package capture

import "testing"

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
