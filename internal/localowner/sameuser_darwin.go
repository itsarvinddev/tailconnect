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
	// XNU PCB layouts are private, so query /usr/sbin/lsof field output.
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
			// IPv4 peers on IPv6 sockets appear in IPv4-mapped form.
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
