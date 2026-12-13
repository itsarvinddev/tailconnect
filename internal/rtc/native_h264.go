package rtc

import (
	"bytes"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
)

// Most screen frames end in a single large slice. Pion allocates one payload
// and one RTP packet per fragment. Keep one bounded workspace per native
// H.264 source. A slow viewer can pin it, but cannot block the next frame.
const maxReusableH264 = 320 << 10

type h264Workspace struct {
	busy    atomic.Bool
	users   atomic.Int32
	data    []byte
	packets []rtp.Packet
	list    []*rtp.Packet
}

// The producer owns a reference while dispatching. A writer releases its
// reference only after WriteRTP returns, or if its queued frame is dropped.
// Pion keeps its own private copy of packets needed for retransmission.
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

const h264PayloadMTU = videoMTU - 12

// Pion holds SPS and PPS slices until both arrive. Give it only owned
// parameter bytes so a split pair cannot pin a large frame or read a
// capture buffer that has already been reused. Keep Pion responsible for
// STAP-A aggregation and packetization of the individual NAL units.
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
			nal = nal[:len(nal)-1] // four-byte start code
		}
		if len(nal) == 0 {
			continue
		}
		switch nal[0] & 31 {
		case 7, 8:
			// Even one MTU of parameter bytes cannot fit in a STAP-A.
			// Pion discards the oversized pair when the next slice arrives.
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

// Find a terminal Annex B slice. Limit prefix work and keep multi-slice,
// non-Annex-B and unusual input on the regular packetizer.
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
		switch data[pos] & 31 {
		case 1, 5:
			if bytes.Index(data[pos+1:], startCode) < 0 {
				return pos
			}
			return -1
		case 6, 7, 8, 9:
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

// Manager.videoMu serializes producers. Truncate only the terminal slice to
// its NAL header so Pion handles SPS/PPS aggregation, SEI, timestamps and the
// first sequence number exactly as usual. Expand that final packet into
// RFC 6184 FU-A fragments on the same sequencer.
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
	const chunk = h264PayloadMTU - 2
	src := nal[1:]
	count := (len(src) + chunk - 1) / chunk
	prefix := len(head) - 1
	need := len(src) + 2*count
	if cap(w.data) < need {
		// A stream of slightly larger slices should not replace the entire
		// buffer on every frame. Bound growth by the encoded frame limit.
		const maxBytes = maxReusableH264 + 2*((maxReusableH264+chunk-1)/chunk)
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
		payload := dst[: n+2 : n+2]
		payload[0] = nal[0]&0x60 | 28
		payload[1] = nal[0] & 31
		if i == 0 {
			payload[1] |= 0x80
		} else {
			hdr.SequenceNumber = seq.NextSequenceNumber()
		}
		hdr.Marker = i == count-1
		if hdr.Marker {
			payload[1] |= 0x40
		}
		copy(payload[2:], src[:n])
		p := &w.packets[i]
		p.Header = hdr
		p.Payload = payload
		w.list[prefix+i] = p
		src = src[n:]
		dst = dst[n+2:]
	}
}
