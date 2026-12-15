package integration_test

import (
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/itsarvinddev/tailconnect/internal/config"
	"github.com/itsarvinddev/tailconnect/internal/signaling"
)

// dashboardServer is the host handler served the way the apps serve it, so
// owner-only actions meet the same loopback account check as in production.
type dashboardServer struct {
	URL string
	srv *http.Server
}

func (d *dashboardServer) Close() { _ = d.srv.Close() }

func startDashboard(t *testing.T, api *signaling.Server) *dashboardServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("dashboard listen: %v", err)
	}
	hs := &http.Server{Handler: api, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = api.ServeDashboard(hs, ln, config.ModeTailnet) }()
	return &dashboardServer{URL: "http://" + ln.Addr().String(), srv: hs}
}
