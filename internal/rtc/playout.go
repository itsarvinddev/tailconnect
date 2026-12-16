package rtc

import (
	"strings"
	"sync/atomic"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// playoutDelayURI is the RTP header extension that bounds how long a receiver
// may hold a frame before showing it. A browser that receives min = max = 0
// renders each frame as soon as it is decoded, without the smoothing buffer.
const playoutDelayURI = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"

// playoutDelay is an interceptor that asks the viewer for zero playout delay
// on the shared screen once the viewer opted in. Only Chromium opts in:
// WebKit's receiver drops multi-packet H.264 frames at zero delay. Meeting
// cameras keep their buffer, which also holds video back for lip sync.
type playoutDelay struct {
	interceptor.NoOp
	enabled atomic.Bool
	screen  atomic.Uint32 // SSRC of the screen video sender
}

// setScreenSender records which sender carries the shared screen.
func (p *playoutDelay) setScreenSender(sender *webrtc.RTPSender) {
	if p == nil || sender == nil {
		return
	}
	if enc := sender.GetParameters().Encodings; len(enc) > 0 {
		p.screen.Store(uint32(enc[0].SSRC))
	}
}

type playoutDelayFactory struct{ p *playoutDelay }

func (f playoutDelayFactory) NewInterceptor(string) (interceptor.Interceptor, error) {
	return f.p, nil
}

// zeroPlayoutDelay is min = 0, max = 0 in the extension's 3-byte form.
var zeroPlayoutDelay, _ = rtp.PlayoutDelayExtension{}.Marshal()

func (p *playoutDelay) BindLocalStream(info *interceptor.StreamInfo, writer interceptor.RTPWriter) interceptor.RTPWriter {
	var id uint8
	for _, ext := range info.RTPHeaderExtensions {
		if ext.URI == playoutDelayURI {
			id = uint8(ext.ID) //nolint:gosec // extension IDs are 1-14
		}
	}
	if id == 0 || !strings.HasPrefix(strings.ToLower(info.MimeType), "video/") {
		return writer
	}
	return interceptor.RTPWriterFunc(func(header *rtp.Header, payload []byte, attr interceptor.Attributes) (int, error) {
		if p.enabled.Load() && header.SSRC == p.screen.Load() {
			_ = header.SetExtension(id, zeroPlayoutDelay)
		}
		return writer.Write(header, payload, attr)
	})
}

// Close does nothing: the session owns the interceptor.
func (p *playoutDelay) Close() error { return nil }

// SetLowLatencyPlayout asks this viewer's browser to show frames as soon as
// they are decoded (true) or with its usual smoothing (false).
func (s *PionPeerSession) SetLowLatencyPlayout(on bool) {
	if s != nil && s.playout != nil {
		s.playout.enabled.Store(on)
	}
}
