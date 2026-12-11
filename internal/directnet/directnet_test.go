package directnet

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestTokenTLSExchangeAndIsolation(t *testing.T) {
	m := New(t.TempDir(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !Authenticated(r) {
			t.Error("missing verified context")
		}
		_, _ = w.Write([]byte("protected"))
	}))
	st, err := m.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if !st.RevokeOnDisable || st.HasPassphrase {
		t.Fatalf("unexpected default status flags: %+v", st)
	}
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, Jar: jar}
	origin := "https://" + st.Address
	for _, path := range []string{"/", "/api/health", "/?token=wrong"} {
		resp, err := client.Get(origin + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Fatalf("%s: %d", path, resp.StatusCode)
		}
	}
	resp, err := client.Get(st.URLs[0])
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(raw) != "protected" {
		t.Fatalf("exchange failed: %d %s", resp.StatusCode, raw)
	}
	if resp.Request.URL.RawQuery != "" {
		t.Fatal("token leaked into final URL")
	}
	// Room invite links use /?room=<id>&token=<room_token> over an existing Direct Network cookie;
	// protect() must NOT confuse the room token with the Direct Network share-link token.
	roomInviteResp, err := client.Get(origin + "/?room=rm_test123&token=room-specific-secret")
	if err != nil {
		t.Fatal(err)
	}
	roomInviteBody, _ := io.ReadAll(roomInviteResp.Body)
	roomInviteResp.Body.Close()
	if roomInviteResp.StatusCode != 200 || string(roomInviteBody) != "protected" {
		t.Fatalf("authenticated room invite URL returned %d %q, want 200 \"protected\"", roomInviteResp.StatusCode, string(roomInviteBody))
	}
	req, _ := http.NewRequest("POST", origin+"/api/rooms", strings.NewReader("{}"))
	req.Header.Set("Origin", "https://attacker.example")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatal("cross-origin POST accepted")
	}
	if !m.Status().Enabled {
		t.Fatal("missing enabled status")
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	if m.Status().Enabled || len(m.Status().URLs) != 0 {
		t.Fatal("disabled listener exposes secret")
	}
}

func TestTokenAndCertificatePersist(t *testing.T) {
	dir := t.TempDir()
	a, err := loadToken(dir + "/token")
	if err != nil {
		t.Fatal(err)
	}
	b, err := loadToken(dir + "/token")
	if err != nil || a != b || len(a) != 64 {
		t.Fatal("token not stable")
	}
	one, err := loadCertificate(dir)
	if err != nil {
		t.Fatal(err)
	}
	two, err := loadCertificate(dir)
	if err != nil {
		t.Fatal(err)
	}
	if string(one.Certificate[0]) != string(two.Certificate[0]) {
		t.Fatal("certificate changed")
	}
}

func TestRotationRevokesOldLinksAndCookies(t *testing.T) {
	m := New(t.TempDir(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	st, err := m.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, Jar: jar}
	resp, err := client.Get(st.URLs[0])
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	next, err := m.RotateToken()
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{st.URLs[0], "https://" + st.Address + "/"} {
		resp, err = client.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Fatalf("revoked credential accepted: %d", resp.StatusCode)
		}
	}
	resp, err = client.Get(next.URLs[0])
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatal("new link rejected")
	}
}

func TestRotationInvalidatesCapturedRequestAuthority(t *testing.T) {
	capturedRequests := make(chan *http.Request, 1)
	m := New(t.TempDir(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { capturedRequests <- r; w.WriteHeader(204) }))
	st, err := m.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, Jar: jar}
	resp, err := client.Get(st.URLs[0])
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	captured := <-capturedRequests
	if captured == nil || !Authenticated(captured) {
		t.Fatal("authorized request not captured")
	}
	if _, err = m.RotateToken(); err != nil {
		t.Fatal(err)
	}
	if Authenticated(captured) || !IsDirectRequest(captured) {
		t.Fatal("stale request retained authority")
	}
}

func TestRotateTokenCreatesMissingDirAndBearerAuthRequiresSpace(t *testing.T) {
	dir := t.TempDir() + "/nested/direct"
	m := New(dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	if _, err := m.RotateToken(); err != nil {
		t.Fatalf("RotateToken on uncreated dir failed: %v", err)
	}
	st, err := m.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	_, tok, _ := strings.Cut(st.URLs[0], "?token=")
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}

	// Malformed "Bearer<token>" without space must be rejected.
	badReq, _ := http.NewRequest("GET", "https://"+st.Address+"/api/health", nil)
	badReq.Header.Set("Authorization", "Bearer"+tok)
	badResp, err := client.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != 401 {
		t.Fatalf("malformed Bearer header status = %d, want 401", badResp.StatusCode)
	}

	// Well-formed "Bearer <token>" must succeed.
	goodReq, _ := http.NewRequest("GET", "https://"+st.Address+"/api/health", nil)
	goodReq.Header.Set("Authorization", "Bearer "+tok)
	goodResp, err := client.Do(goodReq)
	if err != nil {
		t.Fatal(err)
	}
	goodResp.Body.Close()
	if goodResp.StatusCode != 204 {
		t.Fatalf("valid Bearer header status = %d, want 204", goodResp.StatusCode)
	}
}

func newDirectTestClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		Jar:       jar,
	}
}

func TestPassphraseValidationAndUnlockFlowWithRateLimit(t *testing.T) {
	dir := t.TempDir()
	m := New(dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !Authenticated(r) {
			t.Error("missing verified direct request context")
		}
		_, _ = w.Write([]byte("unlocked-ok"))
	}))
	st, err := m.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	// Validate length and whitespace rejections.
	for _, bad := range []string{"", "   ", "abc", strings.Repeat("x", 129)} {
		if _, err := m.SetPassphrase(bad); err == nil {
			t.Fatalf("SetPassphrase(%q) unexpectedly succeeded", bad)
		}
	}

	// Authenticate a client BEFORE enabling passphrase.
	client := newDirectTestClient()
	origin := "https://" + st.Address
	resp, err := client.Get(st.URLs[0])
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("initial auth = %d, want 200", resp.StatusCode)
	}

	// Enable passphrase -> persists 0600 config and immediately revokes old sessions.
	st, err = m.SetPassphrase("correct-horse-battery")
	if err != nil {
		t.Fatalf("SetPassphrase: %v", err)
	}
	if !st.HasPassphrase {
		t.Fatalf("expected HasPassphrase=true, got %+v", st)
	}
	cfgPath := filepath.Join(dir, configFileName)
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read persisted config: %v", err)
	}
	if strings.Contains(string(rawCfg), "correct-horse-battery") {
		t.Fatal("plaintext passphrase leaked to disk config")
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(cfgPath); err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("config perms = %v (err=%v), want 0600", info.Mode().Perm(), err)
		}
	}

	// Old session cookie is now revoked.
	resp, err = client.Get(origin + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("stale cookie after SetPassphrase = %d, want 401", resp.StatusCode)
	}

	// Bearer token must NOT bypass passphrase when passphrase is set.
	_, tok, _ := strings.Cut(st.URLs[0], "?token=")
	bearerReq, _ := http.NewRequest(http.MethodGet, origin+"/api/health", nil)
	bearerReq.Header.Set("Authorization", "Bearer "+tok)
	bearerResp, err := (&http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}).Do(bearerReq)
	if err != nil {
		t.Fatal(err)
	}
	bearerResp.Body.Close()
	if bearerResp.StatusCode != 401 {
		t.Fatalf("Bearer token bypassed passphrase: status=%d", bearerResp.StatusCode)
	}

	// Visiting /__tailassist_direct_unlock without pre-auth cookie -> 401.
	noPreResp, err := newDirectTestClient().Get(origin + unlockPath)
	if err != nil {
		t.Fatal(err)
	}
	noPreResp.Body.Close()
	if noPreResp.StatusCode != 401 {
		t.Fatalf("GET unlock without pre-auth cookie = %d, want 401", noPreResp.StatusCode)
	}

	// Visiting /?token=<token> sets pre-auth cookie and redirects to /__tailassist_direct_unlock, stripping token.
	client2 := newDirectTestClient()
	unlockResp, err := client2.Get(st.URLs[0])
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ := io.ReadAll(unlockResp.Body)
	unlockResp.Body.Close()
	if unlockResp.StatusCode != 200 {
		t.Fatalf("GET unlock page = %d, want 200", unlockResp.StatusCode)
	}
	if unlockResp.Request.URL.Path != unlockPath || unlockResp.Request.URL.RawQuery != "" {
		t.Fatalf("unexpected unlock redirect URL: %s", unlockResp.Request.URL.String())
	}
	if csp := unlockResp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "form-action 'self'") {
		t.Fatalf("missing strict CSP on unlock page: %q", csp)
	}
	if rp := unlockResp.Header.Get("Referrer-Policy"); rp != "same-origin" {
		t.Fatalf("unlock page Referrer-Policy = %q, want same-origin (no-referrer causes browsers to emit Origin: null on form POST)", rp)
	}
	if !strings.Contains(string(bodyBytes), `name="passphrase"`) {
		t.Fatalf("unlock form missing passphrase input: %s", string(bodyBytes))
	}

	// Wrong passphrase returns 401, and >10 attempts within a minute triggers 429 rate limit.
	for i := 1; i <= 10; i++ {
		r, err := client2.PostForm(origin+unlockPath, url.Values{"passphrase": {"wrong-pass"}})
		if err != nil {
			t.Fatalf("wrong attempt %d: %v", i, err)
		}
		r.Body.Close()
		if r.StatusCode != 401 {
			t.Fatalf("wrong attempt %d status = %d, want 401", i, r.StatusCode)
		}
	}
	rlResp, err := client2.PostForm(origin+unlockPath, url.Values{"passphrase": {"correct-horse-battery"}})
	if err != nil {
		t.Fatal(err)
	}
	rlResp.Body.Close()
	if rlResp.StatusCode != 429 {
		t.Fatalf("11th attempt status = %d, want 429", rlResp.StatusCode)
	}

	// Reset rate limit bucket to test successful unlock flow cleanly.
	m.resetUnlockAttempts("127.0.0.1")
	m.resetUnlockAttempts("::1")

	okResp, err := client2.PostForm(origin+unlockPath, url.Values{"passphrase": {"correct-horse-battery"}})
	if err != nil {
		t.Fatal(err)
	}
	okBody, _ := io.ReadAll(okResp.Body)
	okResp.Body.Close()
	if okResp.StatusCode != 200 || string(okBody) != "unlocked-ok" {
		t.Fatalf("unlock POST = %d %q, want 200 unlocked-ok", okResp.StatusCode, string(okBody))
	}
	if okResp.Request.URL.Path != "/" {
		t.Fatalf("expected redirect to /, landed on %s", okResp.Request.URL.Path)
	}

	// Follow-up request uses __Host-tailassist-direct session cookie seamlessly.
	followResp, err := client2.Get(origin + "/api/health")
	if err != nil {
		t.Fatal(err)
	}
	followResp.Body.Close()
	if followResp.StatusCode != 200 {
		t.Fatalf("follow-up with session cookie = %d, want 200", followResp.StatusCode)
	}

	// ClearPassphrase revokes active sessions and returns to direct token exchange.
	st, err = m.ClearPassphrase()
	if err != nil {
		t.Fatalf("ClearPassphrase: %v", err)
	}
	if st.HasPassphrase {
		t.Fatalf("expected HasPassphrase=false after ClearPassphrase, got %+v", st)
	}
	revokedResp, err := client2.Get(origin + "/")
	if err != nil {
		t.Fatal(err)
	}
	revokedResp.Body.Close()
	if revokedResp.StatusCode != 401 {
		t.Fatalf("cookie survived ClearPassphrase: status=%d, want 401", revokedResp.StatusCode)
	}
	directResp, err := client2.Get(st.URLs[0])
	if err != nil {
		t.Fatal(err)
	}
	directBody, _ := io.ReadAll(directResp.Body)
	directResp.Body.Close()
	if directResp.StatusCode != 200 || string(directBody) != "unlocked-ok" {
		t.Fatalf("post-clear direct link = %d %q, want 200 unlocked-ok", directResp.StatusCode, string(directBody))
	}
}

