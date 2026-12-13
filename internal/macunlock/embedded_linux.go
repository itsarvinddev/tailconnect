package macunlock

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// The frame runs on its own short-lived loopback origin. Only this origin can
// use its WebSocket. The ticket goes in the URL fragment and WS subprotocol,
// never the request URL. There is no route for selecting another destination.
type embeddedSession struct {
	ctx                       context.Context
	cancel                    context.CancelFunc
	dashboard, origin, ticket string
	frame, script             []byte
	claimed                   atomic.Bool
	attach                    chan *websocket.Conn
	done                      chan struct{}
}

func embeddedAvailable() bool { return len(viewerHTML) > 0 && len(viewerJS) > 0 }

func startEmbedded(conn net.Conn, dashboardOrigin string) (Session, error) {
	if !embeddedAvailable() {
		return nil, ErrViewer
	}
	return serveEmbedded(conn, dashboardOrigin, viewerHTML, viewerJS, 15*time.Second)
}

func serveEmbedded(conn net.Conn, dashboard string, frame, script []byte, attachTimeout time.Duration) (*embeddedSession, error) {
	// This value is used as a CSP source and a postMessage target. Require
	// a canonical local origin even for calls outside the HTTP middleware.
	u, err := url.Parse(dashboard)
	if err != nil || u.Scheme != "http" || dashboard != "http://"+u.Host ||
		(u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" && u.Hostname() != "::1") {
		return nil, ErrViewer
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, ErrViewer
	}
	origin := "http://" + ln.Addr().String()
	if origin == dashboard {
		_ = ln.Close()
		return nil, ErrViewer
	}
	var key [32]byte
	rand.Read(key[:])
	ctx, cancel := context.WithCancel(context.Background())
	s := &embeddedSession{
		ctx: ctx, cancel: cancel, dashboard: dashboard, origin: origin,
		ticket: base64.RawURLEncoding.EncodeToString(key[:]),
		frame:  frame, script: script, attach: make(chan *websocket.Conn), done: make(chan struct{}),
	}
	server := &http.Server{Handler: s, ReadHeaderTimeout: 3 * time.Second, IdleTimeout: 5 * time.Second,
		WriteTimeout: 5 * time.Second, MaxHeaderBytes: 16 << 10, ErrorLog: log.New(io.Discard, "", 0)}
	go func() {
		defer s.Stop()
		_ = server.Serve(ln)
	}()
	go func() {
		defer close(s.done)
		defer server.Close()
		defer conn.Close()
		defer s.Stop()
		timer := time.NewTimer(attachTimeout)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
		case ws := <-s.attach:
			timer.Stop()
			defer ws.CloseNow()
			s.bridge(ws, conn)
		}
	}()
	return s, nil
}

func (s *embeddedSession) Address() (string, string) { return s.origin, s.ticket }
func (s *embeddedSession) Wait() error               { <-s.done; return nil }
func (s *embeddedSession) Stop()                     { s.cancel() }

func (s *embeddedSession) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	if s.ctx.Err() != nil || r.Method != "GET" || "http://"+r.Host != s.origin || r.URL.RawQuery != "" ||
		r.URL.RawPath != "" || r.URL.ForceQuery || r.URL.IsAbs() {
		http.NotFound(w, r)
		return
	}
	switch r.URL.Path {
	case "/":
		if r.Header.Get("Sec-Fetch-Dest") != "iframe" {
			http.NotFound(w, r)
			return
		}
		h.Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors "+s.dashboard+"; script-src 'self'; style-src 'unsafe-inline'; img-src data: blob:; connect-src ws://"+r.Host+"/stream; sandbox allow-scripts allow-same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), clipboard-read=(), clipboard-write=(), display-capture=()")
		h.Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, strings.Replace(string(s.frame), "__DASHBOARD_ORIGIN__", s.dashboard, 1))
	case "/viewer.js":
		h.Set("Content-Type", "text/javascript; charset=utf-8")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		_, _ = w.Write(s.script)
	case "/stream":
		s.openStream(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *embeddedSession) openStream(w http.ResponseWriter, r *http.Request) {
	protocol := "tailassist." + s.ticket
	if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != s.origin ||
		len(r.Header.Values("Sec-WebSocket-Protocol")) != 1 ||
		subtle.ConstantTimeCompare([]byte(r.Header.Get("Sec-WebSocket-Protocol")), []byte(protocol)) != 1 ||
		!s.claimed.CompareAndSwap(false, true) {
		http.NotFound(w, r)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{protocol}})
	if err != nil {
		s.Stop()
		return
	}
	// There is exactly one receiver. A reloaded frame cannot take over a
	// live session, even if it retained the previous ticket.
	select {
	case s.attach <- ws:
	case <-s.ctx.Done():
		_ = ws.CloseNow()
	}
}

func (s *embeddedSession) bridge(ws *websocket.Conn, mac net.Conn) {
	client := websocket.NetConn(s.ctx, ws, websocket.MessageBinary)
	ws.SetReadLimit(64 << 10)
	closeMac := context.AfterFunc(s.ctx, func() { _ = mac.Close() })
	defer closeMac()
	if err := client.SetDeadline(time.Now().Add(8 * time.Second)); err != nil {
		return
	}
	if !selectAccountAuth(client, mac) || client.SetDeadline(time.Time{}) != nil {
		return
	}
	// Two bounded streams. Cancellation or EOF on either side stops both
	// directions. Never parse, log, buffer for replay, or retry a sign-in.
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_, _ = io.Copy(client, mac)
		s.Stop()
	}()
	_, _ = io.Copy(mac, client)
	s.Stop()
	<-finished
}

// The Mac socket has already negotiated version 3.8 and offered ARD. Replay
// only that one choice to noVNC, then forward its selection on the same socket.
func selectAccountAuth(client io.ReadWriter, mac io.Writer) bool {
	const version = "RFB 003.008\n"
	var buf [len(version)]byte
	if _, err := io.WriteString(client, version); err != nil {
		return false
	}
	if _, err := io.ReadFull(client, buf[:]); err != nil || string(buf[:]) != version {
		return false
	}
	if _, err := client.Write([]byte{1, 30}); err != nil {
		return false
	}
	if _, err := io.ReadFull(client, buf[:1]); err != nil || buf[0] != 30 {
		return false
	}
	n, err := mac.Write(buf[:1])
	return n == 1 && err == nil
}
