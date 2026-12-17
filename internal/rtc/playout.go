package rtc

import (
	"math"
	"strings"
	"sync/atomic"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

const playoutDelayURI = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"

// WebRTC playout-delay min=max=0 disables browser jitter buffering, so keep it opt-in per viewer because WebKit drops multi-packet H.264 frames at zero delay.
type playoutDelay struct {
	interceptor.NoOp
	enabled    atomic.Bool
	screenSSRC atomic.Uint32
}

func (p *playoutDelay) setScreenSender(sender *webrtc.RTPSender) {
	if p == nil || sender == nil {
		return
	}
	if enc := sender.GetParameters().Encodings; len(enc) > 0 {
		p.screenSSRC.Store(uint32(enc[0].SSRC))
	}
}

type playoutDelayFactory struct{ p *playoutDelay }

func (f playoutDelayFactory) NewInterceptor(string) (interceptor.Interceptor, error) {
	return f.p, nil
}

var zeroPlayoutDelay, _ = rtp.PlayoutDelayExtension{}.Marshal()

func (p *playoutDelay) BindLocalStream(info *interceptor.StreamInfo, writer interceptor.RTPWriter) interceptor.RTPWriter {
	var id uint8
	for _, ext := range info.RTPHeaderExtensions {
		if ext.URI == playoutDelayURI && ext.ID > 0 && ext.ID <= math.MaxUint8 {
			id = uint8(ext.ID)
		}
	}
	if id == 0 || !strings.HasPrefix(strings.ToLower(info.MimeType), "video/") {
		return writer
	}
	return interceptor.RTPWriterFunc(func(header *rtp.Header, payload []byte, attr interceptor.Attributes) (int, error) {
		if p.enabled.Load() && header.SSRC == p.screenSSRC.Load() {
			_ = header.SetExtension(id, zeroPlayoutDelay)
		}
		return writer.Write(header, payload, attr)
	})
}

func (s *PionPeerSession) SetLowLatencyPlayout(on bool) {
	if s != nil && s.playout != nil {
		s.playout.enabled.Store(on)
	}
}
