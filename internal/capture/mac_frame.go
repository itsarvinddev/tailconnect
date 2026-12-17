package capture

import (
	"encoding/binary"
	"time"
)

const (
	macFrameHeaderSize       = 13
	macFrameDurationMask     = 0xFFFFFFFF
	macFrameLatencyShift     = 32
	macFrameMaxValidDuration = 10 * time.Second

	macFrameFlagKey    byte = 1 << 0
	macFrameFlagAudio  byte = 1 << 1
	macFrameFlagTiming byte = 1 << 2
)

type macFrameHeader struct {
	Len           uint32
	Flags         byte
	Duration      time.Duration
	EncodeLatency time.Duration
}

func parseMacFrameHeader(hdr [macFrameHeaderSize]byte) macFrameHeader {
	h := macFrameHeader{Len: binary.BigEndian.Uint32(hdr[0:4]), Flags: hdr[12]}
	dur := binary.BigEndian.Uint64(hdr[4:12])
	if h.Flags&macFrameFlagTiming != 0 && h.Flags&macFrameFlagAudio == 0 {
		h.EncodeLatency = time.Duration(dur>>macFrameLatencyShift) * time.Microsecond
		dur &= macFrameDurationMask
	}
	if dur <= uint64(macFrameMaxValidDuration) {
		h.Duration = time.Duration(dur)
	}
	return h
}
