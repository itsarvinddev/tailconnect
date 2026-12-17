package webui

import (
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
)

func init() {
	// Minimal OS MIME databases sometimes omit .wasm, causing browsers to reject WebAssembly.instantiateStreaming.
	_ = mime.AddExtensionType(".wasm", "application/wasm")
}

func IsEmbedded() bool {
	return embeddedBuild
}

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
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				fileServer.ServeHTTP(w, r)
				return
			}
		}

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
