//go:build !embedui

package webui

import (
	"io/fs"
	"testing/fstest"
)

const embeddedBuild = false

const devFallbackHTML = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>TailConnect (Dev Fallback)</title>
  <style>
    body { font-family: system-ui, sans-serif; background: #090b10; color: #e5e7eb; margin: 0; padding: 2rem; }
    main { max-width: 40rem; margin: 3rem auto; padding: 2rem; background: #111622; border: 1px solid #243047; border-radius: 12px; }
    code { background: #1b2335; padding: 0.15rem 0.4rem; border-radius: 4px; color: #7dd3fc; }
  </style>
</head>
<body>
  <main>
    <h1>TailConnect Backend Running</h1>
    <p>This binary was built without <code>-tags embedui</code>.</p>
    <p>Run <code>make dev-web</code> for Vite HMR or <code>make build</code> to compile with the embedded React dashboard.</p>
    <p>API health: <a href="/api/health" style="color:#38bdf8">/api/health</a></p>
  </main>
</body>
</html>
`

func distFS() fs.FS {
	return fstest.MapFS{
		"index.html": &fstest.MapFile{
			Data: []byte(devFallbackHTML),
		},
	}
}
