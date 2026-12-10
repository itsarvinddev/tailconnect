package signaling

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/itsarvinddev/tailassist/internal/tailnet"
	"github.com/itsarvinddev/tailassist/internal/wol"
)

// wakeRequest is the POST /api/wake body. Every field is optional on the wire;
// the manager decides whether the combination resolves to a target.
//
// The field set is closed on purpose (protocol.DecodeJSON rejects unknown
// fields), so a client cannot smuggle extra routing hints past the guard.
type wakeRequest struct {
	MAC       string `json:"mac"`
	Broadcast string `json:"broadcast"`
	Peer      string `json:"peer"`
}

// wakeResponse is the POST /api/wake success body.
type wakeResponse struct {
	OK      bool   `json:"ok"`
	MAC     string `json:"mac"`
	Via     string `json:"via"`
	Relayed bool   `json:"relayed"`
}

// wakeTarget is one wakeable device. It is only emitted when a MAC is known:
// without one there is nothing this host could send, and listing the peer
// anyway would invite an operator to click a button that cannot work.
type wakeTarget struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	DNS       string `json:"dns"`
	MAC       string `json:"mac"`
	Broadcast string `json:"broadcast"`
	Subnet    string `json:"subnet"`
	Online    bool   `json:"online"`
}

// wakeTargetsResponse is the GET /api/wake/targets body.
type wakeTargetsResponse struct {
	Targets []wakeTarget    `json:"targets"`
	LAN     []wol.Interface `json:"lan"`
}

// lanResponse is the GET /api/lan body.
type lanResponse struct {
	LAN []wol.Interface `json:"lan"`
}

// wakeManagers holds the per-server Wake-on-LAN manager.
//
// It lives in a side table rather than on Server so this file can ship without
// touching handler.go: attach the manager right after NewServer, or replace
// wakeManager with a plain struct field if you would rather wire it through
// ServerConfig. Either way the handlers below do not change.
var wakeManagers sync.Map // map[*Server]*wol.Manager

// AttachWakeManager binds a Wake-on-LAN manager to s. A nil manager detaches.
func (s *Server) AttachWakeManager(m *wol.Manager) {
	if m == nil {
		wakeManagers.Delete(s)
		return
	}
	wakeManagers.Store(s, m)
}

// DetachWakeManager removes any manager bound to s. Tests call it on cleanup
// so a long-running test binary does not accumulate dead servers.
func (s *Server) DetachWakeManager() { wakeManagers.Delete(s) }

func (s *Server) wakeManager() *wol.Manager {
	if s == nil {
		return nil
	}
	if m, ok := wakeManagers.Load(s); ok {
		if manager, ok := m.(*wol.Manager); ok {
			return manager
		}
	}
	return nil
}

// wakeCallerAllowed reports whether r may trigger or inspect a wake, and the
// actor id to record in the audit trail.
//
// Wake is a host capability, so a caller must prove it is the host (loopback,
// the node's own tailnet address, or the node's own login) or be a tailnet
// peer whose identity WhoIs can verify. The second half is what makes
// peer-to-peer relay work: the relay hop arrives from another TailAssist host
// on the same tailnet, which is never the *local* host. A public Funnel guest
// or a plain internet caller fails WhoIs outright and stays rejected — which
// is the property that matters, because a wake endpoint reachable from Funnel
// would let an anonymous visitor power on machines.
func (s *Server) wakeCallerAllowed(r *http.Request) (bool, string) {
	if allowed, actor := s.isHostRequest(r); allowed {
		return true, actor
	}
	if s.node == nil {
		return false, remoteHost(r.RemoteAddr)
	}

	ctx, cancel := context.WithTimeout(r.Context(), whoisTimeout)
	defer cancel()

	identity, err := s.node.WhoIs(ctx, r.RemoteAddr)
	if err != nil || strings.TrimSpace(identity.LoginName) == "" {
		return false, remoteHost(r.RemoteAddr)
	}
	return true, identity.LoginName
}

// requireWakeCaller rejects a caller that cannot prove it is the host or a
// verified tailnet peer. It writes the 403 and returns false when unauthorized.
func (s *Server) requireWakeCaller(w http.ResponseWriter, r *http.Request) (string, bool) {
	allowed, actor := s.wakeCallerAllowed(r)
	if allowed {
		return actor, true
	}
	s.recordAudit(r.Context(), "", actor, "wake_denied", map[string]any{
		"method": r.Method,
		// Path only: a query string can carry room tokens and PINs.
		"path":   r.URL.Path,
		"remote": remoteHost(r.RemoteAddr),
	})
	writeError(w, http.StatusForbidden, "host_only",
		"this endpoint is restricted to the TailAssist host")
	return "", false
}

// handleWake serves host-only POST /api/wake: it resolves a target, sends the
// magic packet on this host's LAN when it can, and falls back to relaying
// through an online peer that is on the target's segment.
func (s *Server) handleWake(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireWakeCaller(w, r)
	if !ok {
		return
	}

	mgr := s.wakeManager()
	if mgr == nil {
		writeError(w, http.StatusServiceUnavailable, "wake_unavailable",
			"Wake-on-LAN is not configured on this host")
		return
	}

	var req wakeRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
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

// handleListWakeTargets serves host-only GET /api/wake/targets: every peer
// with a known MAC, plus this host's own wakeable LAN segments.
func (s *Server) handleListWakeTargets(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireWakeCaller(w, r); !ok {
		return
	}

	// Learn (or refresh) peer MAC/subnet data from the machines that own them.
	s.refreshWakePeers(r.Context())

	mgr := s.wakeManager()
	var cached []wol.PeerInfo
	if mgr != nil && mgr.Cache != nil {
		cached = mgr.Cache.List()
	}

	// A tailnet that is down, logged out, or simply not configured must not
	// fail this route: the LAN half of the answer is still useful, and the
	// cache may already hold every MAC the operator cares about.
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

// handleListLAN serves host-only GET /api/lan: this host's wakeable IPv4
// segments and nothing else.
func (s *Server) handleListLAN(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireWakeCaller(w, r); !ok {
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

// mergeWakeTargets joins the live tailnet peer list with the cached wake
// metadata. A tailnet peer is emitted only when the cache knows its MAC, and
// a cached entry the tailnet no longer reports is still emitted so an offline
// device — the one you most want to wake — does not vanish from the list.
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
