package signaling

import (
	"context"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func sameLoopbackUser(client, server netip.AddrPort) bool {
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
			if matchUser && field[1:] == client.String()+"->"+server.String() {
				return true
			}
		}
	}
	return false
}
