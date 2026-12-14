package web

import (
	"embed"
	"io/fs"
)

//go:embed all:static
var embeddedFiles embed.FS

// StaticFS returns the embedded offline Web UI rooted at static/.
func StaticFS() (fs.FS, error) {
	return fs.Sub(embeddedFiles, "static")
}
