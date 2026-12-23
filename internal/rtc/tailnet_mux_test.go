package rtc

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func ordinaryInterfaceIP() net.IP {
	addrs, _ := net.InterfaceAddrs()
	for _, addr := range addrs {
		if ipNet, ok := addr.(*net.IPNet); ok && ipNet.IP.To4() != nil && !ipNet.IP.IsLoopback() && !IsTailnetIP(ipNet.IP) {
			return ipNet.IP
		}
	}
	return nil
}

func TestSameMachineIPFilter(t *testing.T) {
	keep := sameMachineIPFilter()
	for _, ip := range []string{"127.0.0.1", "::1", "100.64.0.9"} {
		if !keep(net.ParseIP(ip)) {
			t.Fatalf("%s must be accepted", ip)
		}
	}
	for _, ip := range []string{"8.8.8.8", "192.0.2.1", "2001:db8::1"} {
		if keep(net.ParseIP(ip)) {
			t.Fatalf("%s is another computer and must be refused", ip)
		}
	}
	if keep(nil) {
		t.Fatal("a missing address must be refused")
	}
	if own := ordinaryInterfaceIP(); own != nil && !keep(own) {
		t.Fatalf("this computer's address %s must be accepted", own)
	}
}

func TestOpenTailnetSocketsIgnoresUnusableListeners(t *testing.T) {
	outside := func() (net.PacketConn, error) { return net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}) }
	failing := func() (net.PacketConn, error) { return nil, errors.New("not signed in") }
	for name, listen := range map[string]TailnetListenFunc{"outside the tailnet": outside, "failing": failing, "missing": nil} {
		sockets := openTailnetSockets(listen)
		if sockets != nil {
			for _, addr := range sockets.mux.GetListenAddresses() {
				if udp, ok := addr.(*net.UDPAddr); !ok || !IsTailnetIP(udp.IP) {
					t.Fatalf("%s listener produced candidate address %s", name, addr)
				}
			}
		}
		if err := sockets.Close(); err != nil {
			t.Fatalf("%s listener: close: %v", name, err)
		}
	}
}

func TestPrivateRoomReachesBrowserOnSameComputer(t *testing.T) {
	if ordinaryInterfaceIP() == nil {
		t.Skip("needs a network interface besides loopback and Tailscale")
	}
	var browser *webrtc.PeerConnection
	manager := NewManager(ManagerConfig{
		OnICECandidate: func(_, _, candidateJSON string) {
			var init webrtc.ICECandidateInit
			if json.Unmarshal([]byte(candidateJSON), &init) == nil {
				_ = browser.AddICECandidate(init)
			}
		},
	})
	defer func() { _ = manager.Close() }()
	manager.SetRoomTailnetOnly("rm_private", true)

	// The browser hides tailnet interfaces to stand in for a computer that only has the built-in Tailscale sign-in.
	se := webrtc.SettingEngine{}
	se.SetIPFilter(func(ip net.IP) bool { return !IsTailnetIP(ip) })
	var err error
	browser, err = webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = browser.Close() }()
	opened := make(chan struct{})
	dc, err := browser.CreateDataChannel(string(ChannelControl), nil)
	if err != nil {
		t.Fatal(err)
	}
	dc.OnOpen(func() { close(opened) })
	offer, err := browser.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(browser)
	if err = browser.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gathered

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	answer, err := manager.HandleOfferFrom(ctx, "rm_private", "p_host_meet", browser.LocalDescription().SDP, true)
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	if err = browser.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-opened:
	case <-ctx.Done():
		t.Fatalf("the host's own window could not connect in a private room; state %s", browser.ICEConnectionState())
	}
}
