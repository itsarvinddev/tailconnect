package macunlock

import (
	"context"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/net/tsaddr"
	"tailscale.com/tailcfg"
)

type systemNode interface {
	Status(context.Context) (*ipnstate.Status, error)
	WhoIs(context.Context, string) (*apitype.WhoIsResponse, error)
}

type linuxViewer struct {
	node systemNode
	dial func(context.Context, string, string) (net.Conn, error)
}

func New() Viewer {
	// The viewer is limited to the unprivileged desktop.
	if os.Geteuid() == 0 || os.Getuid() != os.Geteuid() {
		return nil
	}
	return &linuxViewer{node: &local.Client{UseSocketOnly: true}, dial: (&net.Dialer{}).DialContext}
}

func ownerNode(p *ipnstate.PeerStatus, now time.Time) bool {
	return p != nil && p.ID != "" && p.Online && p.UserID > 0 && !p.ShareeNode && p.AltSharerUserID == 0 &&
		!p.Expired && (p.KeyExpiry == nil || p.KeyExpiry.IsZero() || now.Before(*p.KeyExpiry)) &&
		(p.Tags == nil || p.Tags.Len() == 0)
}

func (v *linuxViewer) status(ctx context.Context) (*ipnstate.Status, netip.Addr, error) {
	st, err := v.node.Status(ctx)
	if err != nil || st == nil || st.BackendState != "Running" || !st.TUN || !ownerNode(st.Self, time.Now()) {
		return nil, netip.Addr{}, ErrUnavailable
	}
	for _, ip := range st.Self.TailscaleIPs {
		if ip.Is4() && tsaddr.IsTailscaleIP(ip) {
			return st, ip, nil
		}
	}
	return nil, netip.Addr{}, ErrUnavailable
}

func ownerMacIPv4(self, p *ipnstate.PeerStatus, now time.Time) netip.Addr {
	if !ownerNode(p, now) || p.ID == self.ID || p.UserID != self.UserID || !p.InNetworkMap ||
		!(strings.EqualFold(p.OS, "macOS") || strings.EqualFold(p.OS, "darwin")) {
		return netip.Addr{}
	}
	for _, ip := range p.TailscaleIPs {
		if ip.Is4() && tsaddr.IsTailscaleIP(ip) && !slices.Contains(self.TailscaleIPs, ip) {
			return ip
		}
	}
	return netip.Addr{}
}

func (v *linuxViewer) Status(ctx context.Context) (Status, error) {
	st, _, err := v.status(ctx)
	if err != nil {
		return Status{}, err
	}
	now := time.Now()
	out := make([]Device, 0)
	for _, p := range st.Peer {
		ip := ownerMacIPv4(st.Self, p, now)
		if !ip.IsValid() {
			continue
		}
		// The tailnet DNS label is for display only. Never dial a browser-supplied address.
		name, _, _ := strings.Cut(p.DNSName, ".")
		if name == "" {
			name = ip.String()
		}
		out = append(out, Device{ID: string(p.ID), Name: name, IP: ip.String()})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name == out[j].Name {
			return out[i].ID < out[j].ID
		}
		return out[i].Name < out[j].Name
	})
	return Status{Devices: out, ViewerAvailable: embeddedAvailable()}, nil
}

type macRoute struct {
	controller tailcfg.StableNodeID
	owner      tailcfg.UserID
	source     netip.Addr
	target     netip.AddrPort
}

