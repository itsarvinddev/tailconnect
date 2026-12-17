package rtc

const rtpSeqWindowSize = 1024

// Browsers probe bandwidth by resending recent packets over RTX, which Pion unwraps; forwarding duplicates causes subscriber SRTP replay protection to drop them before TWCC sees them.
type rtpSeqWindow struct {
	started bool
	highest uint16
	seen    [rtpSeqWindowSize / 64]uint64
}

func (w *rtpSeqWindow) first(seq uint16) bool {
	diff := int16(seq - w.highest)
	switch {
	case !w.started || diff <= -rtpSeqWindowSize:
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
