package capture

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"
)

const (
	ivfMagic           = "DKIF"
	ivfFileHeaderSize  = 32
	ivfFrameHeaderSize = 12
	maxIVFFrameBytes   = 8 * 1024 * 1024
	vp8InterframeMask  = 0x01
)

type IVFHeader struct {
	FourCC       string
	Width        uint16
	Height       uint16
	TimebaseRate uint32
	TimebaseDen  uint32
}

type IVFReader struct {
	r      io.Reader
	Header IVFHeader
	codec  string
}

func NewIVFReader(r io.Reader) (*IVFReader, error) {
	var hdr [ivfFileHeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, fmt.Errorf("read IVF header: %w", err)
	}
	if string(hdr[0:4]) != ivfMagic {
		return nil, fmt.Errorf("invalid IVF signature %q (expected %s)", string(hdr[0:4]), ivfMagic)
	}
	fourCC := string(hdr[8:12])
	codec := codecFromFourCC(fourCC)

	h := IVFHeader{
		FourCC:       fourCC,
		Width:        binary.LittleEndian.Uint16(hdr[12:14]),
		Height:       binary.LittleEndian.Uint16(hdr[14:16]),
		TimebaseRate: binary.LittleEndian.Uint32(hdr[16:20]),
		TimebaseDen:  binary.LittleEndian.Uint32(hdr[20:24]),
	}
	if h.TimebaseRate == 0 {
		h.TimebaseRate = 30
	}
	if h.TimebaseDen == 0 {
		h.TimebaseDen = 1
	}

	return &IVFReader{
		r:      r,
		Header: h,
		codec:  codec,
	}, nil
}

func (ir *IVFReader) NextFrame(displayID string, fallbackDuration time.Duration) (VideoFrame, error) {
	var fh [ivfFrameHeaderSize]byte
	if _, err := io.ReadFull(ir.r, fh[:]); err != nil {
		return VideoFrame{}, err
	}
	frameSize := binary.LittleEndian.Uint32(fh[0:4])
	if frameSize == 0 || frameSize > maxIVFFrameBytes {
		return VideoFrame{}, errors.New("invalid IVF frame size")
	}

	buf := make([]byte, frameSize)
	if _, err := io.ReadFull(ir.r, buf); err != nil {
		return VideoFrame{}, err
	}

	keyFrame := false
	if ir.codec == "vp8" && len(buf) > 0 {
		keyFrame = (buf[0] & vp8InterframeMask) == 0
	}

	dur := fallbackDuration
	if dur <= 0 {
		dur = time.Second / 30
	}

	return VideoFrame{
		DisplayID: displayID,
		Timestamp: time.Now().UTC(),
		Duration:  dur,
		KeyFrame:  keyFrame,
		Codec:     ir.codec,
		Data:      buf,
	}, nil
}

func codecFromFourCC(fourCC string) string {
	switch fourCC {
	case "VP80":
		return "vp8"
	case "VP90":
		return "vp9"
	case "AV01":
		return "av1"
	default:
		return "vp8"
	}
}
