//go:build linux

package capture

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	pactlTimeout    = 2 * time.Second
	meetSinkName    = "tailassist_meet"
	meetSinkModule  = "module-null-sink"
	meetSinkDescKey = "device.description=TailAssist Meet (excluded from capture)"
)

// platformAudioInput resolves a PulseAudio/PipeWire monitor source that carries
// system audio, applying per-process self-exclusion first when requested.
func platformAudioInput(ctx context.Context, cfg AudioCaptureConfig) (args []string, source string, exclusion audioExclusion, ok bool) {
	pactl, err := exec.LookPath("pactl")
	if err != nil {
		return nil, "", nil, false
	}

	sink := defaultPulseSink(ctx, pactl)
	if sink == "" {
		return nil, "", nil, false
	}

	if cfg.ExcludeSelfAudio || len(cfg.ExcludeProcessIDs) > 0 {
		exclusion = applyPulseSelfExclusion(ctx, pactl, NormalizedExcludedPIDs(cfg))
	}

	monitor := sink + ".monitor"
	return []string{"-f", "pulse", "-i", monitor}, monitor, exclusion, true
}

// pulseExclusion tracks the null sink and moved sink-inputs created so
// TailAssist's own playback never echoes back into desktop audio capture.
type pulseExclusion struct {
	pactl    string
	moduleID string
	sink     string
	moved    map[string]string // sink-input id -> previous sink name
	pids     []int
}

// applyPulseSelfExclusion creates a dedicated null sink and moves every
// sink-input owned by the excluded PIDs onto it, so the default sink's monitor
// no longer contains TailAssist's own Meet playback.
func applyPulseSelfExclusion(ctx context.Context, pactl string, pids []int) *pulseExclusion {
	if len(pids) == 0 {
		return nil
	}
	e := &pulseExclusion{pactl: pactl, moved: map[string]string{}, pids: pids}
	e.sink = defaultPulseSink(ctx, pactl)
	if e.sink == "" {
		return nil
	}

	// Clean up a module leaked by a previous crash before creating a new one.
	for _, id := range listMeetSinkModules(ctx, pactl) {
		runPactl(ctx, pactl, "unload-module", id)
	}

	out, err := runPactl(ctx, pactl, "load-module", meetSinkModule, "sink_name="+meetSinkName, "sink_properties="+meetSinkDescKey)
	if err != nil {
		return nil
	}
	e.moduleID = strings.TrimSpace(out)
	if e.moduleID == "" {
		return nil
	}

	e.reapply(ctx)
	return e
}

// reapply moves any newly created sink-inputs of the excluded processes onto
// the null sink. Meet playback that starts after capture begins is picked up by
// the periodic call from the capture loop.
func (e *pulseExclusion) reapply(ctx context.Context) {
	if e == nil || e.moduleID == "" {
		return
	}
	for _, input := range listSinkInputs(ctx, e.pactl) {
		if !containsPID(e.pids, input.pid) {
			continue
		}
		if input.sink == meetSinkName {
			continue
		}
		if _, done := e.moved[input.id]; done {
			continue
		}
		if _, err := runPactl(ctx, e.pactl, "move-sink-input", input.id, meetSinkName); err == nil {
			e.moved[input.id] = input.sink
		}
	}
}

// restore puts moved sink-inputs back and unloads the null sink.
func (e *pulseExclusion) restore(ctx context.Context) {
	if e == nil {
		return
	}
	for id, previous := range e.moved {
		if previous != "" {
			runPactl(ctx, e.pactl, "move-sink-input", id, previous)
		}
	}
	e.moved = map[string]string{}
	if e.moduleID != "" {
		runPactl(ctx, e.pactl, "unload-module", e.moduleID)
		e.moduleID = ""
	}
}

type pulseSinkInput struct {
	id   string
	pid  int
	sink string
}

func defaultPulseSink(ctx context.Context, pactl string) string {
	if out, err := runPactl(ctx, pactl, "get-default-sink"); err == nil {
		if sink := strings.TrimSpace(out); sink != "" {
			return sink
		}
	}
	// Fall back to the first monitor source when no default sink is reported.
	out, err := runPactl(ctx, pactl, "list", "short", "sources")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := fields[1]
		if strings.HasSuffix(name, ".monitor") {
			return strings.TrimSuffix(name, ".monitor")
		}
	}
	return ""
}

func listMeetSinkModules(ctx context.Context, pactl string) []string {
	out, err := runPactl(ctx, pactl, "list", "short", "modules")
	if err != nil {
		return nil
	}
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, meetSinkModule) || !strings.Contains(line, "sink_name="+meetSinkName) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) > 0 {
			ids = append(ids, fields[0])
		}
	}
	return ids
}

func listSinkInputs(ctx context.Context, pactl string) []pulseSinkInput {
	out, err := runPactl(ctx, pactl, "list", "sink-inputs")
	if err != nil {
		return nil
	}

	sinks := map[string]string{}
	if short, sErr := runPactl(ctx, pactl, "list", "short", "sinks"); sErr == nil {
		for _, line := range strings.Split(short, "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				sinks[fields[0]] = fields[1]
			}
		}
	}
	return parseSinkInputs(out, sinks)
}

// parseSinkInputs extracts (id, owning PID, sink name) triples from
// `pactl list sink-inputs` output.
func parseSinkInputs(output string, sinks map[string]string) []pulseSinkInput {
	var inputs []pulseSinkInput
	var current *pulseSinkInput
	flush := func() {
		if current != nil && current.id != "" {
			inputs = append(inputs, *current)
		}
		current = nil
	}

	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Sink Input #") {
			flush()
			current = &pulseSinkInput{id: strings.TrimPrefix(trimmed, "Sink Input #")}
			continue
		}
		if current == nil {
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, "Sink: "):
			index := strings.TrimSpace(strings.TrimPrefix(trimmed, "Sink: "))
			current.sink = sinks[index]
			if current.sink == "" {
				current.sink = index
			}
		case strings.HasPrefix(trimmed, "application.process.id"):
			value := trimmed[strings.Index(trimmed, "=")+1:]
			value = strings.Trim(strings.TrimSpace(value), `"`)
			if pid, convErr := strconv.Atoi(value); convErr == nil {
				current.pid = pid
			}
		}
	}
	flush()
	return inputs
}

func containsPID(pids []int, pid int) bool {
	if pid == 0 {
		return false
	}
	for _, candidate := range pids {
		if candidate == pid {
			return true
		}
	}
	return false
}

func runPactl(ctx context.Context, pactl string, args ...string) (string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, pactlTimeout)
	defer cancel()
	out, err := exec.CommandContext(cmdCtx, pactl, args...).Output()
	return string(out), err
}
