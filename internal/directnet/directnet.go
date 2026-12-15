// Package directnet exposes an opt-in TLS listener for LAN and arbitrary VPNs.
package directnet

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	sessionCookieName  = "__Host-tailassist-direct"
	preAuthCookieName  = "__Host-tailassist-direct-pre"
	unlockPath         = "/__tailassist_direct_unlock"
	configFileName     = "directnet-config.json"
	pbkdf2Iterations   = 120000
	pbkdf2SaltBytes    = 16
	pbkdf2KeyBytes     = 32
	minPassphraseChars = 4
	maxPassphraseChars = 128
	unlockRateLimitMax = 10
	unlockRateWindow   = time.Minute
	maxTrackedRateIPs  = 1024
)

// ErrInvalidPassphrase is returned when a passphrase fails length or content validation.
var ErrInvalidPassphrase = errors.New("passphrase must be 4 to 128 characters and not whitespace-only")

type authKey struct{}

type requestAuth struct {
	manager *Manager
	epoch   uint64
}

func IsDirectRequest(r *http.Request) bool {
	_, ok := r.Context().Value(authKey{}).(requestAuth)
	return ok
}

func Authenticated(r *http.Request) bool {
	auth, ok := r.Context().Value(authKey{}).(requestAuth)
	return ok && auth.manager.epoch.Load() == auth.epoch
}

type Status struct {
	Enabled         bool     `json:"enabled"`
	Address         string   `json:"address,omitempty"`
	URLs            []string `json:"urls"`
	Fingerprint     string   `json:"certificate_sha256,omitempty"`
	HasPassphrase   bool     `json:"has_passphrase"`
	RevokeOnDisable bool     `json:"revoke_on_disable"`
}

type persistedConfig struct {
	RevokeOnDisable *bool  `json:"revoke_on_disable"`
	PassphraseSalt  string `json:"passphrase_salt,omitempty"`
	PassphraseHash  string `json:"passphrase_hash,omitempty"`
	PassphraseIter  int    `json:"passphrase_iter,omitempty"`
}

type Manager struct {
	epoch           atomic.Uint64
	lifecycle       sync.Mutex
	mu              sync.Mutex
	dir             string
	handler         http.Handler
	server          *http.Server
	listener        net.Listener
	token           string
	sessionSecret   string
	fingerprint     string
	revokeOnDisable bool
	passSalt        []byte
	passHash        []byte
	passIter        int
	connMu          sync.Mutex
	connections     map[net.Conn]struct{}
	unlockMu        sync.Mutex
	unlockAttempts  map[string][]time.Time
}

func New(dir string, handler http.Handler) *Manager {
	m := &Manager{
		dir:             dir,
		handler:         handler,
		revokeOnDisable: true,
		connections:     make(map[net.Conn]struct{}),
		unlockAttempts:  make(map[string][]time.Time),
	}
	if secret, err := randomHex(32); err == nil {
		m.sessionSecret = secret
	}
	if cfg, err := loadConfig(dir); err == nil {
		m.applyLoadedConfigLocked(cfg)
	}
	return m
}

func (m *Manager) Start(addr string) (Status, error) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.server != nil {
		return m.statusLocked(), nil
	}
	if addr == "" {
		addr = ":7444"
	}
	if err := os.MkdirAll(m.dir, 0700); err != nil {
		return Status{}, err
	}
	if cfg, err := loadConfig(m.dir); err != nil {
		return Status{}, err
	} else {
		m.applyLoadedConfigLocked(cfg)
	}
	token, err := loadToken(filepath.Join(m.dir, "token"))
	if err != nil {
		return Status{}, err
	}
	if m.sessionSecret == "" {
		secret, err := randomHex(32)
		if err != nil {
			return Status{}, err
		}
		m.sessionSecret = secret
	}
	cert, err := loadCertificate(m.dir)
	if err != nil {
		return Status{}, err
	}
	raw, err := net.Listen("tcp", addr)
	if err != nil {
		return Status{}, err
	}
	ln := tls.NewListener(&trackingListener{Listener: raw, manager: m}, &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}})
	digest := sha256.Sum256(cert.Certificate[0])
	m.epoch.Add(1)
	m.token, m.fingerprint = token, hex.EncodeToString(digest[:])
	m.listener = ln
	m.server = &http.Server{Handler: m.protect(m.handler), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	srv := m.server
	go func() { _ = srv.Serve(ln) }()
	return m.statusLocked(), nil
}

