// Package directnet exposes an opt-in TLS listener for LAN and arbitrary VPNs.
package directnet

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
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
)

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
	Enabled     bool     `json:"enabled"`
	Address     string   `json:"address,omitempty"`
	URLs        []string `json:"urls"`
	Fingerprint string   `json:"certificate_sha256,omitempty"`
}

type Manager struct {
	epoch       atomic.Uint64
	lifecycle   sync.Mutex
	mu          sync.Mutex
	dir         string
	handler     http.Handler
	server      *http.Server
	listener    net.Listener
	token       string
	fingerprint string
	connMu      sync.Mutex
	connections map[net.Conn]struct{}
}

func New(dir string, handler http.Handler) *Manager {
	return &Manager{dir: dir, handler: handler, connections: make(map[net.Conn]struct{})}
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
	token, err := loadToken(filepath.Join(m.dir, "token"))
	if err != nil {
		return Status{}, err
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
	m.mu.Unlock()
	if srv == nil {
		return nil
	}
	err := srv.Close()
	m.connMu.Lock()
	conns := make([]net.Conn, 0, len(m.connections))
	for c := range m.connections {
		conns = append(conns, c)
	}
	m.connMu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	return err
}
func (m *Manager) Status() Status { m.mu.Lock(); defer m.mu.Unlock(); return m.statusLocked() }
func (m *Manager) statusLocked() Status {
	out := Status{Enabled: m.server != nil, URLs: []string{}}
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

// protect exchanges a share-link secret for an HttpOnly session cookie and
// removes the secret from the address bar before loading any assets.
func (m *Manager) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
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
		epoch := m.epoch.Load()
		m.mu.Unlock()
		valid := func(value string) bool {
			return token != "" && subtle.ConstantTimeCompare([]byte(value), []byte(token)) == 1
		}
		if supplied := r.URL.Query().Get("token"); supplied != "" && r.URL.Path == "/" && r.Method == http.MethodGet {
			if !valid(supplied) {
				http.Error(w, "invalid access token", http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "__Host-tailassist-direct", Value: token, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		supplied := ""
		if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			supplied = strings.TrimSpace(bearer)
		}
		if cookie, err := r.Cookie("__Host-tailassist-direct"); err == nil && supplied == "" {
			supplied = cookie.Value
		}
		if !valid(supplied) {
			http.Error(w, "open the Direct Network share link from the host dashboard", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), authKey{}, requestAuth{manager: m, epoch: epoch})))
	})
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
	raw = make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return "", err
	}
	value := hex.EncodeToString(raw)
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
	t := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "TailAssist Direct Network"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}}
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

// RotateToken revokes shared links, browser cookies and active WebSockets.
func (m *Manager) RotateToken() (Status, error) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Status{}, err
	}
	token := hex.EncodeToString(raw)
	if err := os.MkdirAll(m.dir, 0700); err != nil {
		return Status{}, err
	}
	f, err := os.CreateTemp(m.dir, ".token-*")
	if err != nil {
		return Status{}, err
	}
	name := f.Name()
	defer os.Remove(name)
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
	if err = os.Rename(name, filepath.Join(m.dir, "token")); err != nil {
		return Status{}, err
	}
	m.mu.Lock()
	if m.server != nil {
		m.epoch.Add(1)
		m.token = token
	}
	st := m.statusLocked()
	m.mu.Unlock()
	m.connMu.Lock()
	conns := make([]net.Conn, 0, len(m.connections))
	for c := range m.connections {
		conns = append(conns, c)
	}
	m.connMu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	return st, nil
}
