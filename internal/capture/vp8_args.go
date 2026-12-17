package capture

import "strconv"

// FFmpeg libvpx subprocess encoding has no runtime PLI keyframe channel, so force a keyframe at least once per second with zero lookahead.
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
