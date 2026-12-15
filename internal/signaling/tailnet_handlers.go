package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

type cachedPeerProbe struct {
	checkedAt        time.Time
	isTailAssist     bool
	machineName      string
	canRemoteControl bool
	lan              []protocol.LANInterface
}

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

func isLikelyTailAssistHostname(hostname, dnsName string) bool {
	h := strings.ToLower(strings.TrimSpace(hostname))
	d := strings.ToLower(strings.TrimSpace(dnsName))
	// The original node name remains in use so saved MagicDNS links keep working.
	for _, name := range []string{"tailassist", "tailconnect"} {
		if h == name || strings.HasPrefix(h, name+"-") || strings.HasPrefix(d, name+".") || strings.HasPrefix(d, name+"-") {
			return true
		}
	}
	return false
}

func (s *Server) probePeerTailAssistHealth(ctx context.Context, p tailnet.PeerInfo) cachedPeerProbe {
	const cacheTTL = 20 * time.Second
	now := time.Now()

	s.peerProbeMu.Lock()
	prev, hasPrev := s.peerProbeCache[p.ID]
	s.peerProbeMu.Unlock()

	if hasPrev && now.Sub(prev.checkedAt) < cacheTTL {
		return prev
	}

	if !p.Online || s.node == nil {
		return cachedPeerProbe{
			checkedAt:        now,
			isTailAssist:     prev.isTailAssist || isLikelyTailAssistHostname(p.HostName, p.DNSName),
			machineName:      prev.machineName,
			canRemoteControl: prev.canRemoteControl,
			lan:              prev.lan,
		}
	}

	var targetURLs []string
	for _, ip := range p.TailnetIPs {
		if !strings.Contains(ip, ":") {
			targetURLs = append(targetURLs, "http://"+ip+"/api/health")
			break
		}
	}
	if dns := strings.TrimSuffix(strings.TrimSpace(p.DNSName), "."); dns != "" {
		targetURLs = append(targetURLs, "https://"+dns+"/api/health")
	}

	probeCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()

	tr := &http.Transport{
		DialContext: s.node.DialContext,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Timeout:   750 * time.Millisecond,
		Transport: tr,
	}

	res := cachedPeerProbe{
		checkedAt:   now,
		machineName: prev.machineName,
		lan:         prev.lan,
	}
	for _, u := range targetURLs {
		req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, u, nil)
		if err != nil {
			continue
		}
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			continue
		}
		var health protocol.HealthResponse
		if json.Unmarshal(body, &health) == nil && health.Status == "ok" && health.Version != "" {
			res.isTailAssist = true
			if mn := strings.TrimSpace(health.MachineName); mn != "" {
				res.machineName = mn
			}
			res.canRemoteControl = health.InputReady
			res.lan = health.LAN
			break
		}
	}

	// Keep a known node visible if a health check failed temporarily.
	if !res.isTailAssist && isLikelyTailAssistHostname(p.HostName, p.DNSName) {
		res.isTailAssist = true
	}

	s.peerProbeMu.Lock()
	s.peerProbeCache[p.ID] = res
	s.peerProbeMu.Unlock()
	return res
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

	type peerResult struct {
		isSelf bool
		probe  cachedPeerProbe
	}
	results := make([]peerResult, len(peers))
	var wg sync.WaitGroup
	for i, p := range peers {
		isSelf := isCurrentMachinePeer(p, st, localIPs, osHostNorm)
		results[i].isSelf = isSelf
		if isSelf {
			continue
		}
		wg.Add(1)
		go func(idx int, peer tailnet.PeerInfo) {
			defer wg.Done()
			results[idx].probe = s.probePeerTailAssistHealth(r.Context(), peer)
		}(i, p)
	}
	wg.Wait()

	out := make([]protocol.TailnetPeer, 0, len(peers))
	for i, p := range peers {
		pr := results[i]
		out = append(out, protocol.TailnetPeer{
			ID:               p.ID,
			HostName:         p.HostName,
			MachineName:      pr.probe.machineName,
			DNSName:          p.DNSName,
			OS:               p.OS,
			LoginName:        p.LoginName,
			DisplayName:      p.DisplayName,
			TailnetIPs:       p.TailnetIPs,
			Tags:             p.Tags,
			Online:           p.Online,
			Active:           p.Active,
			IsCurrentMachine: pr.isSelf,
			IsTailAssist:     pr.probe.isTailAssist,
			CanRemoteControl: pr.probe.canRemoteControl,
			DirectAddr:       p.DirectAddr,
			Relay:            p.Relay,
			LastSeen:         p.LastSeen,
		})
	}
	writeJSON(w, http.StatusOK, protocol.TailnetPeersResponse{Peers: out})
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
