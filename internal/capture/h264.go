package capture

import (
	"bytes"
	"errors"
	"io"
	"time"
)

const (
	// h264MaxAccessUnitBytes caps a single buffered H.264 frame to 4 MiB to
	// protect against malformed streams without dropping 4K IDR keyframes.
	h264MaxAccessUnitBytes = 4 * 1024 * 1024
	h264ReadChunkBytes     = 32 * 1024
	h264InitialBufCap      = 64 * 1024
)

var (
	annexBStartCode3 = []byte{0x00, 0x00, 0x01}
	annexBStartCode4 = []byte{0x00, 0x00, 0x00, 0x01}
)

// H264Reader demuxes a raw Annex-B H.264 byte stream (0x000001 / 0x00000001
// start-code delimited NAL units, as emitted by ffmpeg `-f h264` or GStreamer
// `video/x-h264,stream-format=byte-stream`) into complete Access Unit frames
// ready for Pion WebRTC RTP packetization.
//
// Performance design:
//   - SIMD-accelerated start-code search via bytes.Index with an incremental
//     scan cursor (O(N) total scan work instead of O(N²) re-scanning on large
//     4K IDR keyframes).
//   - Direct reads into a compacted backing slice (zero per-read 32 KiB scratch
//     zeroing and no sliding-head backing-array retention leaks).
//   - Zero-copy NAL views into the pending buffer, copying only once into the
//     returned Access Unit buffer.
type H264Reader struct {
	r           io.Reader
	readErr     error
	buf         []byte // backing buffer; valid unread bytes are buf[off:end]
	off         int
	end         int
	eof         bool
	sps         []byte
	pps         []byte
	maxNALBytes int
}

// NewH264Reader wraps r in a buffered Annex-B H.264 Access Unit reader.
func NewH264Reader(r io.Reader) *H264Reader {
	return &H264Reader{
		r:           r,
		buf:         make([]byte, h264InitialBufCap),
		maxNALBytes: h264MaxAccessUnitBytes,
	}
}

// NextFrame reads and returns the next complete H.264 Access Unit.
// Whenever an IDR keyframe (NAL type 5) lacks inline SPS/PPS parameter sets,
// the most recently observed SPS and PPS are prepended so late-joining WebRTC
// viewers can decode immediately.
func (h *H264Reader) NextFrame(displayID string, frameDuration time.Duration) (VideoFrame, error) {
	var (
		au           bytes.Buffer
		hasVCL       bool
		isKeyFrame   bool
		hasInlineSPS bool
		hasInlinePPS bool
	)

	for {
		if hasVCL {
			header, err := h.peekNextHeader(2)
			if err != nil {
				return VideoFrame{}, err
			}
			if len(header) == 0 || startsH264Frame(header) {
				break
			}
		}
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
		if nalType == 9 { // Access Unit Delimiter
			continue
		}
		if au.Len()+len(nal)+4 > h264MaxAccessUnitBytes {
			return VideoFrame{}, errors.New("h264 access unit exceeds safety limit")
		}
		switch nalType {
		case 7: // SPS
			h.sps = append(h.sps[:0], nal...)
			hasInlineSPS = true
		case 8: // PPS
			h.pps = append(h.pps[:0], nal...)
			hasInlinePPS = true
		case 5, 1: // IDR or non-IDR slice
			isKeyFrame = isKeyFrame || nalType == 5
			hasVCL = true
		}
		au.Grow(len(nal) + 4)
		au.Write(annexBStartCode4)
		au.Write(nal)
	}

	return h.finalizeFrame(displayID, frameDuration, au.Bytes(), isKeyFrame, hasInlineSPS, hasInlinePPS)
}

func startsH264Frame(header []byte) bool {
	switch header[0] & 0x1F {
	case 6, 7, 8, 9: // SEI, SPS, PPS, AUD
		return true
	case 5, 1:
		return len(header) > 1 && header[1]&0x80 != 0 // first_mb_in_slice == 0
	}
	return false
}

func (h *H264Reader) finalizeFrame(
	displayID string,
	frameDuration time.Duration,
	auData []byte,
	isKeyFrame bool,
	hasInlineSPS bool,
	hasInlinePPS bool,
) (VideoFrame, error) {
	var out []byte
	needSPS := isKeyFrame && !hasInlineSPS && len(h.sps) > 0
	needPPS := isKeyFrame && !hasInlinePPS && len(h.pps) > 0
	if needSPS || needPPS {
		capLen := len(auData)
		if needSPS {
			capLen += len(h.sps) + 4
		}
		if needPPS {
			capLen += len(h.pps) + 4
		}
		if capLen > h264MaxAccessUnitBytes {
			return VideoFrame{}, errors.New("h264 access unit exceeds safety limit")
		}
		out = make([]byte, 0, capLen)
		if needSPS {
			out = append(out, annexBStartCode4...)
			out = append(out, h.sps...)
		}
		if needPPS {
			out = append(out, annexBStartCode4...)
			out = append(out, h.pps...)
		}
		out = append(out, auData...)
	} else {
		// auData is owned exclusively by this frame's local bytes.Buffer.
		out = auData
	}

	return VideoFrame{
		DisplayID: displayID,
		Timestamp: time.Now(),
		Duration:  frameDuration,
		KeyFrame:  isKeyFrame,
		Codec:     "h264",
		Data:      out,
	}, nil
}

