package capture

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"time"
)

// MacNoDisplay is a positive observation of an eligible GUI session with no
// capturable outputs. Permission, session, IPC and discovery failures are
// deliberately different states. Only this one can enable display recovery.
const MacNoDisplay = "no_display"

type macDisplaySnapshot struct {
	State    string        `json:"state"`
	Displays []DisplayInfo `json:"displays"`
}

func (s macDisplaySnapshot) onlyPrimary(id string) bool {
	return s.State == "ready" && len(s.Displays) == 1 && s.Displays[0].Primary && s.Displays[0].ID == id
}

func (s macDisplaySnapshot) hint() string {
	switch s.State {
	case "ready":
		return ""
	case MacNoDisplay:
		return "No shareable display. Open the lid, connect a monitor, or approve a virtual display in TailConnect display settings."
	case "permission_required":
		return "Grant Screen Recording permission to TailConnect in macOS System Settings."
	case "session_unavailable":
		return "An unlocked, signed-in macOS desktop is required. Open the lid and check the console session."
	default:
		return "The native macOS capture bridge could not verify a shareable display. Check TailConnect and retry."
	}
}

// WindowServer can reorder displays on lid or monitor changes. Keep the OS
// display number and serial together rather than retaining a list index.
func MacDisplayMatches(id, number string) bool {
	suffix, ok := strings.CutPrefix(id, "cg-"+number+"-")
	n, err := strconv.ParseUint(number, 10, 32)
	if !ok || err != nil || n == 0 || strconv.FormatUint(n, 10) != number {
		return false
	}
	serial, err := strconv.ParseUint(suffix, 10, 32)
	return err == nil && strconv.FormatUint(serial, 10) == suffix
}

func (s macDisplaySnapshot) resolve(requested string) (string, error) {
	if hint := s.hint(); hint != "" {
		return "", errors.New(hint)
	}
	for _, d := range s.Displays {
		if requested == d.ID || (d.Primary && (requested == "" || requested == "primary" || requested == "display-0")) {
			return d.ID, nil
		}
	}
	return "", errors.New("selected display unavailable. Select an active display before sharing again")
}

func queryMacDisplays(ctx context.Context, socket string) macDisplaySnapshot {
	failed := macDisplaySnapshot{State: "probe_failed"}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{Timeout: 500 * time.Millisecond}).DialContext(ctx, "unix", socket)
	if err != nil {
		return failed
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	if _, err = io.WriteString(conn, "{\"kind\":\"list_displays\"}\n"); err != nil {
		return failed
	}
	line, err := bufio.NewReader(io.LimitReader(conn, 128<<10)).ReadBytes('\n')
	var snapshot macDisplaySnapshot
	if err != nil || json.Unmarshal(line, &snapshot) != nil || snapshot.Displays == nil || len(snapshot.Displays) > 128 {
		return failed
	}
	switch snapshot.State {
	case "ready":
		if len(snapshot.Displays) == 0 {
			return failed
		}
		seen := make(map[string]bool)
		primary := false
		for _, d := range snapshot.Displays {
			number, _, _ := strings.Cut(strings.TrimPrefix(d.ID, "cg-"), "-")
			if !MacDisplayMatches(d.ID, number) || d.Width <= 0 || d.Height <= 0 || seen[d.ID] || primary && d.Primary {
				return failed
			}
			seen[d.ID] = true
			primary = primary || d.Primary
		}
	case "permission_required", "session_unavailable", MacNoDisplay:
		if len(snapshot.Displays) > 0 {
			return failed
		}
	default:
		return failed
	}
	return snapshot
}
