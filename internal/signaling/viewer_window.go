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
	"regexp"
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
	entry   viewerTicketEntry
	expires time.Time
}

// viewerTicketEntry is what a ticket opens: a tailnet peer (Target) for
// Remote Access, one of this machine's own meeting rooms (RoomID), or a
// meeting on another machine that the new window joins itself (Join).
// Exactly one of the three is set.
type viewerTicketEntry struct {
	Target string
	RoomID string
	Label  string
	// AutoShare asks a meeting room window to start sharing this screen once.
	AutoShare bool
	Join      *viewerJoin
}

// viewerJoin is a meeting join handed to a dedicated window. The window, not
// the dashboard, performs the join, so exactly one participant is created and
// the PIN or invite token travels only through this one-time, in-memory,
// loopback-only ticket (never the window URL, logs or browser storage).
type viewerJoin struct {
	// Kind is "target" (a host, with an optional PIN), "tailcat" (a Tailcat
	// address, with an optional PIN or room invite) or "invite" (a room invite
	// link already resolved to a local proxy prefix).
	Kind        string `json:"kind"`
	Target      string `json:"target,omitempty"`
	Address     string `json:"address,omitempty"`
	ProxyPrefix string `json:"proxy_prefix,omitempty"`
	RoomID      string `json:"room_id,omitempty"`
	Token       string `json:"token,omitempty"`
	PIN         string `json:"pin,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	// HostLabel names the remote machine in the joined session's UI.
	HostLabel string `json:"host_label,omitempty"`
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
	return v.issueEntry(viewerTicketEntry{Target: target, Label: label})
}

func (v *viewerTicketStore) issueEntry(entry viewerTicketEntry) (string, error) {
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
		entry:   entry,
		expires: now.Add(viewerTicketTTL),
	})
	return value, nil
}

// consume returns and removes the ticket's target and label. Every
// outstanding ticket is compared in constant time.
func (v *viewerTicketStore) consume(value string) (target, label string, ok bool) {
	entry, ok := v.consumeEntry(value)
	return entry.Target, entry.Label, ok
}

func (v *viewerTicketStore) consumeEntry(value string) (viewerTicketEntry, bool) {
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
		return viewerTicketEntry{}, false
	}
	t := v.tickets[match]
	v.tickets = slices.Delete(v.tickets, match, match+1)
	return t.entry, true
}

// revoke withdraws a ticket and reports whether it was still unused. False
// means the window already exchanged it, so the window is open and running.
func (v *viewerTicketStore) revoke(value string) bool {
	_, ok := v.consumeEntry(value)
	return ok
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
	Target    string      `json:"target,omitempty"`
	RoomID    string      `json:"room_id,omitempty"`
	AutoShare bool        `json:"auto_share,omitempty"`
	Join      *viewerJoin `json:"join,omitempty"`
	Label     string      `json:"label"`
}

type viewerWindowResponse struct {
	Opened bool   `json:"opened"`
	Reason string `json:"reason,omitempty"`
}

type viewerTicketRequest struct {
	Ticket string `json:"ticket"`
}

type viewerTicketResponse struct {
	Target    string      `json:"target"`
	RoomID    string      `json:"room_id,omitempty"`
	AutoShare bool        `json:"auto_share,omitempty"`
	Join      *viewerJoin `json:"join,omitempty"`
	Label     string      `json:"label"`
}

var (
	viewerJoinIDPattern      = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
	viewerJoinTokenPattern   = regexp.MustCompile(`^[A-Za-z0-9_.~-]{1,512}$`)
	viewerJoinPINPattern     = regexp.MustCompile(`^[0-9]{6}$`)
	viewerJoinTailcatPattern = regexp.MustCompile(`^tc[A-Za-z0-9_-]{20,256}$`)
)

const viewerTailcatProxyPrefix = "/api/tailcat/proxy"

var errViewerJoin = errors.New("join request is not valid")

// validateViewerJoin checks a join handed to a dedicated window. Errors never
// echo the request, which may carry a PIN or an invite token.
func validateViewerJoin(raw *viewerJoin) (*viewerJoin, error) {
	j := viewerJoin{
		Kind:        strings.TrimSpace(raw.Kind),
		Target:      strings.TrimSpace(raw.Target),
		Address:     strings.TrimSpace(raw.Address),
		ProxyPrefix: strings.TrimSpace(raw.ProxyPrefix),
		RoomID:      strings.TrimSpace(raw.RoomID),
		Token:       strings.TrimSpace(raw.Token),
		PIN:         strings.TrimSpace(raw.PIN),
		DisplayName: sanitizeViewerLabel(raw.DisplayName, ""),
		HostLabel:   sanitizeViewerLabel(raw.HostLabel, ""),
	}
	if j.PIN != "" && !viewerJoinPINPattern.MatchString(j.PIN) {
		return nil, errViewerJoin
	}
	if (j.RoomID != "" && !viewerJoinIDPattern.MatchString(j.RoomID)) ||
		(j.Token != "" && !viewerJoinTokenPattern.MatchString(j.Token)) {
		return nil, errViewerJoin
	}
	switch j.Kind {
	case "target":
		if j.Target == "" || len(j.Target) > 512 || j.Address != "" || j.ProxyPrefix != "" ||
			j.RoomID != "" || j.Token != "" || j.DisplayName != "" || j.HostLabel != "" {
			return nil, errViewerJoin
		}
		for _, r := range j.Target {
			if unicode.IsSpace(r) || unicode.IsControl(r) {
				return nil, errViewerJoin
			}
		}
	case "tailcat":
		if !viewerJoinTailcatPattern.MatchString(j.Address) || j.Target != "" ||
			j.ProxyPrefix != "" || (j.RoomID == "") != (j.Token == "") || j.DisplayName != "" {
			return nil, errViewerJoin
		}
	case "invite":
		if j.RoomID == "" || j.Token == "" || j.Target != "" || j.Address != "" ||
			!validViewerProxyPrefix(j.ProxyPrefix) {
			return nil, errViewerJoin
		}
	default:
		return nil, errViewerJoin
	}
	return &j, nil
}

// validViewerProxyPrefix accepts this origin (""), the Tailcat tunnel or a
// remote-host prefix of exactly /api/remote/{scheme}/{host[:port]}.
func validViewerProxyPrefix(prefix string) bool {
	if prefix == "" || prefix == viewerTailcatProxyPrefix {
		return true
	}
	rest, ok := strings.CutPrefix(prefix, "/api/remote/")
	if !ok {
		return false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 {
		return false
	}
	_, _, _, err := validateRemoteTarget(parts[0], parts[1])
	return err == nil
}

// viewerJoinLabel keeps the window title free of the join's secrets.
func viewerJoinLabel(raw string, j *viewerJoin) string {
	fallback := "TailConnect"
	if j.Kind == "target" {
		fallback = sanitizeViewerLabel(j.Target, fallback)
	}
	label := sanitizeViewerLabel(raw, fallback)
	if (j.Token != "" && strings.Contains(label, j.Token)) || (j.PIN != "" && strings.Contains(label, j.PIN)) {
		return fallback
	}
	return label
}

// validateViewerRoom accepts only an open meeting room hosted by this machine.
func (s *Server) validateViewerRoom(raw string) (string, string, error) {
	roomID := strings.TrimSpace(raw)
	if roomID == "" || len(roomID) > 128 || s.manager == nil {
		return "", "", errors.New("room is not open on this machine")
	}
	room, err := s.manager.GetRoom(roomID)
	if err != nil || room.Closed {
		return "", "", errors.New("room is not open on this machine")
	}
	return room.ID, room.Title, nil
}

// handleViewerWindow asks the desktop shell to open a session in a separate
// window: Remote Access to one of this machine's tailnet peers, one of its own
// meeting rooms, or a meeting join the window performs itself. The page in
// that window learns what to open only by exchanging the one-time ticket.
func (s *Server) handleViewerWindow(w http.ResponseWriter, r *http.Request) {
	if !s.requireLocalAdmin(w, r, true) {
		return
	}
	var req viewerWindowRequest
	if err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 4096), &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	var entry viewerTicketEntry
	kinds := 0
	for _, set := range []bool{strings.TrimSpace(req.RoomID) != "", strings.TrimSpace(req.Target) != "", req.Join != nil} {
		if set {
			kinds++
		}
	}
	switch {
	case kinds > 1:
		writeError(w, http.StatusBadRequest, "invalid_target", "give one of a target, a room or a join")
		return
	case req.AutoShare && strings.TrimSpace(req.RoomID) == "":
		writeError(w, http.StatusBadRequest, "invalid_target", "auto_share applies only to a room")
		return
	case req.Join != nil:
		join, err := validateViewerJoin(req.Join)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_join", err.Error())
			return
		}
		entry = viewerTicketEntry{Join: join, Label: viewerJoinLabel(req.Label, join)}
	case strings.TrimSpace(req.RoomID) != "":
		roomID, title, err := s.validateViewerRoom(req.RoomID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_room", err.Error())
			return
		}
		entry = viewerTicketEntry{RoomID: roomID, AutoShare: req.AutoShare, Label: sanitizeViewerLabel(req.Label, sanitizeViewerLabel(title, "TailConnect"))}
	default:
		target, err := s.validateViewerTarget(r.Context(), req.Target)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_target", err.Error())
			return
		}
		entry = viewerTicketEntry{Target: target, Label: sanitizeViewerLabel(req.Label, target)}
	}
	if s.openViewerWindow == nil {
		writeJSON(w, http.StatusOK, viewerWindowResponse{Opened: false, Reason: viewerReasonNoShell})
		return
	}
	label := entry.Label
	ticket, err := s.viewerTickets.issueEntry(entry)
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
		if !s.viewerTickets.revoke(ticket) {
			// The window already exchanged its ticket, so it is open. Saying
			// otherwise would make the dashboard run the session (or join the
			// meeting) a second time.
			writeJSON(w, http.StatusOK, viewerWindowResponse{Opened: true})
			return
		}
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
	entry, ok := s.viewerTickets.consumeEntry(strings.TrimSpace(req.Ticket))
	if !ok {
		writeError(w, http.StatusNotFound, "viewer_ticket_not_found", "viewer ticket is unknown, expired or already used")
		return
	}
	writeJSON(w, http.StatusOK, viewerTicketResponse{
		Target:    entry.Target,
		RoomID:    entry.RoomID,
		AutoShare: entry.AutoShare,
		Join:      entry.Join,
		Label:     entry.Label,
	})
}
