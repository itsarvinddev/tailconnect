package rtc

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/logging"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media/samplebuilder"
)

const (
	wanIDRInterval    = 60
	wanMediaDelay     = 65 * time.Millisecond
	wanMediaJitter    = 12 * time.Millisecond
	wanFeedbackDelay  = 35 * time.Millisecond
	wanFeedbackJitter = 7 * time.Millisecond
)

// Delay encrypted media or feedback between Pion and its UDP socket. Keeping a FIFO
// of delivery times adds propagation delay once per datagram without imposing
// a delay *between* packets or blocking the production video writer.
type delayedDatagram struct {
	data []byte
	to   net.Addr
	due  time.Time
}

type impairedMediaConn struct {
	net.PacketConn
	delay, jitter time.Duration
	feedback      bool
	firstNACK     chan time.Time
	dropFirstNACK atomic.Bool
	sent          atomic.Int32
	rtxSent       atomic.Int32
	queue         chan delayedDatagram
	done          <-chan struct{}
	burst         int
	dropped       chan uint16
}

func newImpairedConn(t *testing.T, delay, jitter time.Duration, feedback bool, drops int) *impairedMediaConn {
	return &impairedMediaConn{
		delay: delay, jitter: jitter, feedback: feedback,
		queue: make(chan delayedDatagram, 512), done: t.Context().Done(),
		burst: 2, dropped: make(chan uint16, drops), firstNACK: make(chan time.Time, 1),
	}
}

func (c *impairedMediaConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	// The first SRTP/SRTCP header stays visible. Leave ICE, DTLS and SCTP
	// traffic untouched so the selected candidate pair measures the real path.
	if len(b) < 12 || b[0]>>6 != 2 {
		return c.PacketConn.WriteTo(b, addr)
	}
	rtcp := b[1] >= 192 && b[1] <= 223
	if rtcp != c.feedback || (!rtcp && b[1]&0x7f < 96) {
		return c.PacketConn.WriteTo(b, addr)
	}
	now := time.Now()
	if rtcp && b[1] == 205 && b[0]&31 == 1 { // Generic NACK
		select {
		case c.firstNACK <- now:
		default:
		}
		if c.dropFirstNACK.CompareAndSwap(true, false) {
			return len(b), nil
		}
	}
	select {
	case c.queue <- delayedDatagram{bytes.Clone(b), addr, now.Add(c.delay)}:
		return len(b), nil
	case <-c.done:
		return 0, net.ErrClosed
	}
}

// Use a repeatable delay pattern per access unit or feedback message.
// A FIFO preserves packet order within a frame, including overlapping bursts.
func (c *impairedMediaConn) variation(index int) time.Duration {
	pattern := [...]time.Duration{0, 1, -1, 0, -1, 1, 1, 0}
	return c.jitter * pattern[index%len(pattern)]
}

func (c *impairedMediaConn) forward(t *testing.T) {
	var primary uint32
	var frame, packet int
	for {
		select {
		case <-c.done:
			return
		case d := <-c.queue:
			time.Sleep(time.Until(d.due.Add(c.variation(frame))))
			ssrc := binary.BigEndian.Uint32(d.data[8:12])
			if !c.feedback && frame == 0 && packet == 0 {
				primary = ssrc
			}
			if c.feedback {
				frame++
			} else if ssrc == primary {
				packet++
				// Remove adjacent interior FU-A packets from each IDR.
				// Keeping SEI and marker intact catches marker-only tests.
				if frame%wanIDRInterval == 0 && packet >= 6 && packet < 6+c.burst {
					select {
					case c.dropped <- binary.BigEndian.Uint16(d.data[2:4]):
					default:
						t.Error("unexpected additional loss burst")
						return
					}
					continue
				}
				if d.data[1]&0x80 != 0 {
					frame++
					packet = 0
				}
			}
			if _, err := c.PacketConn.WriteTo(d.data, d.to); err != nil {
				if t.Context().Err() == nil {
					t.Error("could not forward encrypted datagram")
				}
				return
			}
			c.sent.Add(1)
			// This fixture negotiates one video source and its repair SSRC.
			// Count every wire retransmission before SRTP deduplicates it.
			if !c.feedback && ssrc != primary {
				c.rtxSent.Add(1)
			}
		}
	}
}

