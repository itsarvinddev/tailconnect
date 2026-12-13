package signaling

import (
	"net/netip"

	"golang.org/x/sys/windows"
	"tailscale.com/net/netstat"
)

func sameLoopbackUser(client, server netip.AddrPort) bool {
	// The existing netstat dependency calls GetExtendedTcpTable for both
	// address families with owner module rows, which include the owner PID.
	table, err := netstat.Get()
	if err != nil {
		return false
	}
	for _, row := range table.Entries {
		if row.Local != client || row.Remote != server || row.State != "ESTABLISHED" || row.Pid <= 0 {
			continue
		}
		process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(row.Pid))
		if err != nil {
			return false
		}
		defer windows.CloseHandle(process)
		var token windows.Token
		if windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token) != nil {
			return false
		}
		defer token.Close()
		peer, err := token.GetTokenUser()
		if err != nil {
			return false
		}
		self, err := windows.GetCurrentProcessToken().GetTokenUser()
		return err == nil && self.User.Sid.Equals(peer.User.Sid)
	}
	return false
}
