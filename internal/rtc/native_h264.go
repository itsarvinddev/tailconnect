package rtc

import (
	"bytes"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
)

const (
	maxReusableH264   = 320 << 10
	rtpHeaderSize     = 12
	h264PayloadMTU    = videoMTU - rtpHeaderSize
	h264NALTypeMask   = 0x1F
	h264NALNRIMask    = 0x60
	h264NALNonIDR     = 1
	h264NALIDR        = 5
	h264NALSEI        = 6
	h264NALSPS        = 7
	h264NALPPS        = 8
	h264NALAUD        = 9
	h264NALFUA        = 28
	h264FUAStartBit   = 0x80
	h264FUAEndBit     = 0x40
	h264FUAHeaderSize = 2
)

type h264Workspace struct {
	busy    atomic.Bool
	users   atomic.Int32
	data    []byte
	packets []rtp.Packet
	list    []*rtp.Packet
}

// Pion TrackLocalStaticRTP and its NACK responder copy packet bytes before WriteRTP returns, so reusing w.data once all writers finish is safe.
func (w *h264Workspace) release() {
	if w != nil && w.users.Add(-1) == 0 {
		clear(w.data)
		clear(w.list)
		w.busy.Store(false)
	}
}

func newVideoSource(codec string) *videoSource {
	seq := rtp.NewRandomSequencer()
	s := &videoSource{packetizer: videoPacketizerWithSequencer(codec, seq)}
	if codec == "h264" {
		s.seq = seq
	}
	return s
}

// Pion H264Payloader retains SPS/PPS slice references across Payload calls for STAP-A aggregation, so clone parameter NALs to avoid pinning or aliasing reused capture buffers.
type h264Payloader struct{ pion codecs.H264Payloader }

func (p *h264Payloader) Payload(mtu uint16, data []byte) [][]byte {
	start := []byte{0, 0, 1}
	if _, rest, ok := bytes.Cut(data, start); ok {
		data = rest
	}
	var out [][]byte
	for len(data) > 0 {
		nal, rest, more := bytes.Cut(data, start)
		data = rest
		if more && len(nal) > 0 && nal[len(nal)-1] == 0 {
			nal = nal[:len(nal)-1]
		}
		if len(nal) == 0 {
			continue
		}
		switch nal[0] & h264NALTypeMask {
		case h264NALSPS, h264NALPPS:
			// STAP-A cannot exceed one MTU, and Pion discards oversized SPS/PPS pairs when the next slice arrives.
			nal = bytes.Clone(nal[:min(len(nal), int(mtu))])
		}
		part := p.pion.Payload(mtu, nal)
		if len(out) == 0 {
			out = part
		} else {
			out = append(out, part...)
		}
	}
	return out
}

func finalH264Slice(data []byte) int {
	if len(data) <= h264PayloadMTU || len(data) > maxReusableH264 {
		return -1
	}
	startCode := []byte{0, 0, 1}
	first := bytes.Index(data, startCode)
	if first < 0 || first > 1 || first == 1 && data[0] != 0 {
		return -1
	}
	pos := first + 3
	for pos <= h264PayloadMTU && len(data)-pos > h264PayloadMTU {
		switch data[pos] & h264NALTypeMask {
		case h264NALNonIDR, h264NALIDR:
			if bytes.Index(data[pos+1:], startCode) < 0 {
				return pos
			}
			return -1
		case h264NALSEI, h264NALSPS, h264NALPPS, h264NALAUD:
			next := bytes.Index(data[pos+1:], startCode)
			if next < 0 {
				return -1
			}
			pos += next + 4
		default:
			return -1
		}
	}
	return -1
}

func (s *videoSource) packetize(data []byte, duration time.Duration) ([]*rtp.Packet, *h264Workspace) {
	if s.seq != nil && !s.workspace.busy.Load() {
		if start := finalH264Slice(data); start >= 0 {
			head := packetizeVideo(s.packetizer, &s.lastSampleAt, data[:start+1], duration)
			if len(head) == 0 {
				return nil, nil
			}
			w := &s.workspace
			w.busy.Store(true)
			w.users.Store(1)
			w.fragment(s.seq, head, data[start:])
			return w.list, w
		}
	}
	return packetizeVideo(s.packetizer, &s.lastSampleAt, data, duration), nil
}

func (w *h264Workspace) fragment(seq rtp.Sequencer, head []*rtp.Packet, nal []byte) {
	const chunk = h264PayloadMTU - h264FUAHeaderSize
	src := nal[1:]
	count := (len(src) + chunk - 1) / chunk
	prefix := len(head) - 1
	need := len(src) + h264FUAHeaderSize*count
	if cap(w.data) < need {
		const maxBytes = maxReusableH264 + h264FUAHeaderSize*((maxReusableH264+chunk-1)/chunk)
		w.data = make([]byte, need, min(maxBytes, max(need, 2*cap(w.data))))
	}
	if cap(w.packets) < count {
		w.packets = make([]rtp.Packet, count)
	}
	if cap(w.list) < prefix+count {
		w.list = make([]*rtp.Packet, prefix+count)
	}
	w.data = w.data[:need]
	w.packets = w.packets[:count]
	w.list = w.list[:prefix+count]
	copy(w.list, head[:prefix])
	hdr := head[prefix].Header
	dst := w.data
	for i := range count {
		n := min(len(src), chunk)
		payload := dst[: n+h264FUAHeaderSize : n+h264FUAHeaderSize]
		payload[0] = nal[0]&h264NALNRIMask | h264NALFUA
		payload[1] = nal[0] & h264NALTypeMask
		if i == 0 {
			payload[1] |= h264FUAStartBit
		} else {
			hdr.SequenceNumber = seq.NextSequenceNumber()
		}
		hdr.Marker = i == count-1
		if hdr.Marker {
			payload[1] |= h264FUAEndBit
		}
		copy(payload[h264FUAHeaderSize:], src[:n])
		p := &w.packets[i]
		p.Header = hdr
		p.Payload = payload
		w.list[prefix+i] = p
		src = src[n:]
		dst = dst[n+h264FUAHeaderSize:]
	}
}
