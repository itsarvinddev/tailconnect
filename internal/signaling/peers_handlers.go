package signaling

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/storage"
)

func canonicalTailnetPeerID(login string) string {
	return "tailnet:" + strings.ToLower(strings.TrimSpace(login))
}

func toProtocolPeerTrust(p storage.PeerRecord) protocol.PeerTrustEntry {
	return protocol.PeerTrustEntry{
		ID:                p.ID,
		NodeStableID:      p.NodeStableID,
		DisplayName:       p.DisplayName,
		TailnetLogin:      p.TailnetLogin,
		Trusted:           p.Trusted,
		AllowInputDefault: p.AllowInputDefault,
		LastSeenAt:        p.LastSeenAt,
		CreatedAt:         p.CreatedAt,
	}
}

func applyPeerTrustPolicy(rec *storage.PeerRecord, trusted, allowInputDefault bool) {
	rec.Trusted = trusted
	rec.AllowInputDefault = trusted && allowInputDefault
}

func (s *Server) findStoredPeerByLogin(ctx context.Context, login string) (storage.PeerRecord, bool) {
	norm := strings.ToLower(strings.TrimSpace(login))
	if norm == "" || s.store == nil {
		return storage.PeerRecord{}, false
	}
	peers, err := s.store.ListPeers(ctx)
	if err != nil {
		return storage.PeerRecord{}, false
	}
	var best storage.PeerRecord
	found := false
	for _, p := range peers {
		if strings.ToLower(strings.TrimSpace(p.TailnetLogin)) != norm {
			continue
		}
		if !found || (p.Trusted && !best.Trusted) || p.LastSeenAt.After(best.LastSeenAt) {
			best = p
			found = true
		}
	}
	return best, found
}

func (s *Server) handleListStoredPeers(w http.ResponseWriter, r *http.Request) {
	out := make([]protocol.PeerTrustEntry, 0)
	if s.store != nil {
		peers, err := s.store.ListPeers(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "peers_query_failed", err.Error())
			return
		}
		for _, p := range peers {
			out = append(out, toProtocolPeerTrust(p))
		}
	}
	writeJSON(w, http.StatusOK, protocol.ListPeersResponse{Peers: out})
}

func (s *Server) handleUpsertTrustedPeer(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "peer storage is not enabled")
		return
	}
	var req protocol.UpsertTrustedPeerRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, "invalid_peer", err.Error())
		return
	}

	login := strings.TrimSpace(req.TailnetLogin)
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		displayName = login
	}
	now := time.Now().UTC()

	rec := storage.PeerRecord{
		ID:           canonicalTailnetPeerID(login),
		NodeStableID: strings.TrimSpace(req.NodeStableID),
		DisplayName:  displayName,
		TailnetLogin: login,
		LastSeenAt:   now,
		CreatedAt:    now,
	}
	applyPeerTrustPolicy(&rec, req.Trusted, req.AllowInputDefault)
	if existing, ok := s.findStoredPeerByLogin(r.Context(), login); ok {
		rec.ID = existing.ID
		if !existing.CreatedAt.IsZero() {
			rec.CreatedAt = existing.CreatedAt
		}
		if rec.NodeStableID == "" {
			rec.NodeStableID = existing.NodeStableID
		}
	}

	if err := s.store.UpsertPeer(r.Context(), rec); err != nil {
		writeError(w, http.StatusInternalServerError, "peer_save_failed", err.Error())
		return
	}
	s.recordAudit(r.Context(), "", "p_host", "peer.trust_updated", map[string]any{
		"peer_id":             rec.ID,
		"tailnet_login":       rec.TailnetLogin,
		"trusted":             rec.Trusted,
		"allow_input_default": rec.AllowInputDefault,
	})
	writeJSON(w, http.StatusOK, toProtocolPeerTrust(rec))
}

func (s *Server) handleUpdatePeerTrust(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "peer storage is not enabled")
		return
	}
	peerID := strings.TrimSpace(r.PathValue("id"))
	if peerID == "" {
		writeError(w, http.StatusBadRequest, "missing_peer_id", "peer id is required")
		return
	}
	var req protocol.UpdatePeerTrustRequest
	if err := decodeStrictJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	peers, err := s.store.ListPeers(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "peers_query_failed", err.Error())
		return
	}
	var target storage.PeerRecord
	found := false
	for _, p := range peers {
		if p.ID == peerID {
			target = p
			found = true
			break
		}
	}
	if !found {
		writeError(w, http.StatusNotFound, "peer_not_found", "peer record not found")
		return
	}

	trusted := target.Trusted
	if req.Trusted != nil {
		if *req.Trusted && strings.TrimSpace(target.TailnetLogin) == "" {
			writeError(w, http.StatusUnprocessableEntity, "tailnet_login_required",
				"only WhoIs-verified Tailscale peers may be marked trusted")
			return
		}
		trusted = *req.Trusted
	}
	allowInput := target.AllowInputDefault
	if req.AllowInputDefault != nil {
		allowInput = *req.AllowInputDefault
	}
	applyPeerTrustPolicy(&target, trusted, allowInput)

	if err := s.store.UpsertPeer(r.Context(), target); err != nil {
		writeError(w, http.StatusInternalServerError, "peer_save_failed", err.Error())
		return
	}
	s.recordAudit(r.Context(), "", "p_host", "peer.trust_updated", map[string]any{
		"peer_id":             target.ID,
		"tailnet_login":       target.TailnetLogin,
		"trusted":             target.Trusted,
		"allow_input_default": target.AllowInputDefault,
	})
	writeJSON(w, http.StatusOK, toProtocolPeerTrust(target))
}

func (s *Server) handleDeleteStoredPeer(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "storage_unavailable", "peer storage is not enabled")
		return
	}
	peerID := strings.TrimSpace(r.PathValue("id"))
	if peerID == "" {
		writeError(w, http.StatusBadRequest, "missing_peer_id", "peer id is required")
		return
	}
	if err := s.store.DeletePeer(r.Context(), peerID); err != nil {
		writeError(w, http.StatusInternalServerError, "peer_delete_failed", err.Error())
		return
	}
	s.recordAudit(r.Context(), "", "p_host", "peer.removed", map[string]any{
		"peer_id": peerID,
	})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": peerID})
}
