package capture

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"
)

// ErrOggBadMagic is returned when the stream is not an Ogg bitstream.
var ErrOggBadMagic = errors.New("ogg: invalid page magic")

const (
	oggMagic         = "OggS"
	oggHeaderLen     = 27
	oggFlagContinued = 0x01
)

var (
	opusHeadPrefix = []byte("OpusHead")
	opusTagsPrefix = []byte("OpusTags")
)

// OggReader demuxes an Ogg bitstream into packets, joining segments that span
// page boundaries. It is deliberately codec-agnostic: the caller decides what a
// packet means (TailAssist forwards Opus packets straight to RTP).
type OggReader struct {
	br      *bufio.Reader
	serial  uint32
	pending []byte
	queue   [][]byte
	qHead   int
	pageBuf []byte
	// HeaderType of the most recently read page, exposed for callers that want
	// to detect end-of-stream.
	lastHeaderType byte
}

// NewOggReader wraps r and reads the first page header to validate the stream.
func NewOggReader(r io.Reader) (*OggReader, error) {
	o := &OggReader{
		br:      bufio.NewReaderSize(r, 64*1024),
		pageBuf: make([]byte, 0, 8*1024),
	}
	if err := o.readPage(); err != nil {
		return nil, err
	}
	return o, nil
}

// Serial returns the bitstream serial number of the stream being read.
func (o *OggReader) Serial() uint32 { return o.serial }

// EndOfStream reports whether the last page carried the EOS flag.
func (o *OggReader) EndOfStream() bool { return o.lastHeaderType&0x04 != 0 }

// NextPacket returns the next complete packet in the stream.
func (o *OggReader) NextPacket() ([]byte, error) {
	for o.qHead >= len(o.queue) {
		o.queue = o.queue[:0]
		o.qHead = 0
		if err := o.readPage(); err != nil {
			return nil, err
		}
	}
	pkt := o.queue[o.qHead]
	o.queue[o.qHead] = nil // release reference immediately for GC
	o.qHead++
	if o.qHead == len(o.queue) {
		o.queue = o.queue[:0]
		o.qHead = 0
	}
	return pkt, nil
}

func (o *OggReader) readPage() error {
	var hdr [oggHeaderLen]byte
	if _, err := io.ReadFull(o.br, hdr[:]); err != nil {
		return err
	}
	if string(hdr[0:4]) != oggMagic {
		return fmt.Errorf("%w: %q", ErrOggBadMagic, hdr[0:4])
	}
	if hdr[4] != 0 {
		return fmt.Errorf("ogg: unsupported page version %d", hdr[4])
	}

	headerType := hdr[5]
	o.lastHeaderType = headerType
	if serial := binary.LittleEndian.Uint32(hdr[14:18]); o.serial == 0 {
		o.serial = serial
	}

	segCount := int(hdr[26])
	var segArr [255]byte
	segTable := segArr[:segCount]
	if _, err := io.ReadFull(o.br, segTable); err != nil {
		return err
	}

	total := 0
	for _, seg := range segTable {
		total += int(seg)
	}
	if cap(o.pageBuf) < total {
		o.pageBuf = make([]byte, total)
	} else {
		o.pageBuf = o.pageBuf[:total]
	}
	if _, err := io.ReadFull(o.br, o.pageBuf); err != nil {
		return err
	}

	var current []byte
	if headerType&oggFlagContinued != 0 && len(o.pending) > 0 {
		current = o.pending
	}
	o.pending = nil

	offset := 0
	for _, seg := range segTable {
		segLen := int(seg)
		// Fast path for single-segment packets (common for 20ms Opus frames ~40-160B):
		// allocate exact packet size once instead of growing via repeated appends.
		if current == nil && seg < 255 {
			pkt := make([]byte, segLen)
			copy(pkt, o.pageBuf[offset:offset+segLen])
			o.queue = append(o.queue, pkt)
			offset += segLen
			continue
		}
		current = append(current, o.pageBuf[offset:offset+segLen]...)
		offset += segLen
		if seg < 255 {
			o.queue = append(o.queue, current)
			current = nil
		}
	}
	// A packet whose last segment was exactly 255 bytes continues on the next page.
	if len(current) > 0 {
		o.pending = current
	}
	return nil
}

// IsOpusHeaderPacket reports whether pkt is an OpusHead or OpusTags packet,
// which carry setup data rather than audio and must not be forwarded as RTP.
func IsOpusHeaderPacket(pkt []byte) bool {
	return bytes.HasPrefix(pkt, opusHeadPrefix) || bytes.HasPrefix(pkt, opusTagsPrefix)
}

// OpusPacketDuration derives a packet's duration from its TOC byte, per RFC 6716.
func OpusPacketDuration(pkt []byte) time.Duration {
	if len(pkt) == 0 {
		return 0
	}
	toc := pkt[0]
	config := toc >> 3

	var frame time.Duration
	switch {
	case config < 12:
		frame = [...]time.Duration{10, 20, 40, 60}[config%4] * time.Millisecond
	case config < 16:
		frame = [...]time.Duration{10, 20}[config%2] * time.Millisecond
	default:
		frame = [...]time.Duration{2500, 5000, 10000, 20000}[config%4] * time.Microsecond
	}

	frames := 1
	switch toc & 0x03 {
	case 1, 2:
		frames = 2
	case 3:
		if len(pkt) >= 2 {
			if n := int(pkt[1] & 0x3F); n > 0 {
				frames = n
			}
		}
	}
	return frame * time.Duration(frames)
}
