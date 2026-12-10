package audiomodels

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestInstallVerifyServeAndRemoveDeepFilterNet3Pack(t *testing.T) {
	workletBytes := []byte("registerProcessor('workadventure-deepfilternet', class {});")
	wasmBytes := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	modelBytes := []byte{0x1f, 0x8b, 0x08, 0x00, 0xde, 0xad, 0xbe, 0xef}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/deepfilternet-worklet-processor.js":
			_, _ = w.Write(workletBytes)
		case "/deepfilternet/df_bg.wasm":
			_, _ = w.Write(wasmBytes)
		case "/deepfilternet/DeepFilterNet3_onnx.tar.gz":
			_, _ = w.Write(modelBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mgr := NewManager(ManagerConfig{
		RootDir: t.TempDir(),
		BaseURL: srv.URL,
		Assets: []AssetSpec{
			{
				Key:            "worklet",
				FileName:       "deepfilternet-worklet-processor.js",
				UpstreamPath:   "deepfilternet-worklet-processor.js",
				ContentType:    "text/javascript; charset=utf-8",
				ExpectedSHA256: sha256Hex(workletBytes),
				ExpectedBytes:  int64(len(workletBytes)),
			},
			{
				Key:            "wasm",
				FileName:       "df_bg.wasm",
				UpstreamPath:   "deepfilternet/df_bg.wasm",
				ContentType:    "application/wasm",
				ExpectedSHA256: sha256Hex(wasmBytes),
				ExpectedBytes:  int64(len(wasmBytes)),
			},
			{
				Key:            "model",
				FileName:       "DeepFilterNet3_onnx.tar.gz",
				UpstreamPath:   "deepfilternet/DeepFilterNet3_onnx.tar.gz",
				ContentType:    "application/octet-stream",
				ExpectedSHA256: sha256Hex(modelBytes),
				ExpectedBytes:  int64(len(modelBytes)),
			},
		},
	})

	if st := mgr.Status(); st.Installed {
		t.Fatalf("expected uninstalled initially, got %+v", st)
	}

	st, err := mgr.Install(context.Background())
	if err != nil {
		t.Fatalf("Install() failed: %v", err)
	}
	if !st.Installed || st.DownloadedBytes != st.TotalBytes {
		t.Fatalf("expected installed status, got %+v", st)
	}

	// Serve WASM asset and verify exact MIME + immutable cache header.
	rec := httptest.NewRecorder()
	mgr.ServeAsset(rec, httptest.NewRequest(http.MethodGet, "/assets/df_bg.wasm", nil), "df_bg.wasm")
	if rec.Code != http.StatusOK {
		t.Fatalf("ServeAsset(wasm) = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/wasm" {
		t.Fatalf("ServeAsset(wasm) Content-Type = %q, want application/wasm", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Fatalf("ServeAsset(wasm) Cache-Control = %q, want immutable", cc)
	}

	// Serve model archive without Content-Encoding: gzip so browser never double-inflates.
	modelRec := httptest.NewRecorder()
	mgr.ServeAsset(modelRec, httptest.NewRequest(http.MethodGet, "/assets/DeepFilterNet3_onnx.tar.gz", nil), "DeepFilterNet3_onnx.tar.gz")
	if modelRec.Code != http.StatusOK {
		t.Fatalf("ServeAsset(model) = %d, want 200", modelRec.Code)
	}
	if ce := modelRec.Header().Get("Content-Encoding"); ce != "" {
		t.Fatalf("ServeAsset(model) Content-Encoding = %q, want empty", ce)
	}

	// Reject unknown or path-traversal filenames cleanly.
	badRec := httptest.NewRecorder()
	mgr.ServeAsset(badRec, httptest.NewRequest(http.MethodGet, "/assets/../etc/passwd", nil), "../etc/passwd")
	if badRec.Code != http.StatusNotFound {
		t.Fatalf("ServeAsset(traversal) = %d, want 404", badRec.Code)
	}

	// Remove cleans disk cache.
	removed, err := mgr.Remove()
	if err != nil {
		t.Fatalf("Remove() failed: %v", err)
	}
	if removed.Installed {
		t.Fatalf("expected uninstalled after Remove(), got %+v", removed)
	}
}

func TestInstallRejectsCorruptSHA256(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("tampered-bytes"))
	}))
	defer srv.Close()

	mgr := NewManager(ManagerConfig{
		RootDir: t.TempDir(),
		BaseURL: srv.URL,
		Assets: []AssetSpec{
			{
				Key:            "wasm",
				FileName:       "df_bg.wasm",
				UpstreamPath:   "deepfilternet/df_bg.wasm",
				ContentType:    "application/wasm",
				ExpectedSHA256: strings.Repeat("0", 64),
				ExpectedBytes:  14,
			},
		},
	})

	st, err := mgr.Install(context.Background())
	if err == nil {
		t.Fatalf("expected sha256 mismatch error, got nil")
	}
	if !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("unexpected error: %v", err)
	}
	if st.Installed {
		t.Fatalf("tampered asset must never mark pack installed")
	}
}
