package capture

import (
	"math"
	"strconv"
)

const (
	winNativeOpusBackend = "wasapi-process-loopback-native-opus"
	winLoopbackBackend   = "wasapi-process-loopback-ffmpeg-opus"
)

// WASAPI process loopback excludes at most one 32-bit process tree (PID 0 captures the full render mix), so reject multiple PIDs rather than silently capturing one.
func windowsLoopbackPID(cfg AudioCaptureConfig) (int, bool) {
	pids := NormalizedExcludedPIDs(cfg)
	switch {
	case len(pids) > 1:
		return 0, false
	case len(pids) == 0:
		return 0, true
	case uint64(pids[0]) > math.MaxUint32:
		return 0, false
	}
	return pids[0], true
}

func windowsNativeOpusArgs(cfg AudioCaptureConfig) ([]string, bool) {
	pid, ok := windowsLoopbackPID(cfg)
	if !ok {
		return nil, false
	}
	return []string{"--audio-opus", strconv.Itoa(pid), strconv.Itoa(audioBitrateKbps)}, true
}

func isWindowsProcessLoopback(backend string) bool {
	return backend == winNativeOpusBackend || backend == winLoopbackBackend
}
