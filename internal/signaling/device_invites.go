package signaling

import (
	"net/http"
	"net/netip"
	"strings"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

const invitesUnavailableMessage = "invite links are not set up on this computer; share it from Tailscale instead"

func (s *Server) tailscaleShareURL() string {
	if s.node == nil {
		return ""
	}
	st := s.node.Status()
	if st.Mode != "tailnet" || !st.Ready {
		return ""
	}
	for _, ip := range st.TailnetIPs {
		if addr, err := netip.ParseAddr(strings.TrimSpace(ip)); err == nil && addr.Is4() {
			return "https://login.tailscale.com/admin/machines/" + addr.String()
		}
	}
	return ""
}

func (s *Server) handleListDeviceInvites(w http.ResponseWriter, r *http.Request) {
	if s.deviceInvites == nil {
		writeJSON(w, http.StatusOK, protocol.DeviceInvitesResponse{
			Invites:  []protocol.DeviceInvite{},
			ShareURL: s.tailscaleShareURL(),
		})
		return
	}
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
	writeJSON(w, http.StatusOK, protocol.DeviceInvitesResponse{
		DeviceID:  deviceID,
		Invites:   out,
		Available: true,
		ShareURL:  s.tailscaleShareURL(),
	})
}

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

	s.recordAudit(r.Context(), "", "p_host", "tailnet.invite_created", map[string]any{
		"invite_id": invite.ID,
		"multi_use": req.MultiUse,
	})
	writeJSON(w, http.StatusOK, toProtocolInvite(invite))
}

func (s *Server) handleDeleteDeviceInvite(w http.ResponseWriter, r *http.Request) {
	if s.deviceInvites == nil {
		writeError(w, http.StatusServiceUnavailable, "invites_unavailable", invitesUnavailableMessage)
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

func (s *Server) deviceInviteTarget(w http.ResponseWriter) (tailnet.DeviceInviteClient, string, bool) {
	if s.deviceInvites == nil {
		writeError(w, http.StatusServiceUnavailable, "invites_unavailable", invitesUnavailableMessage)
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
