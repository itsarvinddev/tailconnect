package signaling

import (
	"net/http"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

// handleListDeviceInvites returns the cross-tailnet share invites currently
// outstanding for this host's own Tailscale device.
func (s *Server) handleListDeviceInvites(w http.ResponseWriter, r *http.Request) {
	client, deviceID, ok := s.deviceInviteTarget(w)
	if !ok {
		return
	}

	invites, err := client.ListInvites(r.Context(), deviceID)
	if err != nil {
		writeError(w, http.StatusBadGateway, "invite_list_failed", err.Error())
		return
	}

	out := make([]protocol.DeviceInvite, 0, len(invites))
	for _, inv := range invites {
		out = append(out, toProtocolInvite(inv))
	}
	writeJSON(w, http.StatusOK, protocol.DeviceInvitesResponse{DeviceID: deviceID, Invites: out})
}

// handleCreateDeviceInvite mints a one-click cross-tailnet share invite for this
// host, so a guest on a different Tailscale organization can join without any
// admin-console work.
func (s *Server) handleCreateDeviceInvite(w http.ResponseWriter, r *http.Request) {
	client, deviceID, ok := s.deviceInviteTarget(w)
	if !ok {
		return
	}

	var req protocol.CreateDeviceInviteRequest
	if err := decodeOptionalJSON(r.Body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	invite, err := client.CreateInvite(r.Context(), tailnet.DeviceInviteRequest{
		DeviceID:      deviceID,
		MultiUse:      req.MultiUse,
		AllowExitNode: req.AllowExitNode,
		Email:         req.Email,
	})
	if err != nil {
		writeError(w, http.StatusBadGateway, "invite_create_failed", err.Error())
		return
	}

	// The invite URL is a credential: audit only the opaque id.
	s.recordAudit(r.Context(), "", "p_host", "tailnet.invite_created", map[string]any{
		"invite_id": invite.ID,
		"multi_use": req.MultiUse,
	})
	writeJSON(w, http.StatusOK, toProtocolInvite(invite))
}

// handleDeleteDeviceInvite revokes a previously created invite.
func (s *Server) handleDeleteDeviceInvite(w http.ResponseWriter, r *http.Request) {
	if s.deviceInvites == nil {
		writeError(w, http.StatusServiceUnavailable, "invites_unavailable",
			"device invites require TAILASSIST_TS_API_KEY")
		return
	}

	inviteID := r.PathValue("id")
	if inviteID == "" {
		writeError(w, http.StatusBadRequest, "missing_invite_id", "invite id is required")
		return
	}
	if err := s.deviceInvites.DeleteInvite(r.Context(), inviteID); err != nil {
		writeError(w, http.StatusBadGateway, "invite_delete_failed", err.Error())
		return
	}
	s.recordAudit(r.Context(), "", "p_host", "tailnet.invite_revoked", map[string]any{"invite_id": inviteID})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": inviteID})
}

// deviceInviteTarget resolves the client and this node's own device id, writing
// the appropriate error response when either is unavailable.
func (s *Server) deviceInviteTarget(w http.ResponseWriter) (tailnet.DeviceInviteClient, string, bool) {
	if s.deviceInvites == nil {
		writeError(w, http.StatusServiceUnavailable, "invites_unavailable",
			"device invites require TAILASSIST_TS_API_KEY")
		return nil, "", false
	}
	if s.node == nil {
		writeError(w, http.StatusServiceUnavailable, "node_unavailable", "tailnet node is not running")
		return nil, "", false
	}
	deviceID := s.node.Status().SelfDeviceID
	if deviceID == "" {
		writeError(w, http.StatusConflict, "device_id_unknown",
			"this node's Tailscale device id is not known yet")
		return nil, "", false
	}
	return s.deviceInvites, deviceID, true
}

func toProtocolInvite(inv tailnet.DeviceInviteResponse) protocol.DeviceInvite {
	return protocol.DeviceInvite{
		ID:        inv.ID,
		InviteURL: inv.InviteURL,
		CreatedAt: inv.CreatedAt,
		Accepted:  inv.Accepted,
	}
}
