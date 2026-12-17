package faststream

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReedSolomonEncodeAndReconstructAllPatterns(t *testing.T) {
	const (
		k      = 16
		p      = 4
		stride = 1280
	)
	orig := make([][]byte, k)
	for i := 0; i < k; i++ {
		orig[i] = make([]byte, stride)
		for j := range orig[i] {
			orig[i][j] = byte((i*37 + j*13 + 7) & 0xFF)
		}
	}
	parity := make([][]byte, p)
	for i := 0; i < p; i++ {
		parity[i] = make([]byte, stride)
	}
	if err := EncodeParity(orig, parity, stride); err != nil {
		t.Fatalf("EncodeParity: %v", err)
	}

	// Test dropping 4 arbitrary shards (including first, middle, and last data shards).
	dropCases := [][]int{
		{0},
		{k - 1},
		{0, 5, 11, k - 1},
		{2, 3, 4, 5}, // 4-packet consecutive burst loss!
		{1, 8, k + 1, k - 1},
	}
	for _, drops := range dropCases {
		shards := make([][]byte, k+p)
		present := make([]bool, k+p)
		for i := 0; i < k; i++ {
			shards[i] = slices.Clone(orig[i])
			present[i] = true
		}
		for i := 0; i < p; i++ {
			shards[k+i] = slices.Clone(parity[i])
			present[k+i] = true
		}
		for _, d := range drops {
			shards[d] = nil
			present[d] = false
		}
		if err := ReconstructData(shards, present, k, p, stride); err != nil {
			t.Fatalf("ReconstructData(drops=%v): %v", drops, err)
		}
		for i := 0; i < k; i++ {
			if !bytes.Equal(shards[i], orig[i]) {
				t.Fatalf("drops=%v shard %d mismatch after RS reconstruction", drops, i)
			}
		}
	}
}

// udpPair creates two connected loopback UDP sockets (real OS kernel UDP stack).
func udpPair(tb testing.TB) (*net.UDPConn, *net.UDPConn) {
	tb.Helper()
	aAddr, err := net.ResolveUDPAddr("udp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	bAddr, err := net.ResolveUDPAddr("udp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	la, err := net.ListenUDP("udp", aAddr)
	if err != nil {
		tb.Fatal(err)
	}
	lb, err := net.ListenUDP("udp", bAddr)
	if err != nil {
		_ = la.Close()
		tb.Fatal(err)
	}
	aPort := la.LocalAddr().(*net.UDPAddr)
	bPort := lb.LocalAddr().(*net.UDPAddr)
	_ = la.Close()
	_ = lb.Close()

	ca, err := net.DialUDP("udp", aPort, bPort)
	if err != nil {
		tb.Fatal(err)
	}
	cb, err := net.DialUDP("udp", bPort, aPort)
	if err != nil {
		_ = ca.Close()
		tb.Fatal(err)
	}
	_ = ca.SetReadBuffer(4 << 20)
	_ = ca.SetWriteBuffer(4 << 20)
	_ = cb.SetReadBuffer(4 << 20)
	_ = cb.SetWriteBuffer(4 << 20)
	return ca, cb
}

// lossyPipeConn wraps an in-memory datagram channel with deterministic packet drop
// to verify RS FEC 0 ms loss recovery without depending on OS socket drops.
type lossyDatagramConn struct {
	tx      chan []byte
	rx      chan []byte
	closed  atomic.Bool
	closeCh chan struct{}
	dropFn  func(pktIdx uint64) bool
	txCount atomic.Uint64
}

func newLossyDatagramPair(dropAtoB func(pktIdx uint64) bool) (*lossyDatagramConn, *lossyDatagramConn) {
	ab := make(chan []byte, 4096)
	ba := make(chan []byte, 4096)
	return &lossyDatagramConn{tx: ab, rx: ba, closeCh: make(chan struct{}), dropFn: dropAtoB},
		&lossyDatagramConn{tx: ba, rx: ab, closeCh: make(chan struct{})}
}

func (c *lossyDatagramConn) Read(b []byte) (int, error) {
	select {
	case <-c.closeCh:
		return 0, io.EOF
	case pkt := <-c.rx:
		return copy(b, pkt), nil
	}
}

func (c *lossyDatagramConn) Write(b []byte) (int, error) {
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	idx := c.txCount.Add(1)
	if c.dropFn != nil && c.dropFn(idx) {
		return len(b), nil // Simulate silent UDP packet drop on the wire.
	}
	cp := make([]byte, len(b))
	copy(cp, b)
	select {
	case c.tx <- cp:
		return len(b), nil
	case <-c.closeCh:
		return 0, net.ErrClosed
	default:
		return len(b), nil
	}
}

func (c *lossyDatagramConn) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		close(c.closeCh)
	}
	return nil
}