func TestRevokeSessionsInvalidatesCookiesWhileKeepingShareURLValid(t *testing.T) {
	m := New(t.TempDir(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	st, err := m.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	client := newDirectTestClient()
	resp, err := client.Get(st.URLs[0])
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("initial link auth = %d, want 204", resp.StatusCode)
	}

	after, err := m.RevokeSessions()
	if err != nil {
		t.Fatalf("RevokeSessions: %v", err)
	}
	if after.URLs[0] != st.URLs[0] {
		t.Fatalf("RevokeSessions changed share URL: got %q, want %q", after.URLs[0], st.URLs[0])
	}

	// Old session cookie is rejected immediately.
	resp, err = client.Get("https://" + st.Address + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("revoked session cookie accepted: %d, want 401", resp.StatusCode)
	}

	// Existing share-link URL still works and issues a fresh session cookie.
	resp, err = client.Get(st.URLs[0])
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("unchanged share URL rejected after RevokeSessions: %d, want 204", resp.StatusCode)
	}
}

func TestRevokeOnDisablePolicyAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	m := New(dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	st, err := m.Start("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := st.Address

	// Default RevokeOnDisable == true: disabling and re-enabling invalidates existing cookies.
	client := newDirectTestClient()
	resp, err := client.Get(st.URLs[0])
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("auth #1 = %d, want 204", resp.StatusCode)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = m.Start(addr)
	if err != nil {
		t.Fatal(err)
	}
	resp, err = client.Get("https://" + st.Address + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("cookie survived disable/re-enable with RevokeOnDisable=true: %d, want 401", resp.StatusCode)
	}

	// Now disable RevokeOnDisable and verify it persists and preserves cookies across Close/Start.
	st, err = m.SetRevokeOnDisable(false)
	if err != nil {
		t.Fatalf("SetRevokeOnDisable(false): %v", err)
	}
	if st.RevokeOnDisable {
		t.Fatalf("expected RevokeOnDisable=false, got %+v", st)
	}
	// Verify persistence across a new Manager instance reading the same dir.
	reloaded := New(dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	if reloaded.Status().RevokeOnDisable {
		t.Fatal("RevokeOnDisable=false did not persist to directnet-config.json")
	}

	// Re-authenticate with current listener, disable, re-enable on same addr: cookie stays valid.
	resp, err = client.Get(st.URLs[0])
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("auth #2 = %d, want 204", resp.StatusCode)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = m.Start(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	resp, err = client.Get("https://" + st.Address + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("cookie unexpectedly revoked with RevokeOnDisable=false: %d, want 204", resp.StatusCode)
	}
}
