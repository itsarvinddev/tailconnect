package wol

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"
)

// DefaultPort is the discard port every WoL implementation sends to. Nothing
// has to be listening: the NIC wakes on the payload, not on an open socket.
const DefaultPort = 9

// defaultSendTimeout bounds a single datagram write. UDP has no handshake, so
// this only ever fires when the local stack is wedged.
const defaultSendTimeout = 2 * time.Second

// Sender emits magic packets onto the local LAN.
//
// The zero value is usable and behaves like NewSender; every field exists so
// tests can run hermetically without touching a real NIC.
type Sender struct {
	// Port is the UDP destination port. Zero means DefaultPort.
	Port int
	// Timeout bounds each individual write. Zero means defaultSendTimeout.
	Timeout time.Duration
	// Enumerate lists the local wake segments. Nil means ListInterfaces.
	Enumerate func() ([]Interface, error)
	// Allow authorizes every outbound destination. Nil means
	// IsAllowedLocalBroadcast, the amplification guard. Nothing in the
	// production wiring overrides it; the loopback round-trip test does,
	// because 127.0.0.1 is deliberately not an allowed broadcast address.
	Allow func(ip net.IP, ifaces []Interface) bool
}

// NewSender returns a Sender with production defaults.
func NewSender() *Sender { return &Sender{} }

// target is one resolved destination plus the source address to bind.
//
// Binding the source is what pins a directed broadcast to the NIC that owns
// that subnet; without it the kernel may pick a different interface and the
// packet never reaches the sleeping machine's segment.
type target struct {
	ip    net.IP
	local net.IP
	name  string
}

// Interfaces returns the local wake segments this Sender would use.
func (s *Sender) Interfaces() ([]Interface, error) {
	if s != nil && s.Enumerate != nil {
		return s.Enumerate()
	}
	return ListInterfaces()
}

// Wake sends a magic packet for mac and reports where it went out.
//
// With broadcast set, the packet goes only to that address — after the guard
// has confirmed it is one of this host's own segments. With broadcast nil, the
// packet goes to every enumerated interface broadcast plus the limited
// broadcast, because the sender has no way to know which segment the sleeping
// machine is on.
//
// Every target is attempted: a failure on one segment says nothing about the
// others, and a machine that wakes only needs the packet on the one segment
// that actually holds it. Only an all-targets failure is an error, and only
// the first successful segment is reported in via.
func (s *Sender) Wake(ctx context.Context, mac net.HardwareAddr, broadcast net.IP) (string, error) {
	packet := MagicPacket(mac)
	if packet == nil {
		return "", fmt.Errorf("%w: hardware address must be %d bytes", ErrInvalidMAC, macLen)
	}

	ifaces, err := s.Interfaces()
	if err != nil {
		return "", fmt.Errorf("enumerate local interfaces: %w", err)
	}

	targets, err := s.resolveTargets(broadcast, ifaces)
	if err != nil {
		return "", err
	}

	var via string
	var failures []string
	for _, t := range targets {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if sendErr := s.send(ctx, packet, t); sendErr != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", t.ip, sendErr))
			continue
		}
		if via == "" {
			via = describeTarget(t)
		}
	}

	if via == "" {
		return "", fmt.Errorf("no magic packet could be sent (%s)", strings.Join(failures, "; "))
	}
	return via, nil
}

func (s *Sender) resolveTargets(broadcast net.IP, ifaces []Interface) ([]target, error) {
	if broadcast != nil {
		v4 := broadcast.To4()
		if v4 == nil {
			return nil, fmt.Errorf("%w: %s is not an IPv4 address", ErrBroadcastNotAllowed, broadcast)
		}
		if !s.allow(v4, ifaces) {
			return nil, fmt.Errorf("%w: %s is not a broadcast address on this host", ErrBroadcastNotAllowed, v4)
		}
		return []target{{ip: v4, local: sourceFor(v4, ifaces), name: nameFor(v4, ifaces)}}, nil
	}

	// The limited broadcast is the last resort: some NICs and some switches
	// drop directed broadcasts but forward this one, and some do the reverse.
	candidates := make([]target, 0, len(ifaces)+1)
	for _, iface := range ifaces {
		v4 := parseIPv4(iface.Broadcast)
		if v4 == nil {
			continue
		}
		candidates = append(candidates, target{
			ip:    v4,
			local: parseIPv4(iface.IP),
			name:  iface.Name,
		})
	}
	candidates = append(candidates, target{ip: net.IPv4bcast.To4()})

	// Every destination — enumerated or not — passes the same guard, so there
	// is exactly one place that decides what this host is willing to send to.
	targets := make([]target, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, candidate := range candidates {
		key := candidate.ip.String()
		if _, dup := seen[key]; dup {
			continue
		}
		if !s.allow(candidate.ip, ifaces) {
			continue
		}
		seen[key] = struct{}{}
		targets = append(targets, candidate)
	}

	if len(targets) == 0 {
		return nil, fmt.Errorf("%w: this host has no permitted broadcast address", ErrBroadcastNotAllowed)
	}
	return targets, nil
}

func (s *Sender) send(ctx context.Context, packet []byte, t target) error {
	var local *net.UDPAddr
	if t.local != nil {
		local = &net.UDPAddr{IP: t.local}
	}
	remote := &net.UDPAddr{IP: t.ip, Port: s.port()}

	conn, err := net.DialUDP("udp4", local, remote)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()

	if err := enableBroadcast(conn); err != nil {
		return err
	}
	if err := conn.SetWriteDeadline(s.deadline(ctx)); err != nil {
		return err
	}
	if _, err := conn.Write(packet); err != nil {
		return err
	}
	return nil
}

// deadline prefers the caller's deadline when it is tighter than the sender's
// own, so a request that is already nearly out of time does not block for the
// full per-write timeout.
func (s *Sender) deadline(ctx context.Context) time.Time {
	deadline := time.Now().Add(s.timeout())
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		return ctxDeadline
	}
	return deadline
}

func (s *Sender) port() int {
	if s != nil && s.Port > 0 {
		return s.Port
	}
	return DefaultPort
}

func (s *Sender) timeout() time.Duration {
	if s != nil && s.Timeout > 0 {
		return s.Timeout
	}
	return defaultSendTimeout
}

func (s *Sender) allow(ip net.IP, ifaces []Interface) bool {
	if s != nil && s.Allow != nil {
		return s.Allow(ip, ifaces)
	}
	return IsAllowedLocalBroadcast(ip, ifaces)
}

func parseIPv4(s string) net.IP {
	ip := net.ParseIP(strings.TrimSpace(s))
	if ip == nil {
		return nil
	}
	return ip.To4()
}

func sourceFor(ip net.IP, ifaces []Interface) net.IP {
	for _, iface := range ifaces {
		if candidate := parseIPv4(iface.Broadcast); candidate != nil && candidate.Equal(ip) {
			return parseIPv4(iface.IP)
		}
	}
	return nil
}

func nameFor(ip net.IP, ifaces []Interface) string {
	for _, iface := range ifaces {
		if candidate := parseIPv4(iface.Broadcast); candidate != nil && candidate.Equal(ip) {
			return iface.Name
		}
	}
	return ""
}

func describeTarget(t target) string {
	if t.name == "" {
		return t.ip.String()
	}
	return t.name + " " + t.ip.String()
}