// Bind an explicit address and restrict remote ICE to the same class.
func impairedPeer(t *testing.T, ip net.IP, link *impairedMediaConn) *webrtc.PeerConnection {
	t.Helper()
	filter := TailnetIPFilter(false)
	if ip.IsLoopback() {
		filter = net.IP.IsLoopback
	}
	if ip.To4() == nil || !filter(ip) {
		t.Fatal("expected a loopback or tailnet IPv4 address")
	}
	var se webrtc.SettingEngine
	se.LoggerFactory = logging.NewDefaultLoggerFactory()
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	se.SetIncludeLoopbackCandidate(ip.IsLoopback())
	se.SetIPFilter(filter)
	se.SetRemoteIPFilter(filter)
	sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if err != nil {
		t.Fatal("cannot bind the requested test interface")
	}
	var conn net.PacketConn = sock
	if link == nil || (link.feedback && ip.IsLoopback()) {
		// A 256 KiB keyframe can exceed the default loopback receive
		// queue. Keep harness-induced losses separate from deliberate ones.
		if err := sock.SetReadBuffer(2 << 20); err != nil {
			_ = sock.Close()
			t.Fatal(err)
		}
	}
	if link != nil {
		link.PacketConn = sock
		conn = link
	}
	mux := webrtc.NewICEUDPMux(nil, conn)
	t.Cleanup(func() { _ = mux.Close() })
	if link != nil {
		var forwarding sync.WaitGroup
		forwarding.Go(func() { link.forward(t) })
		t.Cleanup(forwarding.Wait)
	}
	se.SetICEUDPMux(mux)
	// Use the deployed codec table and NACK/RTX configuration. Only the
	// ICE transport is replaced for the test.
	api, err := NewPionAPI(true)
	if err != nil {
		t.Fatal(err)
	}
	webrtc.WithSettingEngine(se)(api)
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	return pc
}

func impairedSender(t *testing.T, host *webrtc.PeerConnection) *Manager {
	t.Helper()
	track, _, err := newScreenVideoTrack("h264")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := host.AddTrack(track)
	if err != nil {
		t.Fatal(err)
	}
	peer := &PionPeerSession{videoSender: sender}
	peer.installVideoQueue(track, "h264", nil)
	t.Cleanup(peer.videoOut.Load().close)
	m := NewManager(ManagerConfig{})
	m.nativeTargets.Store(&[]*PionPeerSession{peer})
	return m
}

func impairedH264Loopback(t *testing.T, link, feedback *impairedMediaConn) (*Manager, <-chan *webrtc.TrackRemote) {
	t.Helper()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ip := net.IPv4(127, 0, 0, 1)
	host, viewer := impairedPeer(t, ip, link), impairedPeer(t, ip, feedback)
	m := impairedSender(t, host)
	remote := make(chan *webrtc.TrackRemote, 1)
	viewer.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) { remote <- track })
	connected := make(chan struct{}, 1)
	host.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		if state == webrtc.PeerConnectionStateConnected {
			connected <- struct{}{}
		}
	})
	deadline := time.After(8 * time.Second)
	signal := func(from, to *webrtc.PeerConnection, desc webrtc.SessionDescription) {
		t.Helper()
		ready := webrtc.GatheringCompletePromise(from)
		check(from.SetLocalDescription(desc))
		select {
		case <-ready:
			check(to.SetRemoteDescription(*from.LocalDescription()))
		case <-deadline:
			t.Fatal("loopback ICE gathering timed out")
		}
	}
	offer, err := host.CreateOffer(nil)
	check(err)
	signal(host, viewer, offer)
	answer, err := viewer.CreateAnswer(nil)
	check(err)
	signal(viewer, host, answer)
	select {
	case <-connected:
	case <-deadline:
		t.Fatal("loopback DTLS setup timed out")
	}

	return m, remote
}

