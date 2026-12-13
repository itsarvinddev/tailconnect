package localowner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func request(c *check) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	return r.WithContext(context.WithValue(r.Context(), contextKey{}, c))
}

func TestUnhookedConnectionIsNeverVerified(t *testing.T) {
	if Verified(httptest.NewRequest(http.MethodGet, "/", nil)) {
		t.Fatal("a connection without the hook was treated as the owner's")
	}
}

// A lookup that fails once (the socket inspector timing out) must not lock the
// owner out for the rest of a keep-alive connection.
func TestFailedLookupIsRetriedButSuccessIsKept(t *testing.T) {
	calls, answer := 0, false
	c := &check{lookup: func(_, _ netip.AddrPort) bool { calls++; return answer }}
	r := request(c)
	if Verified(r) {
		t.Fatal("failed lookup accepted")
	}
	if Verified(r); calls != 1 {
		t.Fatalf("an immediate retry scanned again: %d lookups", calls)
	}
	c.mu.Lock()
	c.lastTry = time.Now().Add(-2 * retryAfter)
	c.mu.Unlock()
	answer = true
	if !Verified(r) || calls != 2 {
		t.Fatalf("a later request did not recover: lookups=%d", calls)
	}
	answer = false
	if !Verified(r) || calls != 2 {
		t.Fatalf("a verified connection was looked up again: lookups=%d", calls)
	}
}

func TestAssume(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if !Verified(r.WithContext(Assume(r.Context(), true))) || Verified(r.WithContext(Assume(r.Context(), false))) {
		t.Fatal("Assume did not set the answer")
	}
}
