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

var ErrOggBadMagic = errors.New("ogg: invalid page magic")

const (
	oggMagic          = "OggS"
	oggHeaderLen      = 27
	oggFlagContinued  = 0x01
	oggFlagBOS        = 0x02
	oggFlagEOS        = 0x04
	oggMaxLacingValue = 255
	maxOggPacketBytes = 4 << 20
)

var (
	opusHeadPrefix = []byte("OpusHead")
	opusTagsPrefix = []byte("OpusTags")
)

type OggReader struct {
	br             *bufio.Reader
	serial         uint32
	pending        []byte
	queue          [][]byte
	qHead          int
	header         [oggHeaderLen]byte
	segments       [oggMaxLacingValue]byte
	haveSerial     bool
	lastHeaderType byte
}

func NewOggReader(r io.Reader) (*OggReader, error) {
	o := &OggReader{br: bufio.NewReader(r)}
	if err := o.readPage(); err != nil {
		return nil, err
	}
	return o, nil
}

func (o *OggReader) Serial() uint32 { return o.serial }

func (o *OggReader) EndOfStream() bool { return o.lastHeaderType&oggFlagEOS != 0 }

func (o *OggReader) NextPacket() ([]byte, error) {
	for o.qHead >= len(o.queue) {
		o.queue = o.queue[:0]
		o.qHead = 0
		if err := o.readPage(); err != nil {
			return nil, err
		}
	}
	pkt := o.queue[o.qHead]
	o.queue[o.qHead] = nil
	o.qHead++
	if o.qHead == len(o.queue) {
		o.queue = o.queue[:0]
		o.qHead = 0
	}
	return pkt, nil
}

func (o *OggReader) readPage() error {
	hdr := o.header[:]
	if _, err := io.ReadFull(o.br, hdr); err != nil {
		if err == io.EOF && len(o.pending) != 0 {
			return io.ErrUnexpectedEOF
		}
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
	serial := binary.LittleEndian.Uint32(hdr[14:18])
	if o.haveSerial && o.serial != serial {
		return errors.New("ogg: unexpected logical stream")
	}
	o.serial, o.haveSerial = serial, true
	if continued := headerType&oggFlagContinued != 0; continued != (len(o.pending) > 0) {
		return errors.New("ogg: inconsistent packet continuation")
	}
	segTable := o.segments[:hdr[26]]
	if err := o.readPageBytes(segTable); err != nil {
		return err
	}

	total := 0
	for _, seg := range segTable {
		total += int(seg)
	}
	page := make([]byte, total)
	if err := o.readPageBytes(page); err != nil {
		return err
	}
	start, end := 0, 0
	for _, seg := range segTable {
		end += int(seg)
		if len(o.pending)+end-start > maxOggPacketBytes {
			return errors.New("ogg: packet exceeds safety limit")
		}
		if seg == oggMaxLacingValue {
			continue
		}
		packet := page[start:end:end]
		if len(o.pending) != 0 {
			packet = append(o.pending, packet...)
			o.pending = nil
		}
		o.queue = append(o.queue, packet)
		start = end
	}
	if start < end {
		o.pending = append(o.pending, page[start:end]...)
	}
	return nil
}

func (o *OggReader) readPageBytes(dst []byte) error {
	_, err := io.ReadFull(o.br, dst)
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

func IsOpusHeaderPacket(pkt []byte) bool {
	return bytes.HasPrefix(pkt, opusHeadPrefix) || bytes.HasPrefix(pkt, opusTagsPrefix)
}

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
