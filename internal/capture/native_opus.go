package capture

import "strconv"

// The Windows helper encodes WASAPI loopback to Ogg/Opus itself, so system
// audio needs no ffmpeg. Kept free of build tags so the argument rules are
// tested everywhere.
const (
	winNativeOpusBackend = "wasapi-process-loopback-native-opus"
	winLoopbackBackend   = "wasapi-process-loopback-ffmpeg-opus"
)

// windowsLoopbackPID returns the one process tree that WASAPI process loopback
// omits. Zero requests the full render mix (the helper then excludes only
// itself). Independent trees cannot be excluded together, so refuse them
// rather than silently capturing one of them.
func windowsLoopbackPID(cfg AudioCaptureConfig) (int, bool) {
	pids := NormalizedExcludedPIDs(cfg)
	switch {
	case len(pids) > 1:
		return 0, false
	case len(pids) == 0:
		return 0, true
	case uint64(pids[0]) > 1<<32-1:
		return 0, false
	}
	return pids[0], true
}

// windowsNativeOpusArgs matches ffmpegAudioSpec: the helper fixes 48 kHz
// stereo, 20 ms frames and application audio; the bitrate is passed here so
// both encoders stay at audioBitrateKbps.
func windowsNativeOpusArgs(cfg AudioCaptureConfig) ([]string, bool) {
	pid, ok := windowsLoopbackPID(cfg)
	if !ok {
		return nil, false
	}
	return []string{"--audio-opus", strconv.Itoa(pid), strconv.Itoa(audioBitrateKbps)}, true
}

// isWindowsProcessLoopback reports whether backend honours per-process
// exclusion, whichever encoder runs behind it.
func isWindowsProcessLoopback(backend string) bool {
	return backend == winNativeOpusBackend || backend == winLoopbackBackend
}