// After nextNAL, off points at a complete start code or the end of the stream.
// Peek only far enough to classify the next slice. Waiting for its entire
// payload would delay this frame by one more frame interval on a live pipe.
func (h *H264Reader) peekNextHeader(size int) ([]byte, error) {
	if h.off == h.end {
		return nil, nil
	}
	_, scLen := findAnnexBStartCode(h.buf[h.off:h.end])
	for h.end-h.off < scLen+size && !h.eof {
		if err := h.fillMore(); err != nil {
			return nil, err
		}
	}
	start := h.off + scLen
	return h.buf[start:min(start+size, h.end)], nil
}

// nextNAL returns a zero-copy view of the next NAL payload (valid until the
// next call to nextNAL). Callers must copy it before invoking nextNAL again.
func (h *H264Reader) nextNAL() ([]byte, error) {
	// Ensure buffer begins right after a start code.
	for {
		avail := h.buf[h.off:h.end]
		startIdx, scLen := findAnnexBStartCode(avail)
		if startIdx >= 0 {
			h.off += startIdx + scLen
			break
		}
		if h.eof {
			return nil, io.EOF
		}
		// Keep last 3 bytes in case a 4-byte start code straddles read boundaries.
		if len(avail) > 3 {
			h.off = h.end - 3
		}
		if err := h.fillMore(); err != nil {
			return nil, err
		}
	}

	// Accumulate bytes until the next start code or EOF using an incremental
	// scan cursor so large 4K IDR NAL units are scanned once (O(N)), not O(N²).
	scanRel := 0
	for {
		avail := h.buf[h.off:h.end]
		if scanRel < len(avail) {
			nextIdx, _ := findAnnexBStartCode(avail[scanRel:])
			if nextIdx >= 0 {
				nalEnd := scanRel + nextIdx
				nal := avail[:nalEnd]
				h.off += nalEnd
				return nal, nil
			}
			if len(avail) > 3 {
				scanRel = len(avail) - 3
			}
		}

		if h.eof {
			if h.off == h.end {
				return nil, io.EOF
			}
			nal := h.buf[h.off:h.end]
			h.off = 0
			h.end = 0
			return nal, nil
		}

		// Four bytes of the access-unit budget are the normalized prefix.
		// Allow the next start code to occupy that space before enforcing
		// the limit, even when a read also contains the following slice.
		if len(avail) >= h.maxNALBytes {
			return nil, errors.New("Annex-B NAL exceeds safety limit")
		}
		if err := h.fillMore(); err != nil {
			return nil, err
		}
	}
}

func (h *H264Reader) fillMore() error {
	// Reset or compact consumed prefix so backing memory never drifts unboundedly.
	if h.off == h.end {
		h.off = 0
		h.end = 0
	} else if h.off > 0 && (len(h.buf)-h.end < h264ReadChunkBytes || h.off >= len(h.buf)/2) {
		n := copy(h.buf, h.buf[h.off:h.end])
		h.off = 0
		h.end = n
	}

	if len(h.buf)-h.end < h264ReadChunkBytes && len(h.buf) < h.maxNALBytes {
		// Leave room for a full read after the doubled payload. Otherwise a
		// start code just beyond the payload can force another doubling.
		grown := make([]byte, min(2*len(h.buf)+h264ReadChunkBytes, h.maxNALBytes))
		copy(grown, h.buf[:h.end])
		h.buf = grown
	}

	// Readers may return bytes and an error together. Consume those bytes
	// before reporting the error, and stop if a broken reader stalls.
	for range 100 {
		if h.readErr != nil {
			if errors.Is(h.readErr, io.EOF) {
				h.eof = true
				return nil
			}
			return h.readErr
		}
		var n int
		n, h.readErr = h.r.Read(h.buf[h.end:])
		if n > 0 {
			h.end += n
			return nil
		}
	}
	return io.ErrNoProgress
}

// findAnnexBStartCode returns the offset and byte length (3 or 4) of the first
// Annex-B start code in b, or (-1, 0) if none is present. Uses SIMD-accelerated
// bytes.Index for 0x00 0x00 0x01 and checks for an immediately preceding 0x00.
func findAnnexBStartCode(b []byte) (int, int) {
	idx := bytes.Index(b, annexBStartCode3)
	if idx < 0 {
		return -1, 0
	}
	if idx > 0 && b[idx-1] == 0x00 {
		return idx - 1, 4
	}
	return idx, 3
}
