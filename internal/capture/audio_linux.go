//go:build linux

package capture

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	pactlTimeout    = 2 * time.Second
	meetSinkName    = "tailassist_meet"
	meetSinkModule  = "module-null-sink"
	meetSinkDescKey = "device.description=TailConnect Meet (excluded from capture)"
)

var (
	pwAudioToolsOnce sync.Once
	pwAudioToolsOK   bool
	pwAudioGstPath   string
)

// pipewireAudioGstReady reports whether gst-launch-1.0 and the PipeWire + Opus
// + Ogg GStreamer elements required for native PipeWire desktop audio capture
// are installed.
func pipewireAudioGstReady() (string, bool) {
	pwAudioToolsOnce.Do(func() {
		gstLaunch, err := exec.LookPath("gst-launch-1.0")
		if err != nil {
			return
		}
		gstInspect, err := exec.LookPath("gst-inspect-1.0")
		if err != nil {
			return
		}
		for _, plugin := range []string{"pipewiresrc", "audioconvert", "audioresample", "opusenc", "oggmux", "fdsink"} {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			checkErr := exec.CommandContext(ctx, gstInspect, plugin).Run()
			cancel()
			if checkErr != nil {
				return
			}
		}
		pwAudioGstPath = gstLaunch
		pwAudioToolsOK = true
	})
	return pwAudioGstPath, pwAudioToolsOK
}

// pipewireSinkInfo identifies the active default PipeWire audio sink.
type pipewireSinkInfo struct {
	ID       int
	NodeName string
	Serial   string
}

func (s pipewireSinkInfo) targetObject() string {
	if s.Serial != "" {
		return s.Serial
	}
	return s.NodeName
}

// probePlatformAudio reports which Linux desktop audio loopback backend is
// ready on this host without side effects.
func probePlatformAudio(ctx context.Context) (backend string, ready bool) {
	if _, ok := pipewireAudioGstReady(); ok {
		if sink, found := resolvePipeWireDefaultSink(ctx); found && sink.targetObject() != "" {
			return "pipewire-gstreamer-opus", true
		}
	}
	if pactl, err := exec.LookPath("pactl"); err == nil {
		if _, ffErr := exec.LookPath("ffmpeg"); ffErr == nil {
			if sink := defaultPulseSink(ctx, pactl); sink != "" {
				return "pulseaudio-ffmpeg-opus", true
			}
		}
	}
	return "pipewire-or-pulseaudio", false
}

// platformAudioSpec resolves a Linux desktop audio loopback capture command
// (preferring native PipeWire + GStreamer Opus so hosts without pulseaudio-utils
// work out of the box, and falling back to PulseAudio + ffmpeg), applying
// per-process self-exclusion first when requested.
func platformAudioSpec(ctx context.Context, cfg AudioCaptureConfig) (audioCommandSpec, audioExclusion, bool) {
	// 1. Native PipeWire + GStreamer Opus path (works even when pactl is not installed).
	if gstPath, ok := pipewireAudioGstReady(); ok {
		if sink, found := resolvePipeWireDefaultSink(ctx); found && sink.targetObject() != "" {
			var exclusion audioExclusion
			if cfg.ExcludeSelfAudio || len(cfg.ExcludeProcessIDs) > 0 {
				pids := NormalizedExcludedPIDs(cfg)
				if pactl, pErr := exec.LookPath("pactl"); pErr == nil {
					exclusion = applyPulseSelfExclusion(ctx, pactl, pids)
				} else if pwDump, dErr := exec.LookPath("pw-dump"); dErr == nil {
					if pwLink, lErr := exec.LookPath("pw-link"); lErr == nil && sink.ID > 0 {
						exclusion = applyPipeWireSelfExclusion(ctx, pwDump, pwLink, sink, pids)
					}
				}
			}
			args := buildPipeWireAudioGstArgs(sink.targetObject(), cfg.SampleRateHz, cfg.Channels)
			return audioCommandSpec{
				binPath: gstPath,
				args:    args,
				backend: "pipewire-gstreamer-opus",
				source:  sink.NodeName,
			}, exclusion, true
		}
	}

	// 2. PulseAudio / pipewire-pulse fallback via pactl + ffmpeg.
	pactl, err := exec.LookPath("pactl")
	if err != nil {
		return audioCommandSpec{}, nil, false
	}
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		return audioCommandSpec{}, nil, false
	}

	sink := defaultPulseSink(ctx, pactl)
	if sink == "" {
		return audioCommandSpec{}, nil, false
	}

	var exclusion audioExclusion
	if cfg.ExcludeSelfAudio || len(cfg.ExcludeProcessIDs) > 0 {
		exclusion = applyPulseSelfExclusion(ctx, pactl, NormalizedExcludedPIDs(cfg))
	}

	monitor := sink + ".monitor"
	spec := ffmpegAudioSpec(ffmpegPath, []string{"-f", "pulse", "-i", monitor}, cfg, "pulseaudio-ffmpeg-opus", monitor)
	return spec, exclusion, true
}

