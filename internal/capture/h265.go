package capture

import (
	"bytes"
	"errors"
	"io"
	"time"
)

const (
	h265MaxAccessUnitBytes   = 8 * 1024 * 1024
	h265NALTypeMask          = 0x3F
	h265NALIRAPMin           = 16
	h265NALIRAPMax           = 23
	h265NALVCLMax            = 31
	h265NALVPS               = 32
	h265NALSPS               = 33
	h265NALPPS               = 34
	h265NALAUD               = 35
	h265NALPrefixSEI         = 39
	h265ParamSetCount        = h265NALPPS - h265NALVPS + 1
	h265FirstSliceSegmentBit = 0x80
)

type H265Reader struct {
	scanner    annexBScanner
	codecLabel string
	paramSets  [h265ParamSetCount][]byte
}

func NewH265Reader(r io.Reader) *H265Reader {
	return NewH265ReaderWithCodec(r, "h265")
}

func NewH265ReaderWithCodec(r io.Reader, codec string) *H265Reader {
	if codec != "h265_hdr" {
		codec = "h265"
	}
	return &H265Reader{
		scanner:    newAnnexBScanner(r, h265MaxAccessUnitBytes),
		codecLabel: codec,
	}
}

func (h *H265Reader) NextFrame(displayID string, duration time.Duration) (VideoFrame, error) {
	var au bytes.Buffer
	var vcl, key bool
	var inline [h265ParamSetCount]bool
	for {
		if vcl {
			header, err := h.scanner.peekNextHeader(3)
			if err != nil {
				return VideoFrame{}, err
			}
			if len(header) == 0 || startsH265Frame(header) {
				break
			}
		}
		err := h.scanner.readNextNAL(func(nal []byte) error {
			if len(nal) == 0 {
				return nil
			}
			if len(nal) < 2 || nal[0]&0x80 != 0 || nal[1]&7 == 0 {
				return errors.New("invalid HEVC NAL header")
			}
			typ := (nal[0] >> 1) & h265NALTypeMask
			isVCL := typ <= h265NALVCLMax
			if isVCL && len(nal) < 3 {
				return errors.New("truncated HEVC slice")
			}
			if au.Len()+len(nal)+len(annexBStartCode4) > h265MaxAccessUnitBytes {
				return errors.New("HEVC access unit exceeds safety limit")
			}
			if typ >= h265NALVPS && typ <= h265NALPPS {
				i := typ - h265NALVPS
				h.paramSets[i] = append(h.paramSets[i][:0], nal...)
				inline[i] = true
			}
			if isVCL {
				vcl = true
				key = key || (typ >= h265NALIRAPMin && typ <= h265NALIRAPMax)
			}
			au.Grow(len(nal) + len(annexBStartCode4))
			au.Write(annexBStartCode4)
			au.Write(nal)
			return nil
		})
		if err != nil {
			if errors.Is(err, io.EOF) && vcl {
				break
			}
			return VideoFrame{}, err
		}
	}
	data := au.Bytes()
	if key {
		var prefix bytes.Buffer
		for i, set := range h.paramSets {
			if !inline[i] && len(set) > 0 {
				if prefix.Len()+len(annexBStartCode4)+len(set)+len(data) > h265MaxAccessUnitBytes {
					return VideoFrame{}, errors.New("HEVC access unit exceeds safety limit")
				}
				prefix.Write(annexBStartCode4)
				prefix.Write(set)
			}
		}
		if prefix.Len() > 0 {
			prefix.Write(data)
			data = prefix.Bytes()
		}
	}
	label := h.codecLabel
	if label == "" {
		label = "h265"
	}
	return VideoFrame{DisplayID: displayID, Timestamp: time.Now(), Duration: duration, KeyFrame: key, Codec: label, Data: data}, nil
}

func startsH265Frame(header []byte) bool {
	typ := (header[0] >> 1) & h265NALTypeMask
	return (typ <= h265NALVCLMax && len(header) >= 3 && header[2]&h265FirstSliceSegmentBit != 0) ||
		(typ >= h265NALVPS && typ <= h265NALAUD) || typ == h265NALPrefixSEI
}

type encodedFrameReader interface {
	NextFrame(string, time.Duration) (VideoFrame, error)
}

func newAnnexBFrameReader(r io.Reader, codec string) encodedFrameReader {
	if codec == "h265" || codec == "h265_hdr" {
		return NewH265ReaderWithCodec(r, codec)
	}
	return NewH264Reader(r)
}
