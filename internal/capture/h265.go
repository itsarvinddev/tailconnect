package capture

import (
	"bytes"
	"errors"
	"io"
	"time"
)

// H265Reader splits Annex-B HEVC into access units. It shares the bounded,
// incremental NAL scanner with H264Reader, but interprets HEVC's two-byte NAL
// header and first_slice_segment_in_pic_flag independently.
const h265MaxAccessUnitBytes = 8 * 1024 * 1024

type H265Reader struct {
	nals       *H264Reader
	codecLabel string
	sets       [3][]byte // VPS, SPS, PPS
}

func NewH265Reader(r io.Reader) *H265Reader {
	return NewH265ReaderWithCodec(r, "h265")
}

func NewH265ReaderWithCodec(r io.Reader, codec string) *H265Reader {
	if codec != "h265_hdr" {
		codec = "h265"
	}
	nals := NewH264Reader(r)
	nals.maxNALBytes = h265MaxAccessUnitBytes
	return &H265Reader{nals: nals, codecLabel: codec}
}

func (h *H265Reader) NextFrame(displayID string, duration time.Duration) (VideoFrame, error) {
	var au bytes.Buffer
	var vcl, key bool
	var inline [3]bool
	for {
		nal, err := h.nals.nextNAL()
		if err != nil {
			if errors.Is(err, io.EOF) && vcl {
				break
			}
			return VideoFrame{}, err
		}
		if len(nal) == 0 {
			continue
		}
		if len(nal) < 2 || nal[0]&0x80 != 0 || nal[1]&7 == 0 {
			return VideoFrame{}, errors.New("invalid HEVC NAL header")
		}
		typ := (nal[0] >> 1) & 0x3f
		isVCL := typ <= 31
		if isVCL && len(nal) < 3 {
			return VideoFrame{}, errors.New("truncated HEVC slice")
		}
		// Parameter sets, prefix SEI and AUD belong to the next access unit.
		if vcl && ((isVCL && nal[2]&0x80 != 0) || (typ >= 32 && typ <= 35) || typ == 39) {
			h.nals.savedNAL = append(h.nals.savedNAL[:0], nal...)
			break
		}
		if typ >= 32 && typ <= 34 {
			i := typ - 32
			h.sets[i] = append(h.sets[i][:0], nal...)
			inline[i] = true
		}
		if isVCL {
			vcl = true
			key = key || (typ >= 16 && typ <= 23) // IRAP, including IDR and CRA
		}
		if au.Len()+len(nal)+4 > h265MaxAccessUnitBytes {
			return VideoFrame{}, errors.New("HEVC access unit exceeds safety limit")
		}
		au.Write(annexBStartCode4)
		au.Write(nal)
	}
	data := au.Bytes()
	if key {
		var prefix bytes.Buffer
		for i, set := range h.sets {
			if !inline[i] && len(set) > 0 {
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

type encodedFrameReader interface {
	NextFrame(string, time.Duration) (VideoFrame, error)
}

func newAnnexBFrameReader(r io.Reader, codec string) encodedFrameReader {
	if codec == "h265" || codec == "h265_hdr" {
		return NewH265ReaderWithCodec(r, codec)
	}
	return NewH264Reader(r)
}
