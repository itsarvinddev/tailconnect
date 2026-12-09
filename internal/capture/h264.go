package capture

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"time"
)

const (
	// h264MaxAccessUnitBytes caps a single buffered H.264 frame to 4 MiB to
	// protect against malformed streams without dropping 4K IDR keyframes.
	h264MaxAccessUnitBytes = 4 * 1024 * 1024
)

var annexBStartCode4 = []byte{0x00, 0x00, 0x00, 0x01}

// H264Reader demuxes a raw Annex-B H.264 byte stream (0x000001 / 0x00000001
// start-code delimited NAL units, as emitted by ffmpeg `-f h264` or GStreamer
// `video/x-h264,stream-format=byte-stream`) into complete Access Unit frames
// ready for Pion WebRTC RTP packetization.
type H264Reader struct {
	br       *bufio.Reader
	pending  []byte
	eof      bool
	sps      []byte
	pps      []byte
	savedNAL []byte
}

// NewH264Reader wraps r in a buffered Annex-B H.264 Access Unit reader.
func NewH264Reader(r io.Reader) *H264Reader {
	return &H264Reader{
		br: bufio.NewReaderSize(r, 64*1024),
	}
}

// NextFrame reads and returns the next complete H.264 Access Unit.
// Whenever an IDR keyframe (NAL type 5) lacks inline SPS/PPS parameter sets,
// the most recently observed SPS and PPS are prepended so late-joining WebRTC
// viewers can decode immediately.
func (h *H264Reader) NextFrame(displayID string, frameDuration time.Duration) (VideoFrame, error) {
	var (
		au          bytes.Buffer
		hasVCL      bool
		isKeyFrame  bool
		hasInlinePS bool
	)

	appendNAL := func(nal []byte) {
		au.Write(annexBStartCode4)
		au.Write(nal)
	}

	for {
		nal, err := h.nextNAL()
		if err != nil {
			if errors.Is(err, io.EOF) && hasVCL {
				break
			}
			return VideoFrame{}, err
		}
		if len(nal) == 0 {
			continue
		}

		nalType := nal[0] & 0x1F
		switch nalType {
		case 7: // SPS
			h.sps = append(h.sps[:0], nal...)
			if hasVCL {
				h.savedNAL = append(h.savedNAL[:0], nal...)
				return h.finalizeFrame(displayID, frameDuration, au.Bytes(), isKeyFrame, hasInlinePS), nil
			}
			appendNAL(nal)
			hasInlinePS = true
		case 8: // PPS
			h.pps = append(h.pps[:0], nal...)
			if hasVCL {
				h.savedNAL = append(h.savedNAL[:0], nal...)
				return h.finalizeFrame(displayID, frameDuration, au.Bytes(), isKeyFrame, hasInlinePS), nil
			}
			appendNAL(nal)
			hasInlinePS = true
		case 9: // Access Unit Delimiter (AUD)
			if hasVCL {
				return h.finalizeFrame(displayID, frameDuration, au.Bytes(), isKeyFrame, hasInlinePS), nil
			}
		case 6: // SEI
			if hasVCL {
				h.savedNAL = append(h.savedNAL[:0], nal...)
				return h.finalizeFrame(displayID, frameDuration, au.Bytes(), isKeyFrame, hasInlinePS), nil
			}
			appendNAL(nal)
		case 5, 1: // IDR slice (5) or non-IDR VCL slice (1)
			isFirstSlice := len(nal) > 1 && (nal[1]&0x80) != 0
			if hasVCL && isFirstSlice {
				h.savedNAL = append(h.savedNAL[:0], nal...)
				return h.finalizeFrame(displayID, frameDuration, au.Bytes(), isKeyFrame, hasInlinePS), nil
			}
			if nalType == 5 {
				isKeyFrame = true
			}
			hasVCL = true
			appendNAL(nal)
		default:
			if au.Len()+len(nal)+4 <= h264MaxAccessUnitBytes {
				appendNAL(nal)
			}
		}

		if au.Len() > h264MaxAccessUnitBytes {
			return VideoFrame{}, errors.New("h264 access unit exceeds safety limit")
		}
	}

	return h.finalizeFrame(displayID, frameDuration, au.Bytes(), isKeyFrame, hasInlinePS), nil
}

func (h *H264Reader) finalizeFrame(
	displayID string,
	frameDuration time.Duration,
	auData []byte,
	isKeyFrame bool,
	hasInlinePS bool,
) VideoFrame {
	var out []byte
	if isKeyFrame && !hasInlinePS && len(h.sps) > 0 && len(h.pps) > 0 {
		out = make([]byte, 0, len(h.sps)+len(h.pps)+len(auData)+8)
		out = append(out, annexBStartCode4...)
		out = append(out, h.sps...)
		out = append(out, annexBStartCode4...)
		out = append(out, h.pps...)
		out = append(out, auData...)
	} else {
		out = append([]byte(nil), auData...)
	}

	return VideoFrame{
		DisplayID: displayID,
		Timestamp: time.Now(),
		Duration:  frameDuration,
		KeyFrame:  isKeyFrame,
		Codec:     "h264",
		Data:      out,
	}
}

func (h *H264Reader) nextNAL() ([]byte, error) {
	if len(h.savedNAL) > 0 {
		out := append([]byte(nil), h.savedNAL...)
		h.savedNAL = h.savedNAL[:0]
		return out, nil
	}

	// Ensure buffer begins at a start code.
	for {
		startIdx, scLen := findAnnexBStartCode(h.pending)
		if startIdx >= 0 {
			h.pending = h.pending[startIdx+scLen:]
			break
		}
		if h.eof {
			return nil, io.EOF
		}
		// Keep last 3 bytes in case a start code straddles read boundaries.
		if len(h.pending) > 3 {
			h.pending = h.pending[len(h.pending)-3:]
		}
		if err := h.fillMore(); err != nil {
			if errors.Is(err, io.EOF) {
				h.eof = true
				continue
			}
			return nil, err
		}
	}

	// Accumulate bytes until the next start code or EOF.
	for {
		nextIdx, _ := findAnnexBStartCode(h.pending)
		if nextIdx >= 0 {
			nal := append([]byte(nil), h.pending[:nextIdx]...)
			h.pending = h.pending[nextIdx:]
			return nal, nil
		}
		if h.eof {
			if len(h.pending) == 0 {
				return nil, io.EOF
			}
			nal := append([]byte(nil), h.pending...)
			h.pending = nil
			return nal, nil
		}
		if err := h.fillMore(); err != nil {
			if errors.Is(err, io.EOF) {
				h.eof = true
				continue
			}
			return nil, err
		}
		if len(h.pending) > h264MaxAccessUnitBytes {
			return nil, errors.New("h264 NAL exceeds safety limit")
		}
	}
}

func (h *H264Reader) fillMore() error {
	var chunk [32 * 1024]byte
	n, err := h.br.Read(chunk[:])
	if n > 0 {
		h.pending = append(h.pending, chunk[:n]...)
		return nil
	}
	return err
}

// findAnnexBStartCode returns the offset and byte length (3 or 4) of the first
// Annex-B start code in b, or (-1, 0) if none is present.
func findAnnexBStartCode(b []byte) (int, int) {
	n := len(b)
	for i := 0; i+2 < n; i++ {
		if b[i] != 0x00 || b[i+1] != 0x00 {
			continue
		}
		if b[i+2] == 0x01 {
			return i, 3
		}
		if i+3 < n && b[i+2] == 0x00 && b[i+3] == 0x01 {
			return i, 4
		}
	}
	return -1, 0
}