// buildPipeWireAudioGstArgs constructs the gst-launch-1.0 pipeline that taps
// the PipeWire sink monitor (`stream.capture.sink=true`), encodes 20ms Opus
// frames, and muxes low-latency Ogg pages to stdout (fd=1).
func buildPipeWireAudioGstArgs(targetObject string, sampleRate, channels int) []string {
	if sampleRate <= 0 {
		sampleRate = 48000
	}
	if channels <= 0 {
		channels = 2
	}
	args := []string{
		"-q",
		"pipewiresrc",
		"do-timestamp=true",
		"stream-properties=props,stream.capture.sink=true,node.name=tailassist-audio-capture",
	}
	if strings.TrimSpace(targetObject) != "" {
		args = append(args, "target-object="+strings.TrimSpace(targetObject))
	}
	args = append(args,
		"!", "audioconvert",
		"!", "audioresample",
		"!", fmt.Sprintf("audio/x-raw,rate=%d,channels=%d", sampleRate, channels),
		"!", "opusenc",
		fmt.Sprintf("bitrate=%d", audioBitrateKbps*1000),
		"frame-size=20",
		"audio-type=generic",
		"!", "oggmux",
		"max-delay=20000000",
		"max-page-delay=20000000",
		"!", "fdsink", "fd=1",
	)
	return args
}

// resolvePipeWireDefaultSink discovers the active PipeWire output sink via
// WirePlumber (`wpctl inspect @DEFAULT_AUDIO_SINK@`) or `pw-dump` JSON.
func resolvePipeWireDefaultSink(ctx context.Context) (pipewireSinkInfo, bool) {
	if wpctl, err := exec.LookPath("wpctl"); err == nil {
		if out, runErr := runCmdTimeout(ctx, wpctl, "inspect", "@DEFAULT_AUDIO_SINK@"); runErr == nil {
			if sink, ok := parseWpctlSinkInspect(out); ok {
				return sink, true
			}
		}
	}
	if pwDump, err := exec.LookPath("pw-dump"); err == nil {
		if graph, ok := readPipeWireGraph(ctx, pwDump); ok && graph.defaultSink.targetObject() != "" {
			return graph.defaultSink, true
		}
	}
	return pipewireSinkInfo{}, false
}