func (m *Manager) Close() error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	m.mu.Lock()
	srv := m.server
	m.epoch.Add(1)
	m.server, m.listener, m.token = nil, nil, ""
	shouldRotateSession := srv != nil && m.revokeOnDisable
	m.mu.Unlock()

	if shouldRotateSession {
		if secret, err := randomHex(32); err == nil {
			m.mu.Lock()
			m.sessionSecret = secret
			m.mu.Unlock()
		}
	}
	if srv == nil {
		return nil
	}
	err := srv.Close()
	m.closeAllConnections()
	return err
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusLocked()
}

func (m *Manager) statusLocked() Status {
	out := Status{
		Enabled:         m.server != nil,
		URLs:            []string{},
		HasPassphrase:   len(m.passHash) > 0 && len(m.passSalt) > 0,
		RevokeOnDisable: m.revokeOnDisable,
	}
	if m.listener == nil {
		return out
	}
	out.Address = m.listener.Addr().String()
	out.Fingerprint = m.fingerprint
	host, port, _ := net.SplitHostPort(out.Address)
	hosts := []string{host}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		hosts = []string{"127.0.0.1"}
		if addrs, err := net.InterfaceAddrs(); err == nil {
			for _, a := range addrs {
				ip, _, err := net.ParseCIDR(a.String())
				if err == nil && ip.IsGlobalUnicast() {
					hosts = append(hosts, ip.String())
				}
			}
		}
	}
	for _, h := range hosts {
		u := url.URL{Scheme: "https", Host: net.JoinHostPort(h, port), Path: "/"}
		q := u.Query()
		q.Set("token", m.token)
		u.RawQuery = q.Encode()
		out.URLs = append(out.URLs, u.String())
	}
	return out
}

