package directnet

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/cookiejar"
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