// parseWpctlSinkInspect parses `wpctl inspect @DEFAULT_AUDIO_SINK@` stdout for
// node ID, node.name, and object.serial.
func parseWpctlSinkInspect(output string) (pipewireSinkInfo, bool) {
	var sink pipewireSinkInfo
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		trimmed = strings.TrimPrefix(trimmed, "*")
		trimmed = strings.TrimSpace(trimmed)
		if strings.HasPrefix(trimmed, "id ") && strings.Contains(trimmed, "PipeWire:Interface:Node") {
			rest := strings.TrimPrefix(trimmed, "id ")
			idPart, _, _ := strings.Cut(rest, ",")
			if id, err := strconv.Atoi(strings.TrimSpace(idPart)); err == nil {
				sink.ID = id
			}
			continue
		}
		if key, val, ok := strings.Cut(trimmed, "="); ok {
			key = strings.TrimSpace(key)
			val = strings.Trim(strings.TrimSpace(val), `"`)
			switch key {
			case "media.class":
				if val != "Audio/Sink" {
					return pipewireSinkInfo{}, false
				}
			case "node.name":
				sink.NodeName = val
			case "object.serial":
				sink.Serial = val
			}
		}
	}
	if sink.NodeName == "" && sink.Serial == "" {
		return pipewireSinkInfo{}, false
	}
	return sink, true
}

type pwDumpNode struct {
	ID         int
	NodeName   string
	Serial     string
	MediaClass string
	PID        int
}

func (n pwDumpNode) excludedPlayback(pids []int) bool {
	return n.MediaClass == "Stream/Output/Audio" && containsPID(pids, n.PID)
}

type pwDumpLink struct {
	ID           int
	OutputNodeID int
	OutputPortID int
	InputNodeID  int
	InputPortID  int
}

type pwDumpGraph struct {
	defaultSink pipewireSinkInfo
	nodes       []pwDumpNode
	links       []pwDumpLink
	portSerials map[int]string
}

func readPipeWireGraph(ctx context.Context, pwDump string) (pwDumpGraph, bool) {
	cmdCtx, cancel := context.WithTimeout(ctx, pactlTimeout)
	defer cancel()
	out, err := exec.CommandContext(cmdCtx, pwDump).Output()
	if err != nil {
		return pwDumpGraph{}, false
	}
	graph := parsePwDumpGraph(out)
	return graph, graph.nodes != nil
}

