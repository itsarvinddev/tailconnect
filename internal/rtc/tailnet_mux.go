package rtc

import (
	"net"
	"sync"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

type TailnetListenFunc func() (net.PacketConn, error)

type tailnetSockets struct {
	mux  *ice.MultiUDPMuxDefault
	once sync.Once
}

// The built-in Tailscale node has no operating system interface, so ICE cannot find its address by listing interfaces.
func openTailnetSockets(listen TailnetListenFunc) *tailnetSockets {
	var conns []net.PacketConn
	if listen != nil {
		if conn, err := listen(); err == nil {
			if isTailnetPacketConn(conn) {
				conns = append(conns, conn)
			} else {
				_ = conn.Close()
			}
		}
	}
	conns = append(conns, listenSystemTailnet(conns)...)
	if len(conns) == 0 {
		return nil
	}
	muxes := make([]ice.UDPMux, 0, len(conns))
	for _, conn := range conns {
		muxes = append(muxes, ice.NewUDPMuxDefault(ice.UDPMuxParams{UDPConn: conn}))
	}
	return &tailnetSockets{mux: ice.NewMultiUDPMuxDefault(muxes...)}
}

func isTailnetPacketConn(conn net.PacketConn) bool {
	addr, ok := conn.LocalAddr().(*net.UDPAddr)
	return ok && addr.Port != 0 && IsTailnetIP(addr.IP)
}

func listenSystemTailnet(existing []net.PacketConn) []net.PacketConn {
	taken := make(map[string]bool, len(existing))
	for _, conn := range existing {
		if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok {
			taken[addr.IP.String()] = true
		}
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var conns []net.PacketConn
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok || !IsTailnetIP(ipNet.IP) || taken[ipNet.IP.String()] {
			continue
		}
		conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: ipNet.IP})
		if err != nil {
			continue
		}
		taken[ipNet.IP.String()] = true
		conns = append(conns, conn)
	}
	return conns
}

func (t *tailnetSockets) apply(se *webrtc.SettingEngine) {
	if t != nil {
		se.SetICEUDPMux(t.mux)
	}
}

func (t *tailnetSockets) Close() error {
	if t == nil {
		return nil
	}
	var err error
	t.once.Do(func() { err = t.mux.Close() })
	return err
}

func NewTailnetPionAPI(listen TailnetListenFunc) (*webrtc.API, func(), error) {
	sockets := openTailnetSockets(listen)
	api, err := newPeerAPI(true, nil, false, sockets, false)
	if err != nil {
		_ = sockets.Close()
		return nil, nil, err
	}
	return api, func() { _ = sockets.Close() }, nil
}
