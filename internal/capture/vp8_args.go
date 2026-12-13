package capture

import "strconv"

// The software VP8 pipe cannot accept PLI requests. Give a late joiner or a
// viewer recovering from a dropped frame a keyframe at least once per second
// of encoded video. Limit intra-frame bursts and avoid lookahead latency.
func appendVP8Output(args []string, fps, bitrateKbps, cpuUsed int) []string {
	return append(args,
		"-c:v", "libvpx",
		"-deadline", "realtime",
		"-cpu-used", strconv.Itoa(cpuUsed),
		"-lag-in-frames", "0",
		"-error-resilient", "1",
		"-b:v", strconv.Itoa(bitrateKbps)+"k",
		"-g", strconv.Itoa(max(1, fps)),
		"-max-intra-rate", "300",
		"-f", "ivf", "pipe:1",
	)
}
