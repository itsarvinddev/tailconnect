// Package webui serves the TailConnect frontend bundle using a clean dual-mode
// build-tag split:
//   - Default (`!embedui`): serves a lightweight fallback page so fresh clones
//     build and pass `go test ./...` without committing compiled assets.
//   - Embedded (`-tags embedui`): embeds `internal/webui/dist` produced by Vite.
package webui

import (
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
)

func init() {
	// Minimal Linux containers, macOS, and Windows hosts sometimes lack `.wasm`
	// in the system MIME database, which causes browsers to reject
	// WebAssembly.instantiateStreaming(). Register it explicitly once.
	_ = mime.AddExtensionType(".wasm", "application/wasm")
}

// IsEmbedded reports whether the compiled frontend bundle was embedded at build time.
func IsEmbedded() bool {
	return embeddedBuild
}

// Handler returns an http.Handler serving static web assets with SPA fallback
// to index.html for client-side routes.
func Handler() http.Handler {
	return handlerForFS(distFS())
}

func handlerForFS(sub fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(sub))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if clean == "" {
			clean = "index.html"
		}

		if f, err := sub.Open(clean); err == nil {
			info, statErr := f.Stat()
			_ = f.Close()
			if statErr == nil && !info.IsDir() {
				switch strings.ToLower(path.Ext(clean)) {
				case ".wasm":
					w.Header().Set("Content-Type", "application/wasm")
				case ".js", ".mjs":
					w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
				}
				if strings.HasPrefix(clean, "assets/") {
					// Vite content-hashes filenames under assets/, so WASM models
					// and AudioWorklets can be cached safely across sessions.
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				fileServer.ServeHTTP(w, r)
				return
			}
		}

		// SPA fallback to index.html
		indexBytes, err := fs.ReadFile(sub, "index.html")
		if err != nil {
			http.Error(w, "TailConnect web UI unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(indexBytes)
	})
}
