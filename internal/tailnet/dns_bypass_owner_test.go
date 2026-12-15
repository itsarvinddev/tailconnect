package tailnet

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/itsarvinddev/tailconnect/internal/localowner"
)

// The loopback proxy speaks to peers as the owner's tailnet node. A caller
// whose connection is not from the account running TailConnect gets nothing.
func TestLoopbackProxyRefusesOtherLocalAccounts(t *testing.T) {
	p := &LoopbackProxy{}
	h := p.handlePeerProxy(&http.Transport{})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/peer/100.64.0.1/api/rooms/rm_1/approve", nil)
	for _, r := range []*http.Request{req, req.WithContext(localowner.Assume(req.Context(), false))} {
		rec := httptest.NewRecorder()
		h(rec, r)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("other account reached the peer proxy: %d", rec.Code)
		}
	}
}
