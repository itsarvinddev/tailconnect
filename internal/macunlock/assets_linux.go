//go:build embedui

package macunlock

import _ "embed"

// Keep the sign-in client separate from the regular dashboard, public assets
// and guest routes. Only Linux desktop builds use these files.

//go:embed dist/index.html
var viewerHTML []byte

//go:embed dist/viewer.js
var viewerJS []byte
