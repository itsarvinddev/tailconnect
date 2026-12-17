//go:build embedui

package macunlock

import _ "embed"

//go:embed dist/index.html
var viewerHTML []byte

//go:embed dist/viewer.js
var viewerJS []byte
