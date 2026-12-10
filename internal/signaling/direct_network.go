package signaling

import (
	"net"
	"net/http"
	"path/filepath"

	"github.com/itsarvinddev/tailassist/internal/directnet"
)

// ConfigureDirectNetwork wires the opt-in listener after the embedded UI mux
// exists. Its management API is always restricted to the local dashboard.
func (s *Server) ConfigureDirectNetwork(dataDir string, handler http.Handler, addr string) error {
	s.directMu.Lock()
	defer s.directMu.Unlock()
	if s.directNetwork != nil {
		return nil
	}
	s.directNetwork = directnet.New(filepath.Join(dataDir, "direct-network"), handler)
	if addr != "" {
		_, err := s.directNetwork.Start(addr)
		return err
	}
	return nil
}

func (s *Server) handleDirectNetwork(w http.ResponseWriter, r *http.Request) {
	ip := net.ParseIP(remoteHost(r.RemoteAddr))
	if ip == nil || !ip.IsLoopback() || directnet.Authenticated(r) {
		writeError(w, 403, "local_only", "Direct Network links are managed from the local host dashboard")
		return
	}
	s.directMu.Lock()
	defer s.directMu.Unlock()
	if s.directNetwork == nil {
		writeError(w, 503, "unavailable", "Direct Network is not configured")
		return
	}
	switch r.Method {
	case http.MethodPost:
		var req struct {
			Enabled bool `json:"enabled"`
		}
		if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 1024), &req); err != nil {
			writeError(w, 400, "invalid_json", err.Error())
			return
		}
		if req.Enabled {
			if _, err := s.directNetwork.Start(":7444"); err != nil {
				writeError(w, 503, "listen_failed", err.Error())
				return
			}
		} else {
			if err := s.directNetwork.Close(); err != nil {
				writeError(w, 500, "close_failed", err.Error())
				return
			}
		}
	}
	writeJSON(w, 200, s.directNetwork.Status())
}
