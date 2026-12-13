package signaling

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// ErrViewerWindowUnsupported is returned by a ServerConfig.OpenViewerWindow
// hook when this machine has no way to open a separate viewer window.
var ErrViewerWindowUnsupported = errors.New("viewer window is not supported on this desktop")

const (
	viewerTicketTTL      = 60 * time.Second
	viewerTicketMax      = 16
	viewerTicketBytes    = 32
	viewerLabelMaxRunes  = 128
	viewerOpenTimeout    = 15 * time.Second
	viewerReasonNoShell  = "unsupported"
	viewerReasonLaunchKO = "failed"
)

type viewerTicket struct {
	value   string
	target  string
	label   string
	expires time.Time
}

// viewerTicketStore holds one-time viewer window tickets in memory, oldest first.
type viewerTicketStore struct {
	mu      sync.Mutex
	now     func() time.Time
	tickets []viewerTicket
}

func newViewerTicketStore(now func() time.Time) *viewerTicketStore {
	if now == nil {
		now = time.Now
	}
	return &viewerTicketStore{now: now}
}

func (v *viewerTicketStore) pruneLocked(now time.Time) {
	v.tickets = slices.DeleteFunc(v.tickets, func(t viewerTicket) bool { return !now.Before(t.expires) })
}

func (v *viewerTicketStore) issue(target, label string) (string, error) {
	raw := make([]byte, viewerTicketBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	value := hex.EncodeToString(raw)
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	v.pruneLocked(now)
	if over := len(v.tickets) - (viewerTicketMax - 1); over > 0 {
		v.tickets = slices.Delete(v.tickets, 0, over)
	}
	v.tickets = append(v.tickets, viewerTicket{
		value:   value,
		target:  target,
		label:   label,
		expires: now.Add(viewerTicketTTL),
	})
	return value, nil
}

// consume returns and removes the ticket's target and label. Every
// outstanding ticket is compared in constant time.
func (v *viewerTicketStore) consume(value string) (target, label string, ok bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.pruneLocked(v.now())
	match := -1
	for i, t := range v.tickets {
		if subtle.ConstantTimeCompare([]byte(t.value), []byte(value)) == 1 {
			match = i
		}
	}
	if match < 0 {
		return "", "", false
	}
	t := v.tickets[match]
	v.tickets = slices.Delete(v.tickets, match, match+1)
	return t.target, t.label, true
}

func (v *viewerTicketStore) revoke(value string) {
	_, _, _ = v.consume(value)
}

func (v *viewerTicketStore) outstanding() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.pruneLocked(v.now())
	return len(v.tickets)
}

// validateViewerTarget accepts only a bare tailnet DNS name or tailnet IP
// that the remote-host probe would route to our tailnet AND that is listed
// among this node's current peers.
func (s *Server) validateViewerTarget(ctx context.Context, raw string) (string, error) {
	_, cleanHost, hostOnly, err := validateRemoteTarget("https", raw)
	if err != nil {
		return "", err
	}
	if _, _, splitErr := net.SplitHostPort(cleanHost); splitErr == nil {
		return "", errors.New("target must not include a port")
	}
	if isTailnet, _, _ := s.resolveTailnetPeer(ctx, hostOnly); !isTailnet {
		return "", errors.New("target is not a tailnet peer of this machine")
	}
	peers, err := s.node.Peers(ctx)
	if err != nil {
		return "", errors.New("tailnet peers are unavailable")
	}
	lower := strings.ToLower(hostOnly)
	addr, addrErr := netip.ParseAddr(hostOnly)
	for _, peer := range peers {
		if dns := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(peer.DNSName), ".")); dns != "" && dns == lower {
			return hostOnly, nil
		}
		if addrErr != nil {
			continue
		}
		for _, ip := range peer.TailnetIPs {
			if peerAddr, err := netip.ParseAddr(strings.TrimSpace(ip)); err == nil && peerAddr.Unmap() == addr.Unmap() {
				return addr.Unmap().String(), nil
			}
		}
	}
	return "", errors.New("target is not a current tailnet peer of this machine")
}

func sanitizeViewerLabel(raw, fallback string) string {
	var b strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(raw) {
		if count >= viewerLabelMaxRunes {
			break
		}
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			continue
		}
		b.WriteRune(r)
		count++
	}
	if label := strings.TrimSpace(b.String()); label != "" {
		return label
	}
	return fallback
}

type viewerWindowRequest struct {
	Target string `json:"target"`
	Label  string `json:"label"`
}

type viewerWindowResponse struct {
	Opened bool   `json:"opened"`
	Reason string `json:"reason,omitempty"`
}

type viewerTicketRequest struct {
	Ticket string `json:"ticket"`
}

type viewerTicketResponse struct {
	Target string `json:"target"`
	Label  string `json:"label"`
}

// handleViewerWindow asks the desktop shell to open the session for one of
// this machine's tailnet peers in a separate viewer window. The page in that
// window learns the target only by exchanging the one-time ticket.
func (s *Server) handleViewerWindow(w http.ResponseWriter, r *http.Request) {
	if !s.requireLocalAdmin(w, r, true) {
		return
	}
	var req viewerWindowRequest
	if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 4096), &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	target, err := s.validateViewerTarget(r.Context(), req.Target)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_target", err.Error())
		return
	}
	if s.openViewerWindow == nil {
		writeJSON(w, http.StatusOK, viewerWindowResponse{Opened: false, Reason: viewerReasonNoShell})
		return
	}
	label := sanitizeViewerLabel(req.Label, target)
	ticket, err := s.viewerTickets.issue(target, label)
	if err != nil {
		writeJSON(w, http.StatusOK, viewerWindowResponse{Opened: false, Reason: viewerReasonLaunchKO})
		return
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	viewerURL := scheme + "://" + r.Host + "/?viewer=" + ticket
	ctx, cancel := context.WithTimeout(r.Context(), viewerOpenTimeout)
	defer cancel()
	if err := s.openViewerWindow(ctx, viewerURL, label); err != nil {
		s.viewerTickets.revoke(ticket)
		reason := viewerReasonLaunchKO
		if errors.Is(err, ErrViewerWindowUnsupported) {
			reason = viewerReasonNoShell
		}
		writeJSON(w, http.StatusOK, viewerWindowResponse{Opened: false, Reason: reason})
		return
	}
	writeJSON(w, http.StatusOK, viewerWindowResponse{Opened: true})
}

// handleViewerTicket exchanges a one-time viewer ticket for its target.
func (s *Server) handleViewerTicket(w http.ResponseWriter, r *http.Request) {
	if !s.requireLocalAdmin(w, r, true) {
		return
	}
	var req viewerTicketRequest
	if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 1024), &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	target, label, ok := s.viewerTickets.consume(strings.TrimSpace(req.Ticket))
	if !ok {
		writeError(w, http.StatusNotFound, "viewer_ticket_not_found", "viewer ticket is unknown, expired or already used")
		return
	}
	writeJSON(w, http.StatusOK, viewerTicketResponse{Target: target, Label: label})
}