// protect exchanges a share-link secret for an HttpOnly session cookie (or
// redirects to the passphrase unlock form when a passphrase is set) and removes
// the secret from the address bar before loading any assets.
func (m *Manager) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Header.Get("Sec-Fetch-Site") == "cross-site" && r.Method != http.MethodGet {
			http.Error(w, "cross-origin request denied", http.StatusForbidden)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, r.Host) {
				http.Error(w, "cross-origin request denied", http.StatusForbidden)
				return
			}
		}

		m.mu.Lock()
		token := m.token
		sessionSecret := m.sessionSecret
		passSalt := m.passSalt
		passHash := m.passHash
		passIter := m.passIter
		epoch := m.epoch.Load()
		m.mu.Unlock()

		hasPass := len(passHash) > 0 && len(passSalt) > 0 && passIter > 0
		validToken := func(value string) bool {
			return token != "" && subtle.ConstantTimeCompare([]byte(value), []byte(token)) == 1
		}
		validSession := func(value string) bool {
			return sessionSecret != "" && subtle.ConstantTimeCompare([]byte(value), []byte(sessionSecret)) == 1
		}
		expectedPreAuth := preAuthCookieValue(token, sessionSecret)

		// Only treat /?token=... as the Direct Network link token when ?room= is absent;
		// room invite URLs use /?room=<id>&token=<room_token> over an already-authenticated session.
		if supplied := r.URL.Query().Get("token"); supplied != "" && r.URL.Query().Get("room") == "" && r.URL.Path == "/" && r.Method == http.MethodGet {
			w.Header().Set("Referrer-Policy", "no-referrer")
			if !validToken(supplied) {
				http.Error(w, "invalid access token", http.StatusUnauthorized)
				return
			}
			if !hasPass {
				http.SetCookie(w, &http.Cookie{
					Name:     sessionCookieName,
					Value:    sessionSecret,
					Path:     "/",
					Secure:   true,
					HttpOnly: true,
					SameSite: http.SameSiteStrictMode,
				})
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			}
			http.SetCookie(w, &http.Cookie{
				Name:     preAuthCookieName,
				Value:    expectedPreAuth,
				Path:     "/",
				MaxAge:   300,
				Secure:   true,
				HttpOnly: true,
				SameSite: http.SameSiteStrictMode,
			})
			http.Redirect(w, r, unlockPath, http.StatusSeeOther)
			return
		}

		if r.URL.Path == unlockPath {
			if !hasPass {
				if cookie, err := r.Cookie(sessionCookieName); err == nil && validSession(cookie.Value) {
					http.Redirect(w, r, "/", http.StatusSeeOther)
					return
				}
				http.Error(w, "open the Direct Network share link from the host dashboard", http.StatusUnauthorized)
				return
			}
			preCookie, err := r.Cookie(preAuthCookieName)
			if err != nil || expectedPreAuth == "" || subtle.ConstantTimeCompare([]byte(preCookie.Value), []byte(expectedPreAuth)) != 1 {
				http.Error(w, "open the Direct Network share link from the host dashboard", http.StatusUnauthorized)
				return
			}
			switch r.Method {
			case http.MethodGet:
				serveUnlockPage(w, http.StatusOK, "")
				return
			case http.MethodPost:
				remoteIP := extractRemoteIP(r.RemoteAddr)
				if !m.allowUnlockAttempt(remoteIP) {
					w.Header().Set("Retry-After", "60")
					serveUnlockPage(w, http.StatusTooManyRequests, "Too many unlock attempts. Try again in a minute.")
					return
				}
				r.Body = http.MaxBytesReader(w, r.Body, 4096)
				if err := r.ParseForm(); err != nil {
					serveUnlockPage(w, http.StatusBadRequest, "Invalid unlock request.")
					return
				}
				passphrase := r.PostForm.Get("passphrase")
				if !verifyPassphrase(passphrase, passSalt, passHash, passIter) {
					serveUnlockPage(w, http.StatusUnauthorized, "Incorrect passphrase. Please try again.")
					return
				}
				m.resetUnlockAttempts(remoteIP)
				http.SetCookie(w, &http.Cookie{
					Name:     preAuthCookieName,
					Value:    "",
					Path:     "/",
					MaxAge:   -1,
					Secure:   true,
					HttpOnly: true,
					SameSite: http.SameSiteStrictMode,
				})
				http.SetCookie(w, &http.Cookie{
					Name:     sessionCookieName,
					Value:    sessionSecret,
					Path:     "/",
					Secure:   true,
					HttpOnly: true,
					SameSite: http.SameSiteStrictMode,
				})
				http.Redirect(w, r, "/", http.StatusSeeOther)
				return
			default:
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
		}

		authorized := false
		if authHeader := r.Header.Get("Authorization"); authHeader != "" {
			if !hasPass {
				if bearer, ok := strings.CutPrefix(authHeader, "Bearer "); ok {
					authorized = validToken(strings.TrimSpace(bearer))
				}
			}
		} else if cookie, err := r.Cookie(sessionCookieName); err == nil {
			authorized = validSession(cookie.Value)
		}
		if !authorized {
			http.Error(w, "open the Direct Network share link from the host dashboard", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), authKey{}, requestAuth{manager: m, epoch: epoch})))
	})
}

func preAuthCookieValue(token, sessionSecret string) string {
	if token == "" || sessionSecret == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("tailassist-direct-pre:" + token + ":" + sessionSecret))
	return hex.EncodeToString(sum[:])
}

func verifyPassphrase(pass string, salt, expectedHash []byte, iter int) bool {
	if pass == "" || len(salt) == 0 || len(expectedHash) == 0 || iter <= 0 {
		return false
	}
	derived, err := pbkdf2.Key(sha256.New, pass, salt, iter, len(expectedHash))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(derived, expectedHash) == 1
}

func extractRemoteIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return strings.TrimSpace(remoteAddr)
	}
	return strings.TrimSpace(host)
}

func (m *Manager) allowUnlockAttempt(ip string) bool {
	now := time.Now()
	cutoff := now.Add(-unlockRateWindow)

	m.unlockMu.Lock()
	defer m.unlockMu.Unlock()
	if m.unlockAttempts == nil {
		m.unlockAttempts = make(map[string][]time.Time)
	}
	if len(m.unlockAttempts) >= maxTrackedRateIPs {
		for k, times := range m.unlockAttempts {
			kept := pruneTimes(times, cutoff)
			if len(kept) == 0 {
				delete(m.unlockAttempts, k)
			} else {
				m.unlockAttempts[k] = kept
			}
		}
	}
	recent := pruneTimes(m.unlockAttempts[ip], cutoff)
	if len(recent) >= unlockRateLimitMax {
		m.unlockAttempts[ip] = recent
		return false
	}
	m.unlockAttempts[ip] = append(recent, now)
	return true
}

