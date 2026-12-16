package rtc

// rtpSeqWindowSize is how many recent sequence numbers rtpSeqWindow
// remembers: well over a second of 4K video.
const rtpSeqWindowSize = 1024

// rtpSeqWindow tells a packet forwarded for the first time from a copy of
// one already forwarded.
//
// A browser probes for bandwidth by sending recent packets again as padding
// (over RTX, which pion unwraps). Forwarded, each copy is a duplicate to the
// subscriber: SRTP replay protection drops it before transport-wide feedback
// sees it, so feedback reports it missing, and copies waste the link.
// A retransmission of a packet the host never received still passes.
type rtpSeqWindow struct {
	started bool
	highest uint16
	seen    [rtpSeqWindowSize / 64]uint64
}

// first records seq and reports whether it had not been seen.
func (w *rtpSeqWindow) first(seq uint16) bool {
	diff := int16(seq - w.highest) //nolint:gosec // wraps on purpose
	switch {
	case !w.started || diff <= -rtpSeqWindowSize:
		// The first packet, or a jump far back: the stream restarted.
		w.started = true
		w.highest = seq
		w.seen = [rtpSeqWindowSize / 64]uint64{}
	case diff > 0:
		if diff >= rtpSeqWindowSize {
			w.seen = [rtpSeqWindowSize / 64]uint64{}
		} else {
			for s := w.highest + 1; s != seq; s++ {
				w.clear(s)
			}
		}
		w.highest = seq
	case w.has(seq):
		return false
	}
	w.set(seq)
	return true
}

func (w *rtpSeqWindow) has(seq uint16) bool {
	i := int(seq) % rtpSeqWindowSize
	return w.seen[i/64]&(1<<(i%64)) != 0
}

func (w *rtpSeqWindow) set(seq uint16) {
	i := int(seq) % rtpSeqWindowSize
	w.seen[i/64] |= 1 << (i % 64)
}

func (w *rtpSeqWindow) clear(seq uint16) {
	i := int(seq) % rtpSeqWindowSize
	w.seen[i/64] &^= 1 << (i % 64)
}
