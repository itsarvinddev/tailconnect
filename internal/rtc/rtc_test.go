package rtc

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestDataChannelRouterDispatch(t *testing.T) {
	router := NewDataChannelRouter()

	var gotPeer string
	var gotPayload string
	if err := router.Register(ChannelChat, func(_ context.Context, peerID string, payload []byte) error {
		gotPeer = peerID
		gotPayload = string(payload)
		return nil
	}); err != nil {
		t.Fatalf("Register failed: %v", err)
	}

	if err := router.Route(context.Background(), "p_1", ChannelChat, []byte("hello")); err != nil {
		t.Fatalf("Route failed: %v", err)
	}
	if gotPeer != "p_1" || gotPayload != "hello" {
		t.Fatalf("unexpected dispatch: peer=%q payload=%q", gotPeer, gotPayload)
	}

	if err := router.Route(context.Background(), "p_1", ChannelFiles, []byte("{}")); !errors.Is(err, ErrChannelUnhandled) {
		t.Fatalf("expected ErrChannelUnhandled, got %v", err)
	}
}

func TestSelectVideoProfileAdaptiveLadder(t *testing.T) {
	if got := SelectVideoProfile(QualityStats{RTTMillis: 12, BitrateKbps: 15000}); got.Name != "4k_60" {
		t.Fatalf("LAN stats expected 4k_60, got %+v", got)
	}
	if got := SelectVideoProfile(QualityStats{RTTMillis: 60, BitrateKbps: 6000}); got.Name != "1080p_30" {
		t.Fatalf("moderate WAN expected 1080p_30, got %+v", got)
	}
	if got := SelectVideoProfile(QualityStats{RTTMillis: 90, RelayedViaDERP: true}); got.Name != "720p_15" || !got.PrioritizeAudioAndInput {
		t.Fatalf("DERP relay expected 720p_15 + prioritize audio/input, got %+v", got)
	}
	if got := SelectVideoProfile(QualityStats{RTTMillis: 210, PacketLossRatio: 0.06, RelayedViaDERP: true}); got.Name != "static_clarity" {
		t.Fatalf("high-RTT DERP expected static_clarity, got %+v", got)
	}
}

func TestPionLoopbackNegotiationAndFiveDataChannels(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	hostRouter := NewDataChannelRouter()
	inputReceived := make(chan string, 1)
	if err := hostRouter.Register(ChannelInput, func(_ context.Context, peerID string, payload []byte) error {
		inputReceived <- peerID + ":" + string(payload)
		return nil
	}); err != nil {
		t.Fatalf("register input handler: %v", err)
	}

	guestRouter := NewDataChannelRouter()
	controlReceived := make(chan string, 1)
	if err := guestRouter.Register(ChannelControl, func(_ context.Context, peerID string, payload []byte) error {
		controlReceived <- peerID + ":" + string(payload)
		return nil
	}); err != nil {
		t.Fatalf("register control handler: %v", err)
	}

	var (
		mu         sync.Mutex
		openedHost = make(map[DataChannelLabel]bool)
		allOpen    = make(chan struct{})
		closeOnce  sync.Once
		hostMgr    *Manager
		guestPeer  *PionPeerSession
	)

	hostMgr = NewManager(ManagerConfig{
		Router: hostRouter,
		OnICECandidate: func(_, _, candidateJSON string) {
			mu.Lock()
			gp := guestPeer
			mu.Unlock()
			if gp != nil {
				_ = gp.AddICECandidate(ctx, candidateJSON)
			}
		},
		OnChannelOpen: func(_, _ string, label DataChannelLabel) {
			mu.Lock()
			openedHost[label] = true
			if len(openedHost) == len(AllDataChannels) {
				closeOnce.Do(func() { close(allOpen) })
			}
			mu.Unlock()
		},
	})
	defer func() { _ = hostMgr.Close() }()

	var err error
	guestPeer, err = NewPionPeerSession(PionPeerConfig{
		PeerID: "p_guest_1",
		Router: guestRouter,
		OnICECandidate: func(peerID, candidateJSON string) {
			_ = hostMgr.HandleICECandidate(ctx, "rm_loopback", peerID, candidateJSON)
		},
	})
	if err != nil {
		t.Fatalf("NewPionPeerSession failed: %v", err)
	}
	defer func() { _ = guestPeer.Close() }()

	offerSDP, err := guestPeer.CreateOffer(ctx)
	if err != nil {
		t.Fatalf("CreateOffer failed: %v", err)
	}

	answerSDP, err := hostMgr.HandleOffer(ctx, "rm_loopback", "p_guest_1", offerSDP)
	if err != nil {
		t.Fatalf("HandleOffer failed: %v", err)
	}

	if err := guestPeer.SetRemoteAnswer(ctx, answerSDP); err != nil {
		t.Fatalf("SetRemoteAnswer failed: %v", err)
	}

	// Wait for all 5 labeled SCTP DataChannels to open on the host!
	select {
	case <-allOpen:
	case <-ctx.Done():
		mu.Lock()
		t.Fatalf("timed out waiting for 5 DataChannels to open; opened=%v", openedHost)
		mu.Unlock()
	}

	// Verify bidirectional SCTP messaging: guest -> host on "input" and host -> guest on "control".
	if err := guestPeer.SendData(ctx, ChannelInput, []byte(`{"kind":"mouse_move","x":0.5,"y":0.5}`)); err != nil {
		t.Fatalf("guest SendData(input) failed: %v", err)
	}
	select {
	case got := <-inputReceived:
		if got != `p_guest_1:{"kind":"mouse_move","x":0.5,"y":0.5}` {
			t.Fatalf("unexpected host input payload: %q", got)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for input DataChannel message on host")
	}

	if err := hostMgr.SendToPeer(ctx, "rm_loopback", "p_guest_1", ChannelControl, []byte(`{"kind":"permission_update","input_granted":true}`)); err != nil {
		t.Fatalf("host SendToPeer(control) failed: %v", err)
	}
	select {
	case got := <-controlReceived:
		if got != `p_guest_1:{"kind":"permission_update","input_granted":true}` {
			t.Fatalf("unexpected guest control payload: %q", got)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for control DataChannel message on guest")
	}

	// Verify live stats & transport summary report connected P2P (non-relayed loopback).
	stats := hostMgr.StatsForRoom("rm_loopback")
	if len(stats) != 1 || stats[0].OpenChannels != 5 || stats[0].RelayedViaDERP {
		t.Fatalf("unexpected host room stats: %+v", stats)
	}
	if stats[0].ICEState != webrtc.ICEConnectionStateConnected.String() &&
		stats[0].ICEState != webrtc.ICEConnectionStateCompleted.String() {
		// Poll briefly if DataChannels opened just ahead of ICE state callback.
		time.Sleep(50 * time.Millisecond)
		stats = hostMgr.StatsForRoom("rm_loopback")
	}
	if stats[0].QualityProfile == "" || stats[0].TargetFPS <= 0 {
		t.Fatalf("expected populated adaptive profile in stats: %+v", stats[0])
	}
}