// parsePwDumpGraph extracts the default audio sink, audio nodes (with PIDs),
// and active links from `pw-dump` JSON output.
func parsePwDumpGraph(raw []byte) pwDumpGraph {
	var objs []struct {
		ID       int             `json:"id"`
		Type     string          `json:"type"`
		Props    json.RawMessage `json:"props"`
		Metadata []struct {
			Key   string          `json:"key"`
			Value json.RawMessage `json:"value"`
		} `json:"metadata"`
		Info *struct {
			OutputNodeID int            `json:"output-node-id"`
			OutputPortID int            `json:"output-port-id"`
			InputNodeID  int            `json:"input-node-id"`
			InputPortID  int            `json:"input-port-id"`
			Props        map[string]any `json:"props"`
		} `json:"info"`
	}
	if err := json.Unmarshal(raw, &objs); err != nil {
		return pwDumpGraph{}
	}

	var (
		graph           pwDumpGraph
		defaultSinkName string
		firstSink       pipewireSinkInfo
	)

	// Native streams often identify only their owning client. Clients can
	// appear after their nodes in pw-dump, so index them before resolving PIDs.
	clientPIDs := make(map[int]int)
	for _, obj := range objs {
		if obj.Type != "PipeWire:Interface:Client" || obj.Info == nil || obj.ID <= 0 {
			continue
		}
		pid := propInt(obj.Info.Props, "pipewire.sec.pid")
		if pid <= 0 {
			pid = propInt(obj.Info.Props, "application.process.id")
		}
		clientPIDs[obj.ID] = pid
	}
	graph.portSerials = make(map[int]string)
	for _, obj := range objs {
		switch obj.Type {
		case "PipeWire:Interface:Metadata":
			var props map[string]any
			if len(obj.Props) > 0 {
				_ = json.Unmarshal(obj.Props, &props)
			}
			if propString(props, "metadata.name") != "default" {
				continue
			}
			for _, entry := range obj.Metadata {
				if entry.Key == "default.audio.sink" {
					var val struct {
						Name string `json:"name"`
					}
					if err := json.Unmarshal(entry.Value, &val); err == nil && val.Name != "" {
						defaultSinkName = val.Name
					}
				}
			}
		case "PipeWire:Interface:Node":
			if obj.Info == nil {
				continue
			}
			n := pwDumpNode{
				ID:         obj.ID,
				NodeName:   propString(obj.Info.Props, "node.name"),
				Serial:     propString(obj.Info.Props, "object.serial"),
				MediaClass: propString(obj.Info.Props, "media.class"),
				PID:        propInt(obj.Info.Props, "application.process.id"),
			}
			// A proxy such as pipewire-pulse can serve many applications.
			// Prefer the stream's own process ID when it supplies one.
			if n.PID <= 0 {
				n.PID = clientPIDs[propInt(obj.Info.Props, "client.id")]
			}
			graph.nodes = append(graph.nodes, n)
			if n.MediaClass == "Audio/Sink" && firstSink.ID == 0 {
				firstSink = pipewireSinkInfo{ID: n.ID, NodeName: n.NodeName, Serial: n.Serial}
			}
		case "PipeWire:Interface:Port":
			if obj.Info != nil {
				graph.portSerials[obj.ID] = propString(obj.Info.Props, "object.serial")
			}
		case "PipeWire:Interface:Link":
			if obj.Info == nil {
				continue
			}
			graph.links = append(graph.links, pwDumpLink{
				ID:           obj.ID,
				OutputNodeID: obj.Info.OutputNodeID,
				OutputPortID: obj.Info.OutputPortID,
				InputNodeID:  obj.Info.InputNodeID,
				InputPortID:  obj.Info.InputPortID,
			})
		}
	}

	if defaultSinkName != "" {
		for _, n := range graph.nodes {
			if n.MediaClass == "Audio/Sink" && n.NodeName == defaultSinkName {
				graph.defaultSink = pipewireSinkInfo{ID: n.ID, NodeName: n.NodeName, Serial: n.Serial}
				break
			}
		}
	} else if firstSink.ID != 0 {
		graph.defaultSink = firstSink
	}
	return graph
}

func propString(props map[string]any, key string) string {
	if props == nil {
		return ""
	}
	v, ok := props[key]
	if !ok || v == nil {
		return ""
	}
	switch typed := v.(type) {
	case string:
		return typed
	case float64:
		return strconv.FormatInt(int64(typed), 10)
	case int:
		return strconv.Itoa(typed)
	default:
		return fmt.Sprint(typed)
	}
}

func propInt(props map[string]any, key string) int {
	s := strings.TrimSpace(propString(props, key))
	if s == "" {
		return 0
	}
	n, _ := strconv.Atoi(s)
	return n
}

// findExcludedPipeWireLinks returns all links feeding sinkNodeID whose source
// playback node belongs to one of excludedPIDs.
func findExcludedPipeWireLinks(graph pwDumpGraph, sinkNodeID int, excludedPIDs []int) []pwDumpLink {
	if sinkNodeID <= 0 || len(excludedPIDs) == 0 {
		return nil
	}
	excludedNodes := make(map[int]struct{})
	for _, n := range graph.nodes {
		if n.excludedPlayback(excludedPIDs) {
			excludedNodes[n.ID] = struct{}{}
		}
	}
	if len(excludedNodes) == 0 {
		return nil
	}
	var matched []pwDumpLink
	for _, link := range graph.links {
		if link.InputNodeID != sinkNodeID {
			continue
		}
		if _, ok := excludedNodes[link.OutputNodeID]; ok {
			matched = append(matched, link)
		}
	}
	return matched
}

