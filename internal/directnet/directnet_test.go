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
