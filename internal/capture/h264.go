package capture

import (
	"bytes"
	"errors"
	"io"
	"time"
)

const (
	h264MaxAccessUnitBytes = 4 * 1024 * 1024
	h264ReadChunkBytes     = 32 * 1024
	h264InitialBufCap      = 64 * 1024
	annexBMaxEmptyReads    = 100

	h264NALTypeMask    = 0x1F
	h264NALNonIDRSlice = 1
	h264NALIDRSlice    = 5
	h264NALSEI         = 6
	h264NALSPS         = 7
	h264NALPPS         = 8
	h264NALAUD         = 9

	// ITU-T H.264 encodes Exp-Golomb first_mb_in_slice == 0 as leading bit 0x80 at byte 1 of a VCL NAL.
	h264FirstMBZeroBit = 0x80
)

var (
	annexBStartCode3 = []byte{0x00, 0x00, 0x01}
	annexBStartCode4 = []byte{0x00, 0x00, 0x00, 0x01}
)

type annexBScanner struct {
	r           io.Reader
	readErr     error
	buf         []byte
	off         int
	end         int
	eof         bool
	maxNALBytes int
}

func newAnnexBScanner(r io.Reader, maxNALBytes int) annexBScanner {
	return annexBScanner{
		r:           r,
		buf:         make([]byte, h264InitialBufCap),
		maxNALBytes: maxNALBytes,
	}
}

type H264Reader struct {
	scanner annexBScanner
	sps     []byte
	pps     []byte
}

func NewH264Reader(r io.Reader) *H264Reader {
	return &H264Reader{
		scanner: newAnnexBScanner(r, h264MaxAccessUnitBytes),
	}
}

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
			header, err := h.scanner.peekNextHeader(2)
			if err != nil {
				return VideoFrame{}, err
			}
			if len(header) == 0 || startsH264Frame(header) {
				break
			}
		}
		err := h.scanner.readNextNAL(func(nal []byte) error {
			if len(nal) == 0 {
				return nil
			}
			nalType := nal[0] & h264NALTypeMask
			if nalType == h264NALAUD {
				return nil
			}
			if au.Len()+len(nal)+len(annexBStartCode4) > h264MaxAccessUnitBytes {
				return errors.New("h264 access unit exceeds safety limit")
			}
			switch nalType {
			case h264NALSPS:
				h.sps = append(h.sps[:0], nal...)
				hasInlineSPS = true
			case h264NALPPS:
				h.pps = append(h.pps[:0], nal...)
				hasInlinePPS = true
			case h264NALIDRSlice, h264NALNonIDRSlice:
				isKeyFrame = isKeyFrame || nalType == h264NALIDRSlice
				hasVCL = true
			}
			au.Grow(len(nal) + len(annexBStartCode4))
			au.Write(annexBStartCode4)
			au.Write(nal)
			return nil
		})
		if err != nil {
			if errors.Is(err, io.EOF) && hasVCL {
				break
			}
			return VideoFrame{}, err
		}
	}

	return h.finalizeFrame(displayID, frameDuration, au.Bytes(), isKeyFrame, hasInlineSPS, hasInlinePPS)
}

func startsH264Frame(header []byte) bool {
	switch header[0] & h264NALTypeMask {
	case h264NALSEI, h264NALSPS, h264NALPPS, h264NALAUD:
		return true
	case h264NALIDRSlice, h264NALNonIDRSlice:
		return len(header) > 1 && header[1]&h264FirstMBZeroBit != 0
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
			capLen += len(h.sps) + len(annexBStartCode4)
		}
		if needPPS {
			capLen += len(h.pps) + len(annexBStartCode4)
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

func (s *annexBScanner) peekNextHeader(size int) ([]byte, error) {
	if s.off == s.end {
		return nil, nil
	}
	startIdx, scLen := findAnnexBStartCode(s.buf[s.off:s.end])
	if startIdx < 0 {
		return nil, nil
	}
	for s.end-s.off < startIdx+scLen+size && !s.eof {
		if err := s.fillMore(); err != nil {
			return nil, err
		}
		startIdx, scLen = findAnnexBStartCode(s.buf[s.off:s.end])
		if startIdx < 0 {
			return nil, nil
		}
	}
	start := s.off + startIdx + scLen
	return s.buf[start:min(start+size, s.end)], nil
}

func (s *annexBScanner) readNextNAL(visit func(nal []byte) error) error {
	for {
		avail := s.buf[s.off:s.end]
		startIdx, scLen := findAnnexBStartCode(avail)
		if startIdx >= 0 {
			s.off += startIdx + scLen
			break
		}
		if s.eof {
			return io.EOF
		}
		if len(avail) > len(annexBStartCode3) {
			s.off = s.end - len(annexBStartCode3)
		}
		if err := s.fillMore(); err != nil {
			return err
		}
	}

	scanRel := 0
	for {
		avail := s.buf[s.off:s.end]
		if scanRel < len(avail) {
			nextIdx, _ := findAnnexBStartCode(avail[scanRel:])
			if nextIdx >= 0 {
				nalEnd := scanRel + nextIdx
				nal := avail[:nalEnd]
				s.off += nalEnd
				return visit(nal)
			}
			if len(avail) > len(annexBStartCode3) {
				scanRel = len(avail) - len(annexBStartCode3)
			}
		}

		if s.eof {
			if s.off == s.end {
				return io.EOF
			}
			nal := s.buf[s.off:s.end]
			s.off = 0
			s.end = 0
			return visit(nal)
		}

		if len(avail) >= s.maxNALBytes {
			return errors.New("Annex-B NAL exceeds safety limit")
		}
		if err := s.fillMore(); err != nil {
			return err
		}
	}
}

func (s *annexBScanner) fillMore() error {
	if s.off == s.end {
		s.off = 0
		s.end = 0
	} else if s.off > 0 && (len(s.buf)-s.end < h264ReadChunkBytes || s.off >= len(s.buf)/2) {
		n := copy(s.buf, s.buf[s.off:s.end])
		s.off = 0
		s.end = n
	}

	if len(s.buf)-s.end < h264ReadChunkBytes && len(s.buf) < s.maxNALBytes {
		grown := make([]byte, min(2*len(s.buf)+h264ReadChunkBytes, s.maxNALBytes))
		copy(grown, s.buf[:s.end])
		s.buf = grown
	}

	for range annexBMaxEmptyReads {
		if s.readErr != nil {
			if errors.Is(s.readErr, io.EOF) {
				s.eof = true
				return nil
			}
			return s.readErr
		}
		var n int
		n, s.readErr = s.r.Read(s.buf[s.end:])
		if n > 0 {
			s.end += n
			return nil
		}
	}
	return io.ErrNoProgress
}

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