// pipewireExclusion disconnects native PipeWire links from excluded PIDs into
// the captured sink via `pw-link -d` and restores them cleanly on stop.
type pipewireExclusion struct {
	pwDump  string
	pwLink  string
	sink    pipewireSinkInfo
	pids    []int
	removed map[[2]int][2]string // output/input port IDs -> original object serials
}

func applyPipeWireSelfExclusion(ctx context.Context, pwDump, pwLink string, sink pipewireSinkInfo, pids []int) *pipewireExclusion {
	if len(pids) == 0 || sink.ID <= 0 {
		return nil
	}
	e := &pipewireExclusion{
		pwDump:  pwDump,
		pwLink:  pwLink,
		sink:    sink,
		pids:    pids,
		removed: make(map[[2]int][2]string),
	}
	e.reapply(ctx)
	return e
}

// PipeWire reuses numeric IDs as soon as a stream or device disappears.
// Never reconnect a replacement application's ports on capture shutdown.
func (e *pipewireExclusion) validateGraph(graph pwDumpGraph) bool {
	if graph.portSerials == nil {
		return false
	}
	for pair, serials := range e.removed {
		if graph.portSerials[pair[0]] != serials[0] || graph.portSerials[pair[1]] != serials[1] {
			delete(e.removed, pair)
		}
	}
	for _, node := range graph.nodes {
		if node.ID == e.sink.ID && node.MediaClass == "Audio/Sink" {
			if e.sink.Serial != "" {
				return e.sink.Serial == node.Serial
			}
			return e.sink.NodeName != "" && e.sink.NodeName == node.NodeName
		}
	}
	return false
}

func (e *pipewireExclusion) reapply(ctx context.Context) {
	if e == nil {
		return
	}
	graph, ok := readPipeWireGraph(ctx, e.pwDump)
	if !ok || !e.validateGraph(graph) {
		return
	}
	for _, link := range findExcludedPipeWireLinks(graph, e.sink.ID, e.pids) {
		pair := [2]int{link.OutputPortID, link.InputPortID}
		serials := [2]string{graph.portSerials[pair[0]], graph.portSerials[pair[1]]}
		if serials[0] == "" || serials[1] == "" {
			continue
		}
		if _, err := runCmdTimeout(ctx, e.pwLink, "-d", strconv.Itoa(pair[0]), strconv.Itoa(pair[1])); err == nil {
			e.removed[pair] = serials
		}
	}
}

func (e *pipewireExclusion) restore(ctx context.Context) {
	if e == nil || len(e.removed) == 0 {
		return
	}
	if graph, ok := readPipeWireGraph(ctx, e.pwDump); !ok || !e.validateGraph(graph) {
		return
	}
	for pair := range e.removed {
		_, _ = runCmdTimeout(ctx, e.pwLink, strconv.Itoa(pair[0]), strconv.Itoa(pair[1]))
	}
	clear(e.removed)
}

// pulseExclusion tracks the null sink and moved sink-inputs created so
// TailConnect's own playback never echoes back into desktop audio capture.
type pulseExclusion struct {
	pactl    string
	moduleID string
	sink     string
	moved    map[string]string // sink-input id -> previous sink name
	pids     []int
}

// applyPulseSelfExclusion creates a dedicated null sink and moves every
// sink-input owned by the excluded PIDs onto it, so the default sink's monitor
// no longer contains TailConnect's own Meet playback.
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
		_, _ = runPactl(ctx, pactl, "unload-module", id)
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
			_, _ = runPactl(ctx, e.pactl, "move-sink-input", id, previous)
		}
	}
	e.moved = map[string]string{}
	if e.moduleID != "" {
		_, _ = runPactl(ctx, e.pactl, "unload-module", e.moduleID)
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
	return runCmdTimeout(ctx, pactl, args...)
}

func runCmdTimeout(ctx context.Context, bin string, args ...string) (string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, pactlTimeout)
	defer cancel()
	out, err := exec.CommandContext(cmdCtx, bin, args...).Output()
	return string(out), err
}