func (v *linuxViewer) resolve(ctx context.Context, id string) (macRoute, error) {
	st, source, err := v.status(ctx)
	if err != nil {
		return macRoute{}, err
	}
	// A launch needs only one verified address. Avoid constructing or
	// sorting the device picker twice, and reject ambiguous stable IDs.
	var ip netip.Addr
	for _, p := range st.Peer {
		if p == nil || string(p.ID) != id {
			continue
		}
		if ip.IsValid() {
			return macRoute{}, ErrIdentity
		}
		ip = ownerMacIPv4(st.Self, p, time.Now())
		if !ip.IsValid() {
			return macRoute{}, ErrIdentity
		}
	}
	if !ip.IsValid() {
		return macRoute{}, ErrIdentity
	}
	target := netip.AddrPortFrom(ip, 5900)
	who, err := v.node.WhoIs(ctx, target.String())
	if err != nil || who == nil || who.Node == nil || who.UserProfile == nil {
		return macRoute{}, ErrIdentity
	}
	n := who.Node
	if string(n.StableID) != id || n.User != st.Self.UserID || who.UserProfile.ID != n.User || n.IsTagged() ||
		n.Sharer != 0 || n.Expired || (!n.KeyExpiry.IsZero() && !time.Now().Before(n.KeyExpiry)) ||
		!slices.Contains(n.Addresses, netip.PrefixFrom(ip, ip.BitLen())) {
		return macRoute{}, ErrIdentity
	}
	return macRoute{st.Self.ID, st.Self.UserID, source, target}, nil
}

// connect uses one socket for compatibility checks and the embedded session.
// Reopening the connection after validation would allow a different server
// or a different authentication offer to reach the viewer.
func (v *linuxViewer) connect(ctx context.Context, id string) (net.Conn, error) {
	route, err := v.resolve(ctx, id)
	if err != nil {
		return nil, err
	}
	conn, err := v.dial(ctx, "tcp4", route.target.String())
	if err != nil {
		return nil, ErrUnreachable
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	err = verifyConnection(ctx, conn, route)
	if err == nil {
		// Both the controller and the peer must still belong to the same
		// owner after the network wait.
		if current, resolveErr := v.resolve(ctx, id); resolveErr != nil || current != route {
			err = ErrIdentity
		}
	}
	// The request context ends once the session is handed off. Ensure no
	// cancellation callback or preflight deadline can close the live stream.
	if stopped := stop(); err == nil && (!stopped || ctx.Err() != nil || conn.SetDeadline(time.Time{}) != nil) {
		err = ErrUnreachable
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func verifyConnection(ctx context.Context, conn net.Conn, route macRoute) error {
	local, localOK := conn.LocalAddr().(*net.TCPAddr)
	remote, remoteOK := conn.RemoteAddr().(*net.TCPAddr)
	if !localOK || !remoteOK || local.AddrPort().Addr().Unmap() != route.source ||
		remote.AddrPort().Addr().Unmap() != route.target.Addr() || remote.AddrPort().Port() != route.target.Port() {
		return ErrIdentity
	}
	if deadline, ok := ctx.Deadline(); ok && conn.SetDeadline(deadline) != nil {
		return ErrUnreachable
	}
	return checkAccountAuth(conn)
}

func checkAccountAuth(conn io.ReadWriter) error {
	var banner [12]byte
	if _, err := io.ReadFull(conn, banner[:]); err != nil {
		return ErrUnreachable
	}
	switch string(banner[:]) {
	case "RFB 003.889\n", "RFB 003.008\n":
	default:
		return ErrUnsupported
	}
	if n, err := io.WriteString(conn, "RFB 003.008\n"); err != nil || n != len(banner) {
		return ErrUnreachable
	}
	var count [1]byte
	if _, err := io.ReadFull(conn, count[:]); err != nil {
		return ErrUnreachable
	}
	var types [255]byte
	offered := types[:count[0]]
	if _, err := io.ReadFull(conn, offered); err != nil {
		return ErrUnreachable
	}
	// Stop before selecting an authentication method. Decline servers that
	// also offer anonymous access or a legacy VNC password.
	if !slices.Contains(offered, 30) || slices.Contains(offered, 1) || slices.Contains(offered, 2) {
		return ErrUnsupported
	}
	return nil
}

func (v *linuxViewer) Launch(ctx context.Context, id, dashboardOrigin string) (Session, error) {
	if !embeddedAvailable() {
		return nil, ErrViewer
	}
	conn, err := v.connect(ctx, id)
	if err != nil {
		return nil, err
	}
	session, err := startEmbedded(conn, dashboardOrigin)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return session, nil
}