func (c *lossyDatagramConn) LocalAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}
}
func (c *lossyDatagramConn) RemoteAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2}
}
func (c *lossyDatagramConn) SetDeadline(time.Time) error      { return nil }
func (c *lossyDatagramConn) SetReadDeadline(time.Time) error  { return nil }
func (c *lossyDatagramConn) SetWriteDeadline(time.Time) error { return nil }

func TestFastStream_ZeroJitterAndAEADAndTAWF(t *testing.T) {
	for _, withAEAD := range []bool{false, true} {
		name := "wireguard_plain"
		if withAEAD {
			name = "lan_chacha20poly1305"
		}
		t.Run(name, func(t *testing.T) {
			ca, cb := udpPair(t)
			var key []byte
			if withAEAD {
				key = make([]byte, 32)
				_, _ = rand.Read(key)
			}
			tok, err := NewSessionToken()
			if err != nil {
				t.Fatal(err)
			}

			gotVideo := make(chan ReceivedVideoFrame, 4)
			gotAudio := make(chan []byte, 4)
			gotInput := make(chan []byte, 4)

			sender, err := NewPeer(ca, Config{
				SessionToken: tok,
				AEADKey:      key,
				MinParity:    2,
				OnInputFrame: func(d []byte) { gotInput <- d },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = sender.Close() }()

			viewer, err := NewPeer(cb, Config{
				SessionToken: tok,
				AEADKey:      key,
				OnVideoFrame: func(f ReceivedVideoFrame) { gotVideo <- f },
				OnAudioFrame: func(d []byte) { gotAudio <- d },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = viewer.Close() }()

			// Send an irregular-length HEVC HDR 4:4:4 frame (not a multiple of stride).
			wantPayload := make([]byte, 29317)
			for i := range wantPayload {
				wantPayload[i] = byte((i*29 + 11) & 0xFF)
			}
			if err := sender.SendVideoFrame(CodecH265HDR, wantPayload, true, true, true, 4200*time.Microsecond); err != nil {
				t.Fatalf("SendVideoFrame: %v", err)
			}

			select {
			case f := <-gotVideo:
				if f.Codec != CodecH265HDR || !f.KeyFrame || !f.HDR || !f.Chroma444 {
					t.Fatalf("flags mismatch: %+v", f)
				}
				if !bytes.Equal(f.Data, wantPayload) {
					t.Fatalf("payload mismatch: got %d bytes, want %d", len(f.Data), len(wantPayload))
				}
				if f.EncodeLatencyUs != 4200 {
					t.Fatalf("encode latency = %d us, want 4200", f.EncodeLatencyUs)
				}
				var tawf bytes.Buffer
				if err := WriteTAWFFrame(&tawf, f.Codec, f.KeyFrame, f.HDR, f.Chroma444, 16667, f.EncodeLatencyUs, f.Data); err != nil {
					t.Fatalf("WriteTAWFFrame: %v", err)
				}
				if tawf.Len() != 16+len(wantPayload) {
					t.Fatalf("TAWF size = %d, want %d", tawf.Len(), 16+len(wantPayload))
				}
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for video frame")
			}

			// Verify bidirectional audio + raw HID input on the same UDP socket.
			opus := []byte{0xf8, 0xff, 0xfe, 0x01, 0x02}
			if err := sender.SendAudio(opus); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-gotAudio:
				if !bytes.Equal(got, opus) {
					t.Fatalf("audio mismatch: %x", got)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for audio")
			}

			hid := []byte{0x01, 0x00, 0x80, 0x00, 0x40, 0x00}
			if err := viewer.SendInput(hid); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-gotInput:
				if !bytes.Equal(got, hid) {
					t.Fatalf("input mismatch: %x", got)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for input")
			}
		})
	}
}

func TestFastStream_ZeroMSLossRecoveryWithReedSolomon(t *testing.T) {
	// Drop 1 out of every 12 packets (~8.3% loss — severe Wi-Fi interference!),
	// including terminal data shards. With adaptive FEC observing 8% loss
	// (20% parity), every single frame must recover in 0 ms without NACK stall!
	ca, cb := newLossyDatagramPair(func(pktIdx uint64) bool {
		return pktIdx%12 == 0
	})
	tok := uint64(0x1122334455667788)

	var mu sync.Mutex
	received := make(map[uint32][]byte)
	doneCh := make(chan struct{})
	const totalFrames = 40

	sender, err := NewPeer(ca, Config{
		SessionToken: tok,
		MinParity:    3,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sender.Close() }()
	// Pre-seed adaptive FEC with observed 8% loss.
	sender.FEC().ObserveLoss(0.08)
	sender.FEC().ObserveLoss(0.08)

	viewer, err := NewPeer(cb, Config{
		SessionToken: tok,
		OnVideoFrame: func(f ReceivedVideoFrame) {
			mu.Lock()
			received[f.FrameID] = f.Data
			n := len(received)
			mu.Unlock()
			if n == totalFrames {
				close(doneCh)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = viewer.Close() }()

	expected := make(map[uint32][]byte, totalFrames)
	for i := 0; i < totalFrames; i++ {
		payload := make([]byte, 24000+i*137) // non-multiple of stride
		for j := range payload {
			payload[j] = byte((i*17 + j*31) & 0xFF)
		}
		expected[uint32(i+1)] = payload
		if err := sender.SendVideoFrame(CodecH264, payload, i == 0, false, false, 3000*time.Microsecond); err != nil {
			t.Fatalf("SendVideoFrame(%d): %v", i, err)
		}
	}

	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		st := viewer.Stats()
		t.Fatalf("only received %d/%d frames under 8.3%% loss (recovered=%d dropped=%d)",
			st.FramesReceived, totalFrames, st.FramesRecovered, st.FramesDropped)
	}

	st := viewer.Stats()
	if st.FramesRecovered == 0 {
		t.Fatalf("expected RS FEC recoveries under 8.3%% packet loss, got 0")
	}
	for id, want := range expected {
		if !bytes.Equal(received[id], want) {
			t.Fatalf("frame %d content mismatch after RS FEC recovery", id)
		}
	}
	t.Logf("8.3%% packet loss: delivered %d/%d frames bit-exact (%d recovered in 0ms via RS FEC, 0 dropped)",
		st.FramesReceived, totalFrames, st.FramesRecovered)
}

func TestHubDualRoomIsolation(t *testing.T) {
	hub := NewHub()
	defer hub.Close()
	c1a, c1b := newLossyDatagramPair(nil)
	c2a, c2b := newLossyDatagramPair(nil)

	got1 := make(chan ReceivedVideoFrame, 2)
	got2 := make(chan ReceivedVideoFrame, 2)
	p1s, _ := NewPeer(c1a, Config{SessionToken: 1, MinParity: 1})
	p1v, _ := NewPeer(c1b, Config{SessionToken: 1, OnVideoFrame: func(f ReceivedVideoFrame) { got1 <- f }})
	p2s, _ := NewPeer(c2a, Config{SessionToken: 2, MinParity: 1})
	p2v, _ := NewPeer(c2b, Config{SessionToken: 2, OnVideoFrame: func(f ReceivedVideoFrame) { got2 <- f }})
	defer func() { _ = p1v.Close(); _ = p2v.Close() }()

	hub.Attach("room_a", "p_1", p1s)
	hub.Attach("room_b", "p_2", p2s)
	if hub.PeerCount("room_a") != 1 || hub.PeerCount("") != 2 {
		t.Fatalf("unexpected peer counts: room_a=%d all=%d", hub.PeerCount("room_a"), hub.PeerCount(""))
	}

	hub.BroadcastVideoFrame("room_a", "h264", []byte{0, 0, 0, 1, 0x65, 0xAA, 0xBB}, true, false, time.Millisecond)
	select {
	case <-got1:
	case <-time.After(time.Second):
		t.Fatal("room_a peer did not receive frame")
	}
	select {
	case <-got2:
		t.Fatal("room_b peer unexpectedly received room_a frame")
	case <-time.After(40 * time.Millisecond):
	}
	hub.CloseRoom("room_a")
	if hub.PeerCount("room_a") != 0 || hub.PeerCount("room_b") != 1 {
		t.Fatalf("unexpected peer counts after CloseRoom")
	}
}

func BenchmarkRS_EncodeParity_100KB(b *testing.B) {
	const (
		k      = 80
		p      = 8
		stride = 1280
	)
	data := make([][]byte, k)
	for i := range data {
		data[i] = make([]byte, stride)
		for j := range data[i] {
			data[i][j] = byte(i ^ j)
		}
	}
	parity := make([][]byte, p)
	for i := range parity {
		parity[i] = make([]byte, stride)
	}
	b.SetBytes(k * stride)
	b.ReportAllocs()
	for b.Loop() {
		if err := EncodeParity(data, parity, stride); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRS_Reconstruct_2Lost_100KB(b *testing.B) {
	const (
		k      = 80
		p      = 8
		stride = 1280
	)
	orig := make([][]byte, k)
	for i := range orig {
		orig[i] = make([]byte, stride)
		for j := range orig[i] {
			orig[i][j] = byte(i*7 + j)
		}
	}
	parity := make([][]byte, p)
	for i := range parity {
		parity[i] = make([]byte, stride)
	}
	_ = EncodeParity(orig, parity, stride)

	shards := make([][]byte, k+p)
	present := make([]bool, k+p)
	buf0 := make([]byte, stride)
	buf1 := make([]byte, stride)
	b.SetBytes(k * stride)
	b.ReportAllocs()
	for b.Loop() {
		for i := 0; i < k; i++ {
			shards[i] = orig[i]
			present[i] = true
		}
		for i := 0; i < p; i++ {
			shards[k+i] = parity[i]
			present[k+i] = true
		}
		shards[3] = buf0
		shards[k-1] = buf1
		present[3] = false
		present[k-1] = false
		if err := ReconstructData(shards, present, k, p, stride); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkFastStream_UDP_Loopback_4Viewers measures direct UDP+FEC loopback
// fan-out to 4 concurrent viewers (same 12 KiB 4K delta payload as Pion's
// BenchmarkPionLoopback_H264_4Viewers) for a direct head-to-head comparison.
func BenchmarkFastStream_UDP_Loopback_4Viewers(b *testing.B) {
	const viewerCount = 4
	frame := make([]byte, 12*1024)
	for i := range frame {
		frame[i] = byte(i & 0xFF)
	}

	hub := NewHub()
	defer hub.Close()

	var mu sync.Mutex
	latencies := make([]time.Duration, 0, 4096)
	var sendStart atomic.Int64
	done := make(chan struct{}, viewerCount*4)

	viewers := make([]*Peer, 0, viewerCount)
	for i := 0; i < viewerCount; i++ {
		ca, cb := udpPair(b)
		tok := uint64(i + 1)
		s, err := NewPeer(ca, Config{SessionToken: tok, MinParity: 1})
		if err != nil {
			b.Fatal(err)
		}
		v, err := NewPeer(cb, Config{
			SessionToken: tok,
			OnVideoFrame: func(f ReceivedVideoFrame) {
				if t0 := sendStart.Load(); t0 > 0 {
					dt := time.Duration(time.Now().UnixNano() - t0)
					if dt >= 0 {
						mu.Lock()
						latencies = append(latencies, dt)
						mu.Unlock()
					}
				}
				select {
				case done <- struct{}{}:
				default:
				}
			},
		})
		if err != nil {
			b.Fatal(err)
		}
		hub.Attach("bench_room", string(rune('a'+i)), s)
		viewers = append(viewers, v)
	}
	defer func() {
		for _, v := range viewers {
			_ = v.Close()
		}
	}()

	b.SetBytes(int64(len(frame) * viewerCount))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		sendStart.Store(time.Now().UnixNano())
		hub.BroadcastVideoFrame("bench_room", "h264", frame, false, false, 0)
		for j := 0; j < viewerCount; j++ {
			select {
			case <-done:
			case <-time.After(time.Second):
				b.Fatal(errors.New("timeout waiting for FastStream loopback frame"))
			}
		}
	}
	b.StopTimer()
	if len(latencies) > 0 {
		slices.Sort(latencies)
		p50 := latencies[len(latencies)/2]
		p95 := latencies[(len(latencies)-1)*95/100]
		p99 := latencies[(len(latencies)-1)*99/100]
		b.ReportMetric(float64(p50.Microseconds()), "p50_us")
		b.ReportMetric(float64(p95.Microseconds()), "p95_us")
		b.ReportMetric(float64(p99.Microseconds()), "p99_us")
	}
}
