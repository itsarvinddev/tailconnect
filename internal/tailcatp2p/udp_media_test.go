package tailcatp2p

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/tailscale/tailcat"

	"github.com/itsarvinddev/tailconnect/internal/faststream"
)

func TestTailcatDirectUDPFastStreamMedia(t *testing.T) {
	reg := startLocalTestDERPRegion(t)

	hub := faststream.NewHub()
	defer hub.Close()

	const roomID = "room-tailcat-udp"
	const sessionToken uint64 = 0x5443_5544_5031

	peerConnected := make(chan string, 2)
	inputReceived := make(chan []byte, 4)

	hostMgr := NewHostManager("", http.NewServeMux())
	defer func() { _ = hostMgr.Close() }()

	hostMgr.SetMediaUDPHandler(func(peerKey string, conn tailcat.ConnPacketConn) {
		p, err := faststream.NewPeer(conn, faststream.Config{
			SessionToken: sessionToken,
			// WireGuard already encrypts the Tailcat tunnel — no double AEAD needed.
			MinParity: 1,
			OnInputFrame: func(data []byte) {
				cp := append([]byte(nil), data...)
				select {
				case inputReceived <- cp:
				default:
				}
			},
		})
		if err != nil {
			return
		}
		peerID := "tailcat-" + peerKey
		hub.Attach(roomID, peerID, p)
		select {
		case peerConnected <- peerKey:
		default:
		}
		<-p.Done()
		hub.Detach(roomID, peerID)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	hostStatus, err := hostMgr.Start(ctx, StartOptions{Region: reg})
	if err != nil {
		t.Fatalf("HostManager.Start: %v", err)
	}
	if !hostStatus.DirectUDPActive {
		t.Fatalf("expected DirectUDPActive=true on host status, got %+v", hostStatus)
	}

	clientMgr := NewClientManager()
	defer func() { _ = clientMgr.Close() }()

	clientStatus, err := clientMgr.Connect(ctx, ConnectOptions{
		TargetAddress: hostStatus.Address,
		ListenAddr:    "127.0.0.1:0",
	})
	if err != nil {
		t.Fatalf("ClientManager.Connect: %v", err)
	}
	if !clientStatus.DirectUDPReady {
		t.Fatalf("expected DirectUDPReady=true on client status, got %+v", clientStatus)
	}

	udpConn, err := clientMgr.DialMediaUDP(ctx)
	if err != nil {
		t.Fatalf("ClientManager.DialMediaUDP: %v", err)
	}

	recvFrames := make(chan faststream.ReceivedVideoFrame, 16)
	recvAudio := make(chan []byte, 8)
	viewerPeer, err := faststream.NewPeer(udpConn, faststream.Config{
		SessionToken: sessionToken,
		MinParity:    1,
		OnVideoFrame: func(f faststream.ReceivedVideoFrame) {
			recvFrames <- f
		},
		OnAudioFrame: func(data []byte) {
			cp := append([]byte(nil), data...)
			recvAudio <- cp
		},
	})
	if err != nil {
		t.Fatalf("faststream.NewPeer(client): %v", err)
	}
	defer func() { _ = viewerPeer.Close() }()

	// First datagram from client -> server opens the WireGuard UDP flow on TailcatMediaUDPPort.
	wantHID := []byte{0x01, 0x02, 0x03, 0x04, 0x55, 0xAA}
	if err := viewerPeer.SendInput(wantHID); err != nil {
		t.Fatalf("viewerPeer.SendInput: %v", err)
	}

	select {
	case pk := <-peerConnected:
		if pk == "" {
			t.Fatal("expected non-empty Tailcat WireGuard peerKey on UDP media flow")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for host OnUDP handler to attach FastStream peer")
	}

	// Verify raw HID input reached host directly over UDP (no TCP/DataChannel framing).
	select {
	case gotHID := <-inputReceived:
		if !bytes.Equal(gotHID, wantHID) {
			t.Fatalf("HID mismatch: got %x want %x", gotHID, wantHID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for raw HID datagram on host")
	}

	// Host pushes 10 video frames (including a 14 KiB IDR keyframe) and 1 Opus frame.
	wantPayload := make([]byte, 14_336)
	for i := range wantPayload {
		wantPayload[i] = byte((i*31 + 17) & 0xFF)
	}
	const numFrames = 10
	for i := 0; i < numFrames; i++ {
		wantPayload[0] = byte(i)
		hub.BroadcastVideoFrame(roomID, "h265_hdr", wantPayload, i == 0, false, 1500*time.Microsecond)
	}
	wantAudio := []byte("opus-direct-udp-payload-20ms")
	hub.BroadcastAudio(roomID, wantAudio)

	for i := 0; i < numFrames; i++ {
		select {
		case got := <-recvFrames:
			if got.Codec != faststream.CodecH265HDR || !got.HDR {
				t.Fatalf("frame %d metadata mismatch: codec=%d hdr=%v", i, got.Codec, got.HDR)
			}
			if len(got.Data) != len(wantPayload) || got.Data[0] != byte(i) {
				t.Fatalf("frame %d payload mismatch: len=%d first=%d", i, len(got.Data), got.Data[0])
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("timed out waiting for frame %d over Tailcat direct UDP", i)
		}
	}

	select {
	case gotAudio := <-recvAudio:
		if !bytes.Equal(gotAudio, wantAudio) {
			t.Fatalf("audio mismatch: got %q want %q", gotAudio, wantAudio)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for audio frame over Tailcat direct UDP")
	}

	// Verify RotateAddress immediately closes the active direct UDP media session.
	if _, err := hostMgr.RotateAddress(ctx); err != nil {
		t.Fatalf("RotateAddress: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && hub.PeerCount(roomID) > 0 {
		time.Sleep(15 * time.Millisecond)
	}
	if got := hub.PeerCount(roomID); got != 0 {
		t.Fatalf("expected RotateAddress to tear down direct UDP peers, still have %d", got)
	}
}

// BenchmarkTailcatDirectUDP_12KiBFrame measures end-to-end 12 KiB video frame
// delivery directly across a live Tailcat WireGuard UDP flow (bypassing TURN-over-TCP).
func BenchmarkTailcatDirectUDP_12KiBFrame(b *testing.B) {
	reg := startLocalTestDERPRegion(b)
	hub := faststream.NewHub()
	defer hub.Close()

	const roomID = "bench-room"
	const token uint64 = 0xBEEF01

	ready := make(chan struct{}, 1)
	hostMgr := NewHostManager("", http.NewServeMux())
	defer func() { _ = hostMgr.Close() }()
	hostMgr.SetMediaUDPHandler(func(peerKey string, conn tailcat.ConnPacketConn) {
		p, err := faststream.NewPeer(conn, faststream.Config{SessionToken: token, MinParity: 1})
		if err != nil {
			return
		}
		hub.Attach(roomID, peerKey, p)
		select {
		case ready <- struct{}{}:
		default:
		}
		<-p.Done()
		hub.Detach(roomID, peerKey)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := hostMgr.Start(ctx, StartOptions{Region: reg})
	if err != nil {
		b.Fatalf("HostManager.Start: %v", err)
	}
	clientMgr := NewClientManager()
	defer func() { _ = clientMgr.Close() }()
	if _, err := clientMgr.Connect(ctx, ConnectOptions{TargetAddress: st.Address, ListenAddr: "127.0.0.1:0"}); err != nil {
		b.Fatalf("ClientManager.Connect: %v", err)
	}
	udpConn, err := clientMgr.DialMediaUDP(ctx)
	if err != nil {
		b.Fatalf("DialMediaUDP: %v", err)
	}
	recv := make(chan struct{}, 4)
	vp, err := faststream.NewPeer(udpConn, faststream.Config{
		SessionToken: token,
		MinParity:    1,
		OnVideoFrame: func(faststream.ReceivedVideoFrame) {
			select {
			case recv <- struct{}{}:
			default:
			}
		},
	})
	if err != nil {
		b.Fatalf("NewPeer: %v", err)
	}
	defer func() { _ = vp.Close() }()
	_ = vp.SendInput([]byte{1})
	<-ready

	payload := make([]byte, 12*1024)
	for i := range payload {
		payload[i] = byte(i)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		hub.BroadcastVideoFrame(roomID, "h264", payload, i%60 == 0, false, 0)
		<-recv
	}
	b.StopTimer()
}

// BenchmarkTailcatTCP_12KiBFrame measures 12 KiB video frame delivery over
// Tailcat's TCP stream inside the exact same WireGuard tunnel (equivalent to
// TURN-over-TCP transport without extra TURN allocation framing) for an
// apples-to-apples comparison against BenchmarkTailcatDirectUDP_12KiBFrame.
func BenchmarkTailcatTCP_12KiBFrame(b *testing.B) {
	reg := startLocalTestDERPRegion(b)
	hostMgr := NewHostManager("", http.NewServeMux())
	defer func() { _ = hostMgr.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := hostMgr.Start(ctx, StartOptions{Region: reg})
	if err != nil {
		b.Fatalf("HostManager.Start: %v", err)
	}

	const benchTCPPort uint16 = 7447
	hostMgr.mu.RLock()
	tcSrv := hostMgr.tcServer
	hostMgr.mu.RUnlock()
	ln, err := tcSrv.Listen(ctx, "tcp", ":7447")
	if err != nil {
		b.Fatalf("tcSrv.Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()

	clientMgr := NewClientManager()
	defer func() { _ = clientMgr.Close() }()
	if _, err := clientMgr.Connect(ctx, ConnectOptions{TargetAddress: st.Address, ListenAddr: "127.0.0.1:0"}); err != nil {
		b.Fatalf("ClientManager.Connect: %v", err)
	}

	srvConnCh := make(chan net.Conn, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		c, aErr := ln.Accept()
		if aErr == nil {
			srvConnCh <- c
		}
	}()

	clientMgr.mu.Lock()
	tcCli := clientMgr.active.tcClient
	clientMgr.mu.Unlock()
	cliConn, err := tcCli.DialTCPPort(ctx, benchTCPPort)
	if err != nil {
		b.Fatalf("DialTCPPort: %v", err)
	}
	defer func() { _ = cliConn.Close() }()
	srvConn := <-srvConnCh
	defer func() { _ = srvConn.Close() }()

	payload := make([]byte, 12*1024)
	recv := make([]byte, 12*1024+4)
	hdr := make([]byte, 4)
	binary.BigEndian.PutUint32(hdr, uint32(len(payload)))

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := srvConn.Write(hdr); err != nil {
			b.Fatal(err)
		}
		if _, err := srvConn.Write(payload); err != nil {
			b.Fatal(err)
		}
		if _, err := io.ReadFull(cliConn, recv); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	_ = cliConn.Close()
	_ = srvConn.Close()
	wg.Wait()
}
