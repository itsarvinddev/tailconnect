package signaling

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

func sameLoopbackUser(client, server netip.AddrPort) bool {
	for _, ipv6 := range []bool{false, true} {
		file := "/proc/net/tcp"
		if ipv6 {
			file += "6"
		} else if !client.Addr().Is4() || !server.Addr().Is4() {
			continue
		}
		f, err := os.Open(file)
		if err != nil {
			continue
		}
		uid, found := socketUID(f, procEndpoint(client, ipv6), procEndpoint(server, ipv6))
		f.Close()
		if found {
			return uid == uint64(os.Geteuid())
		}
	}
	return false
}

// Linux prints each address as native-endian 32-bit words and the port
// as a number. tcp6 also contains IPv4-mapped dual-stack connections.
func procEndpoint(ap netip.AddrPort, ipv6 bool) string {
	addr := ap.Addr().As16()
	raw := addr[:]
	if !ipv6 {
		raw = raw[12:]
	}
	var b strings.Builder
	for len(raw) > 0 {
		fmt.Fprintf(&b, "%08X", binary.NativeEndian.Uint32(raw))
		raw = raw[4:]
	}
	fmt.Fprintf(&b, ":%04X", ap.Port())
	return b.String()
}

func socketUID(r io.Reader, client, server string) (uint64, bool) {
	scan := bufio.NewScanner(r)
	for scan.Scan() {
		row := strings.Fields(scan.Text())
		if len(row) < 10 || row[1] != client || row[2] != server || row[3] != "01" || row[9] == "0" {
			continue
		}
		uid, err := strconv.ParseUint(row[7], 10, 32)
		return uid, err == nil
	}
	return 0, false
}
