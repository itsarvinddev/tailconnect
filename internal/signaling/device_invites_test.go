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
	rec := hostCall(srv, http.MethodGet, "/api/tailnet/invites", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list without invite client = %d, want 200", rec.Code)
	}
	var guided protocol.DeviceInvitesResponse
	if err := json.NewDecoder(rec.Body).Decode(&guided); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if guided.Available || guided.Invites == nil || len(guided.Invites) != 0 {
		t.Fatalf("list without invite client = %+v", guided)
	}
	rec = hostCall(srv, http.MethodPost, "/api/tailnet/invites", "{}")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("create without invite client = %d, want 503", rec.Code)
	}
	if body := rec.Body.String(); strings.Contains(body, "TAILCONNECT_") {
		t.Fatalf("error exposes a configuration variable: %s", body)
	}

	failing := &fakeInviteClient{failWith: errors.New("tailscale rejected the key")}
	srv2, _ := newInviteServer(t, failing)
	if rec := hostCall(srv2, http.MethodPost, "/api/tailnet/invites", "{}"); rec.Code != http.StatusBadGateway {
		t.Fatalf("upstream failure = %d, want 502", rec.Code)
	}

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

func TestDeviceInviteListOffersTailscaleSharingLink(t *testing.T) {
	node := nodeReturning(ownerLogin)
	node.status.Mode = "tailnet"
	node.status.Ready = true
	node.status.TailnetIPs = []string{"fd7a:115c:a1e0::1", "100.64.0.7"}
	srv := NewServer(ServerConfig{
		Version: "0.1.0-test",
		Manager: NewManager(ManagerConfig{HostName: "invite-host"}),
		Node:    node,
	})
	t.Cleanup(func() { _ = srv.Close() })

	rec := hostCall(srv, http.MethodGet, "/api/tailnet/invites", "")
	var list protocol.DeviceInvitesResponse
	if err := json.NewDecoder(rec.Body).Decode(&list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if list.ShareURL != "https://login.tailscale.com/admin/machines/100.64.0.7" {
		t.Fatalf("share url = %q", list.ShareURL)
	}

	node.status.Ready = false
	rec = hostCall(srv, http.MethodGet, "/api/tailnet/invites", "")
	list = protocol.DeviceInvitesResponse{}
	_ = json.NewDecoder(rec.Body).Decode(&list)
	if list.ShareURL != "" {
		t.Fatalf("signed-out node offered a share url: %q", list.ShareURL)
	}
}

type funnelSetupNode struct {
	*authzNode
	setup tailnet.FunnelSetup
	err   error
}

func (n *funnelSetupNode) FunnelSetup(context.Context) (tailnet.FunnelSetup, error) {
	return n.setup, n.err
}

func funnelSetupCall(t *testing.T, node tailnet.Node) (*httptest.ResponseRecorder, protocol.TailnetFunnelSetupResponse) {
	t.Helper()
	srv := NewServer(ServerConfig{
		Version: "0.1.0-test",
		Manager: NewManager(ManagerConfig{HostName: "invite-host"}),
		Node:    node,
	})
	t.Cleanup(func() { _ = srv.Close() })
	rec := hostCall(srv, http.MethodPost, "/api/tailnet/funnel/setup", "")
	var resp protocol.TailnetFunnelSetupResponse
	if rec.Code == http.StatusOK {
		if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
			t.Fatalf("decode setup: %v", err)
		}
	}
	return rec, resp
}

func TestFunnelSetupReturnsOnlyTailscaleLinks(t *testing.T) {
	rec, resp := funnelSetupCall(t, &funnelSetupNode{
		authzNode: nodeReturning(ownerLogin),
		setup:     tailnet.FunnelSetup{URL: "https://login.tailscale.com/f/funnel?node=n1"},
	})
	if rec.Code != http.StatusOK || resp.Ready || resp.URL != "https://login.tailscale.com/f/funnel?node=n1" {
		t.Fatalf("setup link = %d %+v", rec.Code, resp)
	}

	rec, resp = funnelSetupCall(t, &funnelSetupNode{
		authzNode: nodeReturning(ownerLogin),
		setup:     tailnet.FunnelSetup{URL: "https://example.com/f/funnel"},
	})
	if rec.Code != http.StatusOK || resp.URL != "" {
		t.Fatalf("foreign setup link was passed on: %d %+v", rec.Code, resp)
	}

	rec, resp = funnelSetupCall(t, &funnelSetupNode{
		authzNode: nodeReturning(ownerLogin),
		setup:     tailnet.FunnelSetup{Ready: true, URL: "https://login.tailscale.com/f/funnel"},
	})
	if rec.Code != http.StatusOK || !resp.Ready || resp.URL != "" {
		t.Fatalf("ready setup = %d %+v", rec.Code, resp)
	}
}

func TestFunnelSetupFailuresStayPlain(t *testing.T) {
	rec, _ := funnelSetupCall(t, &funnelSetupNode{
		authzNode: nodeReturning(ownerLogin),
		err:       errors.New("query funnel setup: Post \"https://unused/machine/feature/query\": secret"),
	})
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "unused") {
		t.Fatalf("lookup failure = %d %s", rec.Code, rec.Body.String())
	}

	rec, _ = funnelSetupCall(t, &funnelSetupNode{authzNode: nodeReturning(ownerLogin), err: tailnet.ErrNodeNotReady})
	if rec.Code != http.StatusConflict {
		t.Fatalf("signed-out node = %d, want 409", rec.Code)
	}

	rec, _ = funnelSetupCall(t, nodeReturning(ownerLogin))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("node without setup support = %d, want 501", rec.Code)
	}
}

func TestFunnelSetupIsHostOnly(t *testing.T) {
	srv := NewServer(ServerConfig{
		Version: "0.1.0-test",
		Manager: NewManager(ManagerConfig{HostName: "invite-host"}),
		Node: &funnelSetupNode{
			authzNode: nodeReturning(malloryLogin),
			setup:     tailnet.FunnelSetup{URL: "https://login.tailscale.com/f/funnel"},
		},
	})
	t.Cleanup(func() { _ = srv.Close() })
	req := httptest.NewRequest(http.MethodPost, "/api/tailnet/funnel/setup", nil)
	req.RemoteAddr = "100.64.0.9:44321"
	rec := httptest.NewRecorder()
	srv.PeerHandler(srv).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("peer funnel setup = %d, want 403", rec.Code)
	}
	rec = httptest.NewRecorder()
	srv.GuestHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/tailnet/funnel/setup", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("guest funnel setup = %d, want 403", rec.Code)
	}
}
