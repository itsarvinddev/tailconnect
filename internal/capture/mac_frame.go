package capture

import (
	"encoding/binary"
	"time"
)

// The Mac capture bridge frames each access unit as a 13-byte header and its
// payload: a big-endian payload length, a 64-bit duration in nanoseconds and
// one flag byte.
const (
	macFrameHeaderSize = 13

	macFrameFlagKey   byte = 1 << 0
	macFrameFlagAudio byte = 1 << 1
	// macFrameFlagTiming marks a video frame whose duration field is split.
	// A real duration never needs more than its low 32 bits (4.29 seconds),
	// so the high 32 bits carry capture to encoder output in microseconds.
	// The bridge only sets it when the start command asked for frame timing,
	// which keeps an older host reading an unchanged stream.
	macFrameFlagTiming byte = 1 << 2
)

type macFrameHeader struct {
	Len           uint32
	Flags         byte
	Duration      time.Duration
	EncodeLatency time.Duration // zero when the bridge did not report it
}

func parseMacFrameHeader(hdr [macFrameHeaderSize]byte) macFrameHeader {
	h := macFrameHeader{Len: binary.BigEndian.Uint32(hdr[0:4]), Flags: hdr[12]}
	dur := binary.BigEndian.Uint64(hdr[4:12])
	if h.Flags&macFrameFlagTiming != 0 && h.Flags&macFrameFlagAudio == 0 {
		h.EncodeLatency = time.Duration(dur>>32) * time.Microsecond
		dur &= 0xFFFFFFFF
	}
	// A corrupt duration must not become a negative time.Duration.
	if dur <= uint64(10*time.Second) {
		h.Duration = time.Duration(dur)
	}
	return h
}
