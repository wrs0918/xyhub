package xyhub

import (
	"embed"
	"io/fs"
)

//go:embed all:web/dist
var embeddedWebDist embed.FS

// WebDistFS returns the sub-filesystem rooted at web/dist for SPA serving.
func WebDistFS() (fs.FS, error) {
	return fs.Sub(embeddedWebDist, "web/dist")
}
