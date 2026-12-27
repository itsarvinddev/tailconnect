package signaling

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

func (s *Server) handleTailnetStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, toProtocolTailnetStatus(s.currentNodeStatus()))
}

func collectLocalInterfaceIPs() map[string]struct{} {
	ips := make(map[string]struct{})
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ips
	}
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil || ip.IsLoopback() {
			continue
		}
		ips[strings.ToLower(ip.String())] = struct{}{}
	}
	return ips
}

func normalizeMachineLabel(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(s, ".local")
	if dot := strings.IndexByte(s, '.'); dot > 0 {
		s = s[:dot]
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func peerMatchesCurrentOS(peerOS string) bool {
	p := strings.ToLower(strings.TrimSpace(peerOS))
	if p == "" {
		return true
	}
	switch runtime.GOOS {
	case "darwin":
		return p == "macos" || p == "darwin"
	case "linux":
		return p == "linux"
	case "windows":
		return p == "windows"
	default:
		return p == runtime.GOOS
	}
}

func isCurrentMachinePeer(p tailnet.PeerInfo, st tailnet.NodeStatus, localIPs map[string]struct{}, osHostNorm string) bool {
	if st.MagicDNSName != "" && p.DNSName != "" && strings.EqualFold(strings.TrimSuffix(p.DNSName, "."), strings.TrimSuffix(st.MagicDNSName, ".")) {
		return true
	}
	for _, ip := range p.TailnetIPs {
		norm := strings.ToLower(strings.TrimSpace(ip))
		if norm == "" {
			continue
		}
		if _, ok := localIPs[norm]; ok {
			return true
		}
		for _, selfIP := range st.TailnetIPs {
			if strings.EqualFold(norm, strings.TrimSpace(selfIP)) {
				return true
			}
		}
	}
	if osHostNorm != "" && peerMatchesCurrentOS(p.OS) {
		if normalizeMachineLabel(p.HostName) == osHostNorm {
			return true
		}
		if p.DNSName != "" && normalizeMachineLabel(p.DNSName) == osHostNorm {
			return true
		}
	}
	return false
}

func isLikelyTailConnectHostname(hostname, dnsName string) bool {
	h := strings.ToLower(strings.TrimSpace(hostname))
	d := strings.ToLower(strings.TrimSpace(dnsName))
	for _, name := range []string{"tailassist", "tailconnect"} {
		if h == name || strings.HasPrefix(h, name+"-") || strings.HasPrefix(d, name+".") || strings.HasPrefix(d, name+"-") {
			return true
		}
	}
	return false
}

func (s *Server) handleTailnetPeers(w http.ResponseWriter, r *http.Request) {
	if s.node == nil {
		writeJSON(w, http.StatusOK, protocol.TailnetPeersResponse{Peers: []protocol.TailnetPeer{}})
		return
	}
	peers, err := s.node.Peers(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "peers_unavailable", err.Error())
		return
	}
	st := s.currentNodeStatus()
	localIPs := collectLocalInterfaceIPs()
	osHost, _ := os.Hostname()
	osHostNorm := normalizeMachineLabel(osHost)

	s.forgetMissingPeerProbes(peers)
	force := r.URL.Query().Get("refresh") == "1"
	isSelf := make([]bool, len(peers))
	var pending []<-chan struct{}
	for i, p := range peers {
		isSelf[i] = isCurrentMachinePeer(p, st, localIPs, osHostNorm)
		if isSelf[i] {
			continue
		}
		if done := s.startPeerProbe(p, force); done != nil {
			pending = append(pending, done)
		}
	}
	waitForPeerProbes(r.Context(), pending, peerProbeListWait)

	out := make([]protocol.TailnetPeer, 0, len(peers))
	for i, p := range peers {
		var probe cachedPeerProbe
		if !isSelf[i] {
			probe = s.peerProbeSnapshot(p)
		}
		out = append(out, protocol.TailnetPeer{
			ID:               p.ID,
			HostName:         p.HostName,
			MachineName:      probe.machineName,
			DNSName:          p.DNSName,
			OS:               p.OS,
			LoginName:        p.LoginName,
			DisplayName:      p.DisplayName,
			TailnetIPs:       p.TailnetIPs,
			Tags:             p.Tags,
			Online:           p.Online,
			Active:           p.Active,
			IsCurrentMachine: isSelf[i],
			IsTailConnect:     probe.isTailConnect,
			CanRemoteControl: probe.canRemoteControl,
			DirectAddr:       p.DirectAddr,
			Relay:            p.Relay,
			LastSeen:         p.LastSeen,
		})
	}
	writeJSON(w, http.StatusOK, protocol.TailnetPeersResponse{Peers: out})
}

func waitForPeerProbes(ctx context.Context, pending []<-chan struct{}, limit time.Duration) {
	if len(pending) == 0 {
		return
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	for _, done := range pending {
		select {
		case <-done:
		case <-timer.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

func (s *Server) handleTailnetLogin(w http.ResponseWriter, r *http.Request) {
	if s.node == nil {
		writeError(w, http.StatusServiceUnavailable, "tailnet_unavailable", "tailnet node is not initialized")
		return
	}
	authURL, err := s.node.StartLogin(r.Context())
	if err != nil {
		if errors.Is(err, tailnet.ErrLoginNotRequired) {
			st := s.node.Status()
			writeJSON(w, http.StatusOK, protocol.TailnetLoginResponse{
				BackendState: st.BackendState,
				Ready:        st.Ready,
			})
			return
		}
		writeError(w, http.StatusBadGateway, "login_failed", err.Error())
		return
	}
	st := s.node.Status()
	if authURL == "" {
		authURL = st.AuthURL
	}
	writeJSON(w, http.StatusOK, protocol.TailnetLoginResponse{
		AuthURL:      authURL,
		BackendState: st.BackendState,
		Ready:        st.Ready,
	})
}

func (s *Server) handleTailnetFunnel(w http.ResponseWriter, r *http.Request) {
	var req protocol.TailnetFunnelRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if s.funnel == nil {
		writeError(w, http.StatusNotImplemented, "funnel_unsupported", tailnet.ErrFunnelUnsupported.Error())
		return
	}
	st, err := s.funnel.SetFunnelEnabled(r.Context(), req.Enabled)
	if err != nil {
		if errors.Is(err, tailnet.ErrFunnelUnsupported) {
			writeError(w, http.StatusNotImplemented, "funnel_unsupported", err.Error())
			return
		}
		if errors.Is(err, tailnet.ErrNodeNotReady) {
			writeError(w, http.StatusConflict, "node_not_ready", err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, "funnel_error", err.Error())
		return
	}
	if req.Enabled && s.manager != nil {
		if roomID := strings.TrimSpace(req.RoomID); roomID != "" {
			if _, err := s.manager.SetRoomMode(roomID, protocol.RoomModeGuestFunnel); err == nil {
				s.applyRoomTransportPolicy(roomID)
			}
		}
	}
	writeJSON(w, http.StatusOK, toProtocolTailnetStatus(st))
}

func (s *Server) handleTailnetFunnelSetup(w http.ResponseWriter, r *http.Request) {
	node, ok := s.node.(tailnet.FunnelSetupNode)
	if !ok {
		writeError(w, http.StatusNotImplemented, "funnel_setup_unsupported", "public invites cannot be set up from this computer")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	setup, err := node.FunnelSetup(ctx)
	if err != nil {
		if errors.Is(err, tailnet.ErrNodeNotReady) {
			writeError(w, http.StatusConflict, "node_not_ready", "sign in to Tailscale first")
			return
		}
		writeError(w, http.StatusBadGateway, "funnel_setup_failed", "Tailscale did not return a setup link")
		return
	}
	resp := protocol.TailnetFunnelSetupResponse{Ready: setup.Ready}
	if !setup.Ready && setup.URL != "" {
		if safe, vErr := validateExternalBrowserURL(setup.URL, ""); vErr == nil {
			resp.URL = safe
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func toProtocolTailnetStatus(st tailnet.NodeStatus) protocol.TailnetStatusResponse {
	return protocol.TailnetStatusResponse{
		Mode:              st.Mode,
		Hostname:          st.Hostname,
		BackendState:      st.BackendState,
		Ready:             st.Ready,
		AuthURL:           st.AuthURL,
		TailnetName:       st.TailnetName,
		SelfLogin:         st.SelfLogin,
		SelfDisplayName:   st.SelfDisplayName,
		FunnelActive:      st.FunnelActive,
		FunnelURL:         st.FunnelURL,
		ListenAddr:        st.ListenAddr,
		LoopbackProxyAddr: st.LoopbackProxyAddr,
		TailnetIPs:        st.TailnetIPs,
		MagicDNSName:      st.MagicDNSName,
		Capabilities: protocol.TailnetCapabilities{
			MagicDNSEnabled: st.Capabilities.MagicDNSEnabled,
			HTTPSEnabled:    st.Capabilities.HTTPSEnabled,
			FunnelCapable:   st.Capabilities.FunnelCapable,
			CertDomains:     st.Capabilities.CertDomains,
			Warnings:        st.Capabilities.Warnings,
		},
		PeerCount:       st.PeerCount,
		OnlinePeerCount: st.OnlinePeerCount,
	}
}