// TAILASSIST_RTC_WAN_STRESS=1 go test ./internal/rtc -run TestPionLoopbackWAN -count=1 -v
func TestPionLoopbackWAN(t *testing.T) {
	count, delay := 12, 35*time.Millisecond
	if os.Getenv("TAILASSIST_RTC_WAN_STRESS") == "1" {
		count, delay = 300, 85*time.Millisecond
	}
	checkLoopbackRecovery(t, recoveryProfile{
		frames: count, media: delay, burst: 2,
		deltaBytes: 8 << 10, keyBytes: 64 << 10, window: 512,
	})
}

// Three 256 KiB IDRs and 48 KiB delta frames exercise multiple turns of
// the retransmission cache. Drop two adjacent packets from each IDR.
func TestPionLoopbackHighBitrateRecovery(t *testing.T) {
	checkLoopbackRecovery(t, recoveryProfile{
		frames: 125, media: 85 * time.Millisecond, burst: 2,
		deltaBytes: 48 << 10, keyBytes: 256 << 10, window: 4096,
	})
}

// Sweep feedback delay and burst length with two complete 60 fps GOPs at
// 25.3 Mbit/s. A 24-packet burst spans multiple RTCP NACK bit masks.
// TAILASSIST_RTC_RECOVERY_MATRIX=1 go test -race -count=1 -v -run '^TestPionLoopbackRecoveryMatrix$' ./internal/rtc
func TestPionLoopbackRecoveryMatrix(t *testing.T) {
	if os.Getenv("TAILASSIST_RTC_RECOVERY_MATRIX") != "1" {
		t.Skip("set TAILASSIST_RTC_RECOVERY_MATRIX=1 to sweep loss bursts and RTCP delays")
	}
	for _, delay := range []time.Duration{15 * time.Millisecond, 65 * time.Millisecond, 115 * time.Millisecond} {
		for _, burst := range []int{1, 8, 24} {
			t.Run(fmt.Sprintf("feedback_%s/burst_%d", delay, burst), func(t *testing.T) {
				checkLoopbackRecovery(t, recoveryProfile{
					frames: 2 * wanIDRInterval, media: wanMediaDelay, feedback: delay, burst: burst,
					deltaBytes: 48 << 10, keyBytes: 256 << 10, window: 4096,
				})
			})
		}
	}
	// At lower rates missing packets remain in Pion's 512-packet receive
	// history for many NACK ticks. Check the retry bound and make sure a
	// lost feedback message still leaves an opportunity for repair.
	for _, name := range []string{"sparse", "sparse_lost_nack"} {
		t.Run(name, func(t *testing.T) {
			checkLoopbackRecovery(t, recoveryProfile{
				frames: 2 * wanIDRInterval, media: wanMediaDelay, feedback: 115 * time.Millisecond, burst: 24,
				deltaBytes: 8 << 10, keyBytes: 256 << 10, window: 4096, dropFirstNACK: name == "sparse_lost_nack",
			})
		})
	}
}

type recoveryProfile struct {
	frames, burst, window int
	media, feedback       time.Duration
	deltaBytes, keyBytes  int
	dropFirstNACK         bool
}

