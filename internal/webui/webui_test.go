package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestHandlerServesIndexAndSPAFallback(t *testing.T) {
	h := Handler()

	for _, p := range []string{"/", "/rooms/rm_123"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", p, rec.Code)
		}
		if !strings.Contains(strings.ToLower(rec.Body.String()), "<html") {
			t.Fatalf("GET %s expected HTML response, got %q", p, rec.Body.String())
		}
	}
}

func TestHandlerServesWasmAndWorkletMimeTypes(t *testing.T) {
	memFS := fstest.MapFS{
		"index.html":                   &fstest.MapFile{Data: []byte("<html><body>ok</body></html>")},
		"assets/rnnoise-abc123.wasm":   &fstest.MapFile{Data: []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}},
		"assets/worklet-def456.js":     &fstest.MapFile{Data: []byte("registerProcessor('test', class {});")},
	}
	h := handlerForFS(memFS)

	wasmRec := httptest.NewRecorder()
	h.ServeHTTP(wasmRec, httptest.NewRequest(http.MethodGet, "/assets/rnnoise-abc123.wasm", nil))
	if wasmRec.Code != http.StatusOK {
		t.Fatalf("GET wasm status = %d, want 200", wasmRec.Code)
	}
	if ct := wasmRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/wasm") {
		t.Fatalf("GET wasm Content-Type = %q, want application/wasm", ct)
	}
	if cc := wasmRec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("GET wasm Cache-Control = %q, want immutable caching", cc)
	}

	jsRec := httptest.NewRecorder()
	h.ServeHTTP(jsRec, httptest.NewRequest(http.MethodGet, "/assets/worklet-def456.js", nil))
	if jsRec.Code != http.StatusOK {
		t.Fatalf("GET worklet js status = %d, want 200", jsRec.Code)
	}
	if ct := jsRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/javascript") {
		t.Fatalf("GET worklet js Content-Type = %q, want text/javascript", ct)
	}
}
