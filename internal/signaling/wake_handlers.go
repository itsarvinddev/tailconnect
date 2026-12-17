package signaling

import (
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/itsarvinddev/tailconnect/internal/tailnet"
	"github.com/itsarvinddev/tailconnect/internal/wol"
)

type wakeRequest struct {
	MAC       string `json:"mac"`
	Broadcast string `json:"broadcast"`
	Peer      string `json:"peer"`
}

type wakeResponse struct {
	OK      bool   `json:"ok"`
	MAC     string `json:"mac"`
	Via     string `json:"via"`
	Relayed bool   `json:"relayed"`
}

type wakeTarget struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	DNS       string `json:"dns"`
	MAC       string `json:"mac"`
	Broadcast string `json:"broadcast"`
	Subnet    string `json:"subnet"`
	Online    bool   `json:"online"`
}

type wakeTargetsResponse struct {
	Targets []wakeTarget    `json:"targets"`
	LAN     []wol.Interface `json:"lan"`
}

type lanResponse struct {
	LAN []wol.Interface `json:"lan"`
}

func (s *Server) AttachWakeManager(m *wol.Manager) {
	if s == nil {
		return
	}
	s.wakeMgr.Store(m)
}

func (s *Server) DetachWakeManager() {
	if s == nil {
		return
	}
	s.wakeMgr.Store(nil)
}

func (s *Server) wakeManager() *wol.Manager {
	if s == nil {
		return nil
	}
	return s.wakeMgr.Load()
}

func (s *Server) wakeCallerAllowed(r *http.Request) (bool, string) {
	return s.isHostRequest(r)
}

func (s *Server) requireWakeCaller(w http.ResponseWriter, r *http.Request) (string, bool) {
	allowed, actor := s.wakeCallerAllowed(r)
	if allowed {
		return actor, true
	}
	s.recordAudit(r.Context(), "", actor, "wake_denied", map[string]any{
		"method": r.Method,
		"path":   r.URL.Path,
		"remote": remoteHost(r.RemoteAddr),
	})
	writeError(w, http.StatusForbidden, "host_only",
		"this endpoint is restricted to the TailConnect host")
	return "", false
}

func (s *Server) handleWake(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireWakeCaller(w, r)
	if !ok {
		return
	}

	var req wakeRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	s.refreshWakePeers(r.Context())
	mgr := s.wakeManager()
	if mgr == nil {
		writeError(w, http.StatusServiceUnavailable, "wake_unavailable",
			"Wake-on-LAN is not configured on this host")
		return
	}

	result, err := mgr.Wake(r.Context(), wol.WakeRequest{
		MAC:       req.MAC,
		Broadcast: req.Broadcast,
		Peer:      req.Peer,
	})
	if err != nil {
		writeWakeError(w, err)
		return
	}

	s.recordAudit(r.Context(), "", actor, "wake.sent", map[string]any{
		"mac":     result.MAC,
		"via":     result.Via,
		"relayed": result.Relayed,
		"remote":  remoteHost(r.RemoteAddr),
	})
	writeJSON(w, http.StatusOK, wakeResponse{
		OK:      true,
		MAC:     result.MAC,
		Via:     result.Via,
		Relayed: result.Relayed,
	})
}

func (s *Server) handleListWakeTargets(w http.ResponseWriter, r *http.Request) {
	if allowed, _ := s.isHostRequest(r); !allowed {
		writeError(w, 403, "host_only", "wake target inspection requires host identity")
		return
	}

	s.refreshWakePeers(r.Context())

	mgr := s.wakeManager()
	var cached []wol.PeerInfo
	if mgr != nil && mgr.Cache != nil {
		cached = mgr.Cache.List()
	}

	var peers []tailnet.PeerInfo
	if s.node != nil {
		if list, err := s.node.Peers(r.Context()); err == nil {
			peers = list
		}
	}

	lan := []wol.Interface{}
	if mgr != nil {
		if ifaces, err := mgr.LAN(); err == nil {
			lan = ifaces
		}
	}

	writeJSON(w, http.StatusOK, wakeTargetsResponse{
		Targets: mergeWakeTargets(peers, cached),
		LAN:     lan,
	})
}

func (s *Server) handleListLAN(w http.ResponseWriter, r *http.Request) {
	if allowed, _ := s.isHostRequest(r); !allowed {
		writeError(w, 403, "host_only", "LAN inspection requires host identity")
		return
	}

	lan := []wol.Interface{}
	if mgr := s.wakeManager(); mgr != nil {
		if ifaces, err := mgr.LAN(); err == nil {
			lan = ifaces
		}
	}
	writeJSON(w, http.StatusOK, lanResponse{LAN: lan})
}

func mergeWakeTargets(peers []tailnet.PeerInfo, cached []wol.PeerInfo) []wakeTarget {
	cache := wol.NewPeerCache()
	for _, entry := range cached {
		cache.Upsert(entry)
	}

	out := make([]wakeTarget, 0, len(cached))
	seen := make(map[string]struct{}, len(cached))

	for _, peer := range peers {
		entry, ok := cache.Find(firstNonEmpty(peer.ID, peer.DNSName, peer.HostName, peer.DisplayName))
		if !ok || strings.TrimSpace(entry.MAC) == "" {
			continue
		}
		key := wakeTargetKey(entry)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, wakeTarget{
			ID:        firstNonEmpty(entry.ID, peer.ID),
			Name:      firstNonEmpty(entry.Name, peer.HostName, peer.DisplayName),
			DNS:       firstNonEmpty(entry.DNS, peer.DNSName),
			MAC:       entry.MAC,
			Broadcast: entry.Broadcast,
			Subnet:    entry.Subnet,
			Online:    peer.Online,
		})
	}

	for _, entry := range cached {
		if strings.TrimSpace(entry.MAC) == "" {
			continue
		}
		key := wakeTargetKey(entry)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, wakeTarget{
			ID:        entry.ID,
			Name:      entry.Name,
			DNS:       entry.DNS,
			MAC:       entry.MAC,
			Broadcast: entry.Broadcast,
			Subnet:    entry.Subnet,
			Online:    false,
		})
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func wakeTargetKey(entry wol.PeerInfo) string {
	if id := strings.ToLower(strings.TrimSpace(entry.ID)); id != "" {
		return id
	}
	return strings.ToLower(strings.TrimSpace(entry.MAC))
}

func writeWakeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, wol.ErrInvalidMAC):
		writeError(w, http.StatusBadRequest, "invalid_mac",
			"Invalid MAC address. Expected XX:XX:XX:XX:XX:XX.")
	case errors.Is(err, wol.ErrBroadcastNotAllowed):
		writeError(w, http.StatusBadRequest, "broadcast_not_allowed", err.Error())
	case errors.Is(err, wol.ErrTargetNotFound):
		writeError(w, http.StatusNotFound, "wake_target_not_found", err.Error())
	case errors.Is(err, wol.ErrUnreachable):
		writeError(w, http.StatusConflict, "wake_unreachable", err.Error())
	case errors.Is(err, wol.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "wake_unavailable",
			"Wake-on-LAN is not configured on this host")
	default:
		writeError(w, http.StatusInternalServerError, "wake_failed", err.Error())
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
