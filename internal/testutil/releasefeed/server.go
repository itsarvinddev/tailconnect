// Package releasefeed adds detached signatures to HTTP test fixtures. The key
// is generated for each server and never trusted by production clients.
package releasefeed

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	openpgp "github.com/ProtonMail/go-crypto/openpgp/v2"
)

type Server struct {
	*httptest.Server
	PublicKey string
}

func New(t *testing.T, handler http.Handler) *Server {
	t.Helper()
	cfg := &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA, Curve: packet.Curve25519}
	key, err := openpgp.NewEntity("Test release", "", "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	out, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := key.Serialize(out); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var signature bytes.Buffer
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "manifest.json.asc") {
			mu.Lock()
			defer mu.Unlock()
			_, _ = w.Write(signature.Bytes())
			return
		}
		if !strings.HasSuffix(r.URL.Path, "manifest.json") {
			handler.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, r)
		mu.Lock()
		defer mu.Unlock()
		signature.Reset()
		if err := openpgp.ArmoredDetachSign(&signature, []*openpgp.Entity{key}, bytes.NewReader(rec.Body.Bytes()), nil); err != nil {
			t.Errorf("signing fixture: %v", err)
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}))
	return &Server{srv, buf.String()}
}
