package wol

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"
)

const (
	DefaultPort        = 9
	defaultSendTimeout = 2 * time.Second
)

type Sender struct {
	Port      int
	Timeout   time.Duration
	Enumerate func() ([]Interface, error)
	Allow     func(ip net.IP, ifaces []Interface) bool
}

func NewSender() *Sender { return &Sender{} }

type target struct {
	ip    net.IP
	local net.IP
	name  string
}

func (s *Sender) Interfaces() ([]Interface, error) {
	if s != nil && s.Enumerate != nil {
		return s.Enumerate()
	}
	return ListInterfaces()
}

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
	// Some LAN switches and NICs drop directed broadcasts while forwarding 255.255.255.255 and vice versa, so include the limited broadcast.
	candidates = append(candidates, target{ip: net.IPv4bcast.To4()})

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
		// Bind the interface IP so OS UDP routing sends directed broadcasts through the NIC that owns the target subnet.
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
