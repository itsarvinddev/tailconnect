package localowner

import (
	"context"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func sameUser(client, server netip.AddrPort) bool {
	// Use the system socket inspector's field format rather than assuming
	// a private XNU PCB layout. Only the client -> server direction counts.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	uid := strconv.Itoa(os.Geteuid())
	cmd := exec.CommandContext(ctx, "/usr/sbin/lsof", "-nP", "-a", "-u", uid, "-iTCP:"+strconv.Itoa(int(server.Port())), "-sTCP:ESTABLISHED", "-F0pun")
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	output, err := cmd.Output()
	if err != nil {
		return false
	}
	matchUser := false
	for field := range strings.SplitSeq(string(output), "\x00") {
		field = strings.TrimPrefix(field, "\n")
		if len(field) == 0 {
			continue
		}
		switch field[0] {
		case 'p':
			matchUser = false
		case 'u':
			matchUser = field[1:] == uid
		case 'n':
			if !matchUser {
				continue
			}
			// lsof prints an IPv4 peer reached over an IPv6 socket in its
			// mapped form; compare addresses, not spellings.
			from, to, ok := strings.Cut(field[1:], "->")
			if !ok {
				continue
			}
			a, errA := netip.ParseAddrPort(from)
			b, errB := netip.ParseAddrPort(to)
			if errA == nil && errB == nil &&
				netip.AddrPortFrom(a.Addr().Unmap(), a.Port()) == client &&
				netip.AddrPortFrom(b.Addr().Unmap(), b.Port()) == server {
				return true
			}
		}
	}
	return false
}