func checkLoopbackRecovery(t *testing.T, profile recoveryProfile) {
	t.Helper()
	count := profile.frames
	wantDrops := profile.burst * ((count + wanIDRInterval - 1) / wanIDRInterval)
	link := newImpairedConn(t, profile.media, 0, false, wantDrops)
	link.burst = profile.burst
	var feedback *impairedMediaConn
	if profile.feedback > 0 {
		feedback = newImpairedConn(t, profile.feedback, 0, true, 0)
		feedback.dropFirstNACK.Store(profile.dropFirstNACK)
	}
	// A large IDR can be in flight behind several delayed frames. Size the
	// test FIFO and reassembly window independently of the production cache.
	if profile.window > cap(link.queue) {
		link.queue = make(chan delayedDatagram, profile.window)
	}
	m, tracks := impairedH264Loopback(t, link, feedback)
	const interval = time.Second / 60
	frames := make([][]byte, count)
	for i := range count {
		size := profile.deltaBytes
		if i%wanIDRInterval == 0 {
			size = profile.keyBytes
		}
		frames[i] = buildSynthetic4KH264Frame(int64(i), i%wanIDRInterval == 0, size)
	}
	// A new timestamp completes the last sample. Keep the primary stream
	// ticking until the reader exits so late RTX can also wake ReadRTP.
	flush := buildSynthetic4KH264Frame(int64(count), false, 256)
	start := time.Now()
	var broadcasting sync.WaitGroup
	broadcasting.Go(func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for i := 0; ; i++ {
			frame := flush
			if i < count {
				frame = frames[i]
			}
			m.BroadcastVideoFrame("h264", frame, interval, i < count && i%wanIDRInterval == 0)
			waitNativeWriters(m)
			select {
			case <-ticker.C:
			case <-t.Context().Done():
				return
			}
		}
	})
	t.Cleanup(broadcasting.Wait)

	var track *webrtc.TrackRemote
	select {
	case track = <-tracks:
	case <-time.After(3 * time.Second):
		t.Fatal("no H.264 media delivered")
	}
	if elapsed := time.Since(start); elapsed < profile.media {
		t.Fatalf("media bypassed %s delay: %s", profile.media, elapsed)
	}
	if err := track.SetReadDeadline(start.Add(time.Duration(count)*interval + 4*time.Second)); err != nil {
		t.Fatal(err)
	}
	builder := samplebuilder.New(uint16(profile.window), &codecs.H264Packet{}, 90000)
	repaired := make(map[uint16]bool)
	var firstRecovered, firstNACKToRTX time.Duration
	for n := 0; n < count; {
		pkt, attrs, err := track.ReadRTP()
		if err != nil {
			t.Fatalf("received %d/%d frames, %d repairs: %v", n, count, len(repaired), err)
		}
		if attrs.Get(webrtc.AttributeRtxSsrc) != nil {
			if feedback != nil && len(repaired) == 0 {
				select {
				case sent := <-feedback.firstNACK:
					firstNACKToRTX = time.Since(sent)
				default:
					t.Fatal("received RTX without a delayed NACK")
				}
			}
			repaired[pkt.SequenceNumber] = true
		}
		builder.Push(pkt)
		for sample := builder.Pop(); sample != nil && n < count; sample = builder.Pop() {
			if !bytes.Equal(frames[n], sample.Data) {
				t.Fatalf("frame %d after reassembly: got %d bytes, want %d", n, len(sample.Data), len(frames[n]))
			}
			if n == 0 {
				firstRecovered = time.Since(start)
			}
			n++
		}
	}
	if got := len(link.dropped); got != wantDrops {
		t.Fatalf("injected %d drops, want %d", got, wantDrops)
	}
	for range wantDrops {
		if seq := <-link.dropped; !repaired[seq] {
			t.Fatalf("dropped sequence %d was not recovered by RTX", seq)
		}
	}
	t.Logf("%d byte-exact H.264 frames, %s one-way media delay, %d RTX repairs, first IDR recovered after %s", count, profile.media, len(repaired), firstRecovered)
	if feedback != nil {
		if feedback.dropFirstNACK.Load() || feedback.sent.Load() == 0 || firstNACKToRTX < profile.media+profile.feedback {
			t.Fatalf("first NACK to RTX %s bypassed the %s feedback and %s media delays", firstNACKToRTX, profile.feedback, profile.media)
		}
		wire := int(link.rtxSent.Load())
		t.Logf("%d deliberate losses repaired, %d wire RTX datagrams, RTCP delay %s, first NACK to RTX %s", wantDrops, wire, profile.feedback, firstNACKToRTX)
		if wire < wantDrops || wire > 3*len(repaired) {
			t.Fatalf("sent %d RTX datagrams for %d distinct repairs, want at most three per loss", wire, len(repaired))
		}
	}
}
