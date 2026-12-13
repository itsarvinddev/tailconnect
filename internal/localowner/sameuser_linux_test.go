package localowner

import (
	"strings"
	"testing"
)

func TestSocketUIDMatchesOnlyEstablishedClient(t *testing.T) {
	const rows = `0: server client 01 0 0 0 101 0 1
1: client other 01 0 0 0 102 0 2
2: client server 06 0 0 0 103 0 0
3: client server 01 0 0 0 104 0 4`
	if uid, ok := socketUID(strings.NewReader(rows), "client", "server"); !ok || uid != 104 {
		t.Fatal("matched wrong socket owner")
	}
	if _, ok := socketUID(strings.NewReader(rows), "client", "absent"); ok {
		t.Fatal("missing client accepted")
	}
}
