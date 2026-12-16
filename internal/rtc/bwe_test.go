package rtc

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
)

func TestSendMeterRate(t *testing.T) {
	var m sendMeter
	start := time.Unix(0, 0)
	if m.rate(start) != 0 {
		t.Fatal("first sample has no rate")
	}
	m.total.Add(1_000_000) // 8 Mbit in one second
	if got := m.rate(start.Add(time.Second)); got != 8_000_000 {
		t.Fatalf("rate = %d, want 8000000", got)
	}
	// A short interval keeps the previous figure.
	m.total.Add(1)
	if got := m.rate(start.Add(time.Second + 10*time.Millisecond)); got != 8_000_000 {
		t.Fatalf("short interval rate = %d", got)
	}
	// Half a window of silence halves it.
	if got := m.rate(start.Add(time.Second + 500*time.Millisecond)); got > 4_100_000 || got < 3_900_000 {
		t.Fatalf("blended rate = %d, want about 4000000", got)
	}
}

// shapedConn delivers SRTP media no faster than bps, like a bottleneck
// router: arrivals queue in the socket buffer, so delay grows with overuse
// and the viewer's transport-cc feedback carries it back to the host.
type shapedConn struct {
	net.PacketConn
	bps  float64
	mu   sync.Mutex
	next time.Time
}

func (c *shapedConn) ReadFrom(b []byte) (int, net.Addr, error) {
	n, addr, err := c.PacketConn.ReadFrom(b)
	if err != nil || n < 12 || b[0]>>6 != 2 || (b[1] >= 192 && b[1] <= 223) {
		return n, addr, err
	}
	c.mu.Lock()
	now := time.Now()
	if c.next.Before(now) {
		c.next = now
	}
	c.next = c.next.Add(time.Duration(float64(n*8) / c.bps * float64(time.Second)))
	wait := time.Until(c.next)
	c.mu.Unlock()
	time.Sleep(wait)
	return n, addr, err
}

// The estimate that steers the encoder must find a link slower than the
// sender: 6 Mbit/s of video into a 2 Mbit/s bottleneck.
func TestSendSideEstimateFindsBottleneck(t *testing.T) {
	if testing.Short() {
		t.Skip("streams video for several seconds")
	}
	const capBps = 2_000_000
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	hostMgr := NewManager(ManagerConfig{})
	hostMgr.SetPreferredVideoCodec("h264")
	t.Cleanup(func() { _ = hostMgr.Close() })

	sock, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	_ = sock.SetReadBuffer(256 << 10)
	mux := webrtc.NewICEUDPMux(nil, &shapedConn{PacketConn: sock, bps: capBps})
	t.Cleanup(func() { _ = mux.Close() })
	var se webrtc.SettingEngine
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	se.SetICEUDPMux(mux)
	var me webrtc.MediaEngine
	if err := me.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	var ir interceptor.Registry
	if err := webrtc.RegisterDefaultInterceptors(&me, &ir); err != nil {
		t.Fatal(err)
	}
	api := webrtc.NewAPI(webrtc.WithMediaEngine(&me), webrtc.WithInterceptorRegistry(&ir), webrtc.WithSettingEngine(se))
	viewer, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = viewer.Close() })
	if _, err := viewer.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	if _, err := viewer.CreateDataChannel(string(ChannelControl), nil); err != nil {
		t.Fatal(err)
	}
	connected := make(chan struct{})
	var once sync.Once
	viewer.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		if s == webrtc.PeerConnectionStateConnected {
			once.Do(func() { close(connected) })
		}
	})
	viewer.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			if _, _, err := remote.ReadRTP(); err != nil {
				return
			}
		}
	})
	gather := func(pc *webrtc.PeerConnection) string {
		select {
		case <-webrtc.GatheringCompletePromise(pc):
			return pc.LocalDescription().SDP
		case <-ctx.Done():
			t.Fatal("ICE gathering timed out")
			return ""
		}
	}
	offer, err := viewer.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := viewer.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	const room, peer = "rm_bwe_cap", "p_viewer"
	if _, err := hostMgr.HandleOffer(ctx, room, peer, gather(viewer)); err != nil {
		t.Fatal(err)
	}
	host := hostMgr.getPeer(room, peer)
	if err := viewer.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: gather(host.pc)}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-connected:
	case <-ctx.Done():
		t.Fatal("viewer did not connect")
	}

	// 25 KB a frame at 30 fps is about 6 Mbit/s.
	epoch := time.Now()
	lowest := 0
	for frame := 0; frame < 30*12; frame++ {
		key := frame%120 == 0
		au := buildSynthetic4KH264Frame(time.Since(epoch).Nanoseconds(), key, 25*1024)
		hostMgr.BroadcastVideoFrame("h264", au, 33*time.Millisecond, key)
		time.Sleep(33 * time.Millisecond)
		if est := host.SendEstimateKbps(); est > 0 && (lowest == 0 || est < lowest) {
			lowest = est
		}
		if lowest > 0 && lowest < capBps/1000 {
			t.Logf("estimate %d kbps after %.1f s at a %d kbps bottleneck", lowest, time.Since(epoch).Seconds(), capBps/1000)
			return
		}
	}
	t.Fatalf("estimate never fell below the %d kbps bottleneck (lowest %d kbps)", capBps/1000, lowest)
}
