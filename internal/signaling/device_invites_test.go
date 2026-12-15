package signaling

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/protocol"
	"github.com/itsarvinddev/tailconnect/internal/storage"
	"github.com/itsarvinddev/tailconnect/internal/tailnet"
)

type fakeInviteClient struct {
	created  []tailnet.DeviceInviteRequest
	deleted  []string
	listCall int
	failWith error
}

func (f *fakeInviteClient) CreateInvite(_ context.Context, req tailnet.DeviceInviteRequest) (tailnet.DeviceInviteResponse, error) {
	if f.failWith != nil {
		return tailnet.DeviceInviteResponse{}, f.failWith
	}
	f.created = append(f.created, req)
	return tailnet.DeviceInviteResponse{
		ID:        "inv_1",
		InviteURL: "https://login.tailscale.com/invite/secret",
		CreatedAt: time.Unix(1700000000, 0).UTC(),
	}, nil
}

func (f *fakeInviteClient) ListInvites(context.Context, string) ([]tailnet.DeviceInviteResponse, error) {
	f.listCall++
	if f.failWith != nil {
		return nil, f.failWith
	}
	return []tailnet.DeviceInviteResponse{{ID: "inv_1", InviteURL: "https://login.tailscale.com/invite/secret"}}, nil
}

func (f *fakeInviteClient) DeleteInvite(_ context.Context, id string) error {
	if f.failWith != nil {
		return f.failWith
	}
	f.deleted = append(f.deleted, id)
	return nil
}

func newInviteServer(t *testing.T, client tailnet.DeviceInviteClient) (*Server, *storage.MemoryRepository) {
	t.Helper()
	// Peers resolve to a different login than the node's own, so host-only
	// routes are actually exercised.
	node := nodeReturning(malloryLogin)
	node.status.SelfDeviceID = "node-abc"
	store := storage.NewMemoryRepository()
	srv := NewServer(ServerConfig{
		Version:       "0.1.0-test",
		Manager:       NewManager(ManagerConfig{HostName: "invite-host"}),
		Node:          node,
		Store:         store,
		DeviceInvites: client,
	})
	t.Cleanup(func() { _ = srv.Close() })
	return srv, store
}

func bytesReader(body string) *bytes.Reader { return bytes.NewReader([]byte(body)) }

func hostCall(srv *Server, method, path, body string) *httptest.ResponseRecorder {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, bytesReader(body))
	}
	req.RemoteAddr = "127.0.0.1:51234"
	rec := httptest.NewRecorder()
	srv.PeerHandler(srv).ServeHTTP(rec, req)
	return rec
}

func TestDeviceInviteEndpoints(t *testing.T) {
	client := &fakeInviteClient{}
	srv, store := newInviteServer(t, client)

	rec := hostCall(srv, http.MethodPost, "/api/tailnet/invites", `{"multi_use":true,"email":"guest@example.com"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/tailnet/invites = %d (%s)", rec.Code, rec.Body.String())
	}
	if len(client.created) != 1 {
		t.Fatalf("expected one create call, got %d", len(client.created))
	}
	created := client.created[0]
	if created.DeviceID != "node-abc" || !created.MultiUse || created.Email != "guest@example.com" {
		t.Fatalf("unexpected create request: %+v", created)
	}

	// The invite URL is a credential and must never reach the audit log.
	logs, err := store.RecentAuditLogs(context.Background(), 10)
	if err != nil {
		t.Fatalf("read audit logs: %v", err)
	}
	found := false
	for _, entry := range logs {
		if entry.Action == "tailnet.invite_created" {
			found = true
			if containsSecret(entry.DetailJSON) {
				t.Fatalf("audit detail leaked the invite URL: %s", entry.DetailJSON)
			}
		}
	}
	if !found {
		t.Fatal("expected a tailnet.invite_created audit entry")
	}

	rec = hostCall(srv, http.MethodGet, "/api/tailnet/invites", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/tailnet/invites = %d", rec.Code)
	}
	var list protocol.DeviceInvitesResponse
	if err := json.NewDecoder(rec.Body).Decode(&list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if list.DeviceID != "node-abc" || len(list.Invites) != 1 || list.Invites[0].ID != "inv_1" {
		t.Fatalf("unexpected list response: %+v", list)
	}

	rec = hostCall(srv, http.MethodDelete, "/api/tailnet/invites/inv_1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE = %d (%s)", rec.Code, rec.Body.String())
	}
	if len(client.deleted) != 1 || client.deleted[0] != "inv_1" {
		t.Fatalf("unexpected delete calls: %v", client.deleted)
	}
}

func TestDeviceInviteEndpointsReportUnavailableAndFailures(t *testing.T) {
	srv, _ := newInviteServer(t, nil)
	if rec := hostCall(srv, http.MethodGet, "/api/tailnet/invites", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no client = %d, want 503", rec.Code)
	}

	failing := &fakeInviteClient{failWith: errors.New("tailscale rejected the key")}
	srv2, _ := newInviteServer(t, failing)
	if rec := hostCall(srv2, http.MethodPost, "/api/tailnet/invites", "{}"); rec.Code != http.StatusBadGateway {
		t.Fatalf("upstream failure = %d, want 502", rec.Code)
	}

	// A node that has not reported its device id yet must not be guessed at.
	node := nodeReturning(ownerLogin)
	node.status.SelfDeviceID = ""
	noID := NewServer(ServerConfig{
		Version:       "0.1.0-test",
		Manager:       NewManager(ManagerConfig{HostName: "invite-host"}),
		Node:          node,
		DeviceInvites: &fakeInviteClient{},
	})
	t.Cleanup(func() { _ = noID.Close() })
	if rec := hostCall(noID, http.MethodPost, "/api/tailnet/invites", "{}"); rec.Code != http.StatusConflict {
		t.Fatalf("unknown device id = %d, want 409", rec.Code)
	}
}

func TestDeviceInviteEndpointsAreHostOnly(t *testing.T) {
	client := &fakeInviteClient{}
	srv, _ := newInviteServer(t, client)

	req := httptest.NewRequest(http.MethodPost, "/api/tailnet/invites", bytesReader("{}"))
	req.RemoteAddr = "100.64.0.9:44321"
	rec := httptest.NewRecorder()
	srv.PeerHandler(srv).ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("peer create = %d, want 403", rec.Code)
	}
	if len(client.created) != 0 {
		t.Fatal("a peer must never mint an invite")
	}
}

func containsSecret(detail string) bool {
	return strings.Contains(detail, "invite/secret") || strings.Contains(detail, "login.tailscale.com")
}
