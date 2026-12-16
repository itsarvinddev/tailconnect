package capture

import (
	"encoding/binary"
	"testing"
	"time"
)

func macHeader(length uint32, dur uint64, flags byte) (hdr [macFrameHeaderSize]byte) {
	binary.BigEndian.PutUint32(hdr[0:4], length)
	binary.BigEndian.PutUint64(hdr[4:12], dur)
	hdr[12] = flags
	return hdr
}

func TestParseMacFrameHeader(t *testing.T) {
	frame := uint64(16_666_667)

	// A bridge that predates frame timing sends the duration alone.
	h := parseMacFrameHeader(macHeader(900, frame, macFrameFlagKey))
	if h.Len != 900 || h.Duration != time.Duration(frame) || h.EncodeLatency != 0 || h.Flags&macFrameFlagKey == 0 {
		t.Fatalf("plain header: %+v", h)
	}

	// 11.4 ms from capture to encoder output rides in the high half.
	h = parseMacFrameHeader(macHeader(900, 11_400<<32|frame, macFrameFlagTiming))
	if h.Duration != time.Duration(frame) || h.EncodeLatency != 11400*time.Microsecond {
		t.Fatalf("timed header: %+v", h)
	}

	// Audio never carries video timing, whatever its flags say.
	h = parseMacFrameHeader(macHeader(120, 20_000_000, macFrameFlagAudio|macFrameFlagTiming))
	if h.Duration != 20*time.Millisecond || h.EncodeLatency != 0 {
		t.Fatalf("audio header: %+v", h)
	}

	// High bits without the flag are a corrupt duration, not a latency.
	h = parseMacFrameHeader(macHeader(900, 11_400<<32|frame, 0))
	if h.Duration != 0 || h.EncodeLatency != 0 {
		t.Fatalf("unflagged high bits: %+v", h)
	}
}

// The same bytes are asserted by testCaptureFrameTiming in the Mac bridge
// (NativeCaptureServer.swift), so the two sides cannot drift apart unnoticed.
func TestParseMacFrameHeaderMatchesBridgeBytes(t *testing.T) {
	plain := [macFrameHeaderSize]byte{0, 0, 0x03, 0x84, 0, 0, 0, 0, 0x00, 0xFE, 0x50, 0x2B, 0x01}
	h := parseMacFrameHeader(plain)
	if h.Len != 900 || h.Duration != 16_666_667 || h.EncodeLatency != 0 || h.Flags != macFrameFlagKey {
		t.Fatalf("plain bridge header: %+v", h)
	}
	timed := [macFrameHeaderSize]byte{0, 0, 0x03, 0x84, 0, 0, 0x2C, 0x88, 0x00, 0xFE, 0x50, 0x2B, 0x04}
	h = parseMacFrameHeader(timed)
	if h.Len != 900 || h.Duration != 16_666_667 || h.EncodeLatency != 11400*time.Microsecond || h.Flags != macFrameFlagTiming {
		t.Fatalf("timed bridge header: %+v", h)
	}
}
