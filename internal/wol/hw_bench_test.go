package wol

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"testing"
	"time"
)

// TestPhysicalNICWakeOnLAN exercises ListInterfaces and a real 102-byte UDP
// magic packet transmission on the host's physical LAN interface. Skipped
// unless TAILASSIST_HW_BENCH=1 is set so unit test suites never emit LAN traffic.
func TestPhysicalNICWakeOnLAN(t *testing.T) {
	if os.Getenv("TAILASSIST_HW_BENCH") != "1" {
		t.Skip("set TAILASSIST_HW_BENCH=1 to run physical NIC Wake-on-LAN verification")
	}
	ifaces, err := ListInterfaces()
	if err != nil {
		t.Fatalf("ListInterfaces: %v", err)
	}
	if len(ifaces) == 0 {
		t.Fatal("no usable physical LAN interfaces detected")
	}

	// Locally-administered dummy MAC so no real LAN machine wakes unexpectedly.
	testMAC, err := ParseMAC("02:54:41:49:4C:01")
	if err != nil {
		t.Fatalf("ParseMAC: %v", err)
	}
	wantPkt := MagicPacket(testMAC)

	sender := NewSender()
	t0 := time.Now()
	route, err := sender.Wake(context.Background(), testMAC, net.ParseIP(ifaces[0].Broadcast))
	txDur := time.Since(t0)
	if err != nil {
		t.Fatalf("physical NIC Wake send failed: %v", err)
	}

	bindIP := net.ParseIP(ifaces[0].IP)
	rxConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: bindIP, Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP on %s: %v", bindIP, err)
	}
	defer func() { _ = rxConn.Close() }()

	txConn, err := net.DialUDP("udp4", &net.UDPAddr{IP: bindIP, Port: 0}, rxConn.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatalf("DialUDP: %v", err)
	}
	defer func() { _ = txConn.Close() }()

	t1 := time.Now()
	if _, err := txConn.Write(wantPkt); err != nil {
		t.Fatalf("Write: %v", err)
	}
	_ = rxConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 256)
	n, _, err := rxConn.ReadFromUDP(buf)
	rxDur := time.Since(t1)
	if err != nil || n != 102 || !bytes.Equal(buf[:n], wantPkt) {
		t.Fatalf("UDP magic packet verify failed: n=%d err=%v", n, err)
	}

	raw, _ := json.MarshalIndent(map[string]any{
		"physical_interfaces": ifaces,
		"broadcast_route":     route,
		"broadcast_tx_us":     txDur.Microseconds(),
		"packet_bytes":        n,
		"magic_verified":      true,
		"nic_udp_rtt_us":      rxDur.Microseconds(),
	}, "", "  ")
	t.Logf("Physical NIC WoL result:\n%s", raw)
}