func (m *Manager) resetUnlockAttempts(ip string) {
	m.unlockMu.Lock()
	delete(m.unlockAttempts, ip)
	m.unlockMu.Unlock()
}

func pruneTimes(times []time.Time, cutoff time.Time) []time.Time {
	if len(times) == 0 {
		return nil
	}
	out := times[:0]
	for _, ts := range times {
		if ts.After(cutoff) {
			out = append(out, ts)
		}
	}
	return out
}

func serveUnlockPage(w http.ResponseWriter, status int, errMsg string) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)

	errBlock := ""
	if errMsg != "" {
		errBlock = `<p class="err" role="alert">` + html.EscapeString(errMsg) + `</p>`
	}
	_, _ = w.Write([]byte(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>TailConnect Direct Network Unlock</title>
<style>
  :root { color-scheme: dark; }
  body { margin: 0; min-height: 100vh; display: grid; place-items: center; background: #081831; color: #f1f9ff; font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; }
  main { width: min(360px, calc(100vw - 32px)); padding: 28px; border-radius: 12px; background: #102442; border: 1px solid #2a4263; box-sizing: border-box; }
  h1 { margin: 0 0 8px; font-size: 18px; font-weight: 600; }
  p { margin: 0 0 18px; font-size: 13px; color: #c0d2ee; line-height: 1.45; }
  label { display: block; margin-bottom: 6px; font-size: 12px; color: #c0d2ee; }
  input { width: 100%; padding: 10px 12px; border-radius: 8px; border: 1px solid #738aab; background: #081831; color: #f1f9ff; font-size: 14px; box-sizing: border-box; }
  button { margin-top: 14px; width: 100%; padding: 10px 14px; border: 0; border-radius: 8px; background: #3af9ce; color: #051935; font-size: 14px; font-weight: 600; cursor: pointer; }
  button:hover { background: #a0ffe5; }
  :focus-visible { outline: 2px solid #3af9ce; outline-offset: 2px; }
  .err { margin: 0 0 14px; padding: 10px 12px; border-radius: 8px; background: #3b1219; border: 1px solid #7f1d1d; color: #fecaca; font-size: 13px; }
  @media (prefers-color-scheme: light) {
    :root { color-scheme: light; }
    body { background: #f5f8ff; color: #051935; }
    main { background: #ffffff; border-color: #d3e0ee; }
    p, label { color: #405578; }
    input { background: #edf3ff; color: #051935; border-color: #738aab; }
    button { background: #124ff5; color: #ffffff; }
    button:hover { background: #1630cd; }
    :focus-visible { outline-color: #124ff5; }
    .err { background: #f9eaf0; border-color: #ffbac7; color: #a6193a; }
  }
</style>
</head>
<body>
<main>
  <h1>Unlock Direct Network</h1>
  <p>Enter the host passphrase to access this TailConnect Direct Network session.</p>
  ` + errBlock + `
  <form method="POST" action="` + unlockPath + `">
    <label for="passphrase">Passphrase</label>
    <input id="passphrase" name="passphrase" type="password" autocomplete="current-password" required autofocus>
    <button type="submit">Unlock</button>
  </form>
</main>
</body>
</html>`))
}

func randomHex(nBytes int) (string, error) {
	raw := make([]byte, nBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

type loadedConfig struct {
	revokeOnDisable bool
	passSalt        []byte
	passHash        []byte
	passIter        int
}

func (m *Manager) applyLoadedConfigLocked(cfg loadedConfig) {
	m.revokeOnDisable = cfg.revokeOnDisable
	m.passSalt = cfg.passSalt
	m.passHash = cfg.passHash
	m.passIter = cfg.passIter
}

func loadConfig(dir string) (loadedConfig, error) {
	def := loadedConfig{revokeOnDisable: true}
	if strings.TrimSpace(dir) == "" {
		return def, nil
	}
	path := filepath.Join(dir, configFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return def, nil
		}
		return def, err
	}
	_ = os.Chmod(path, 0600)
	var pc persistedConfig
	if err := json.Unmarshal(raw, &pc); err != nil {
		return def, fmt.Errorf("parse Direct Network config: %w", err)
	}
	out := loadedConfig{revokeOnDisable: true}
	if pc.RevokeOnDisable != nil {
		out.revokeOnDisable = *pc.RevokeOnDisable
	}
	if pc.PassphraseSalt != "" || pc.PassphraseHash != "" {
		salt, err := hex.DecodeString(pc.PassphraseSalt)
		if err != nil || len(salt) != pbkdf2SaltBytes {
			return def, errors.New("invalid Direct Network passphrase salt")
		}
		hash, err := hex.DecodeString(pc.PassphraseHash)
		if err != nil || len(hash) != pbkdf2KeyBytes {
			return def, errors.New("invalid Direct Network passphrase hash")
		}
		iter := pc.PassphraseIter
		if iter <= 0 {
			iter = pbkdf2Iterations
		}
		out.passSalt = salt
		out.passHash = hash
		out.passIter = iter
	}
	return out, nil
}

func saveConfig(dir string, revokeOnDisable bool, salt, hash []byte, iter int) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	pc := persistedConfig{
		RevokeOnDisable: &revokeOnDisable,
	}
	if len(salt) > 0 && len(hash) > 0 {
		pc.PassphraseSalt = hex.EncodeToString(salt)
		pc.PassphraseHash = hex.EncodeToString(hash)
		pc.PassphraseIter = iter
	}
	raw, err := json.MarshalIndent(pc, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')

	f, err := os.CreateTemp(dir, ".directnet-config-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	dst := filepath.Join(dir, configFileName)
	if err = os.Rename(name, dst); err != nil {
		return err
	}
	return os.Chmod(dst, 0600)
}

func loadToken(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		value := strings.TrimSpace(string(raw))
		if len(value) != 64 {
			return "", errors.New("invalid Direct Network token file")
		}
		if _, err = hex.DecodeString(value); err != nil {
			return "", err
		}
		return value, os.Chmod(path, 0600)
	}
	if !os.IsNotExist(err) {
		return "", err
	}
	value, err := randomHex(32)
	if err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(value + "\n")
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	return value, closeErr
}

func loadCertificate(dir string) (tls.Certificate, error) {
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err == nil {
		_ = os.Chmod(keyPath, 0600)
		valid := len(cert.Certificate) > 0
		if valid {
			if leaf, parseErr := x509.ParseCertificate(cert.Certificate[0]); parseErr != nil || time.Now().Add(24*time.Hour).After(leaf.NotAfter) {
				valid = false
			}
		}
		if valid {
			return cert, nil
		}
	} else if _, e := os.Stat(certPath); e == nil {
		return tls.Certificate{}, fmt.Errorf("read Direct Network certificate: %w", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, err
	}
	t := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "TailConnect Direct Network"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}}
	if h, e := os.Hostname(); e == nil {
		t.DNSNames = append(t.DNSNames, h)
	}
	if addrs, e := net.InterfaceAddrs(); e == nil {
		for _, a := range addrs {
			ip, _, e := net.ParseCIDR(a.String())
			if e == nil && ip.IsGlobalUnicast() {
				t.IPAddresses = append(t.IPAddresses, ip)
			}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	pk, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return tls.Certificate{}, err
	}
	if err = os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pk}), 0600); err != nil {
		return tls.Certificate{}, err
	}
	if err = os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		return tls.Certificate{}, err
	}
	return tls.LoadX509KeyPair(certPath, keyPath)
}

// Track the underlying sockets so disabling the listener also disconnects
// hijacked WebSockets, which http.Server.Close does not close itself.
type trackingListener struct {
	net.Listener
	manager *Manager
	closed  bool // protected by manager.connMu
}

func (l *trackingListener) Close() error {
	l.manager.connMu.Lock()
	l.closed = true
	l.manager.connMu.Unlock()
	return l.Listener.Close()
}

func (l *trackingListener) Accept() (net.Conn, error) {
	c, e := l.Listener.Accept()
	if e != nil {
		return nil, e
	}
	t := &trackingConn{Conn: c, manager: l.manager}
	l.manager.connMu.Lock()
	if l.closed {
		l.manager.connMu.Unlock()
		_ = c.Close()
		return nil, net.ErrClosed
	}
	l.manager.connections[t] = struct{}{}
	l.manager.connMu.Unlock()
	return t, nil
}

type trackingConn struct {
	net.Conn
	manager *Manager
}

func (c *trackingConn) Close() error {
	c.manager.connMu.Lock()
	delete(c.manager.connections, c)
	c.manager.connMu.Unlock()
	return c.Conn.Close()
}

func (m *Manager) closeAllConnections() {
	m.connMu.Lock()
	conns := make([]net.Conn, 0, len(m.connections))
	for c := range m.connections {
		conns = append(conns, c)
	}
	m.connMu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (m *Manager) revokeSessionsLocked() (Status, error) {
	secret, err := randomHex(32)
	if err != nil {
		return Status{}, err
	}
	m.mu.Lock()
	m.sessionSecret = secret
	m.epoch.Add(1)
	st := m.statusLocked()
	m.mu.Unlock()
	m.closeAllConnections()
	return st, nil
}

// RevokeSessions invalidates all active browser session cookies and closes all
// active Direct Network TCP/WebSocket connections without changing the share-link token.
func (m *Manager) RevokeSessions() (Status, error) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	return m.revokeSessionsLocked()
}

// SetRevokeOnDisable updates whether disabling Direct Network rotates the
// session secret so browsers must re-authenticate when it is re-enabled.
func (m *Manager) SetRevokeOnDisable(revoke bool) (Status, error) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()

	m.mu.Lock()
	salt := m.passSalt
	hash := m.passHash
	iter := m.passIter
	m.mu.Unlock()

	if err := saveConfig(m.dir, revoke, salt, hash, iter); err != nil {
		return Status{}, err
	}
	m.mu.Lock()
	m.revokeOnDisable = revoke
	st := m.statusLocked()
	m.mu.Unlock()
	return st, nil
}

// SetPassphrase enables or rotates the optional Direct Network passphrase using
// PBKDF2-HMAC-SHA256, persists it atomically (0600), and revokes active sessions.
func (m *Manager) SetPassphrase(pass string) (Status, error) {
	if strings.TrimSpace(pass) == "" {
		return Status{}, ErrInvalidPassphrase
	}
	n := utf8.RuneCountInString(pass)
	if n < minPassphraseChars || n > maxPassphraseChars {
		return Status{}, ErrInvalidPassphrase
	}
	salt := make([]byte, pbkdf2SaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return Status{}, err
	}
	hash, err := pbkdf2.Key(sha256.New, pass, salt, pbkdf2Iterations, pbkdf2KeyBytes)
	if err != nil {
		return Status{}, err
	}

	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()

	m.mu.Lock()
	revokeOnDisable := m.revokeOnDisable
	m.mu.Unlock()

	if err := saveConfig(m.dir, revokeOnDisable, salt, hash, pbkdf2Iterations); err != nil {
		return Status{}, err
	}
	m.mu.Lock()
	m.passSalt = salt
	m.passHash = hash
	m.passIter = pbkdf2Iterations
	m.mu.Unlock()

	return m.revokeSessionsLocked()
}

// ClearPassphrase removes the optional Direct Network passphrase and revokes
// active sessions so clients re-authenticate under the updated policy.
func (m *Manager) ClearPassphrase() (Status, error) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()

	m.mu.Lock()
	revokeOnDisable := m.revokeOnDisable
	m.mu.Unlock()

	if err := saveConfig(m.dir, revokeOnDisable, nil, nil, 0); err != nil {
		return Status{}, err
	}
	m.mu.Lock()
	m.passSalt = nil
	m.passHash = nil
	m.passIter = 0
	m.mu.Unlock()

	return m.revokeSessionsLocked()
}

// RotateToken revokes shared links, browser cookies and active WebSockets.
func (m *Manager) RotateToken() (Status, error) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	token, err := randomHex(32)
	if err != nil {
		return Status{}, err
	}
	secret, err := randomHex(32)
	if err != nil {
		return Status{}, err
	}
	if err := os.MkdirAll(m.dir, 0700); err != nil {
		return Status{}, err
	}
	f, err := os.CreateTemp(m.dir, ".token-*")
	if err != nil {
		return Status{}, err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err != nil {
		_ = f.Close()
		return Status{}, err
	}
	_, err = f.WriteString(token + "\n")
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return Status{}, err
	}
	if closeErr != nil {
		return Status{}, closeErr
	}
	dst := filepath.Join(m.dir, "token")
	if err = os.Rename(name, dst); err != nil {
		return Status{}, err
	}
	if err = os.Chmod(dst, 0600); err != nil {
		return Status{}, err
	}
	m.mu.Lock()
	m.sessionSecret = secret
	if m.server != nil {
		m.epoch.Add(1)
		m.token = token
	}
	st := m.statusLocked()
	m.mu.Unlock()
	m.closeAllConnections()
	return st, nil
}
