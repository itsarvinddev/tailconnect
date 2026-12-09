//go:build embedui

package webui

import (
	"embed"
	"io/fs"
)

const embeddedBuild = true

//go:embed all:dist
var embeddedAssets embed.FS

func distFS() fs.FS {
	sub, err := fs.Sub(embeddedAssets, "dist")
	if err != nil {
		panic("webui: embedded dist directory missing: " + err.Error())
	}
	return sub
}
