package webui

import (
	"embed"
	"io/fs"
)

// Build ui/ first (npm ci && npm run build). The generated assets are the only
// embedded content; no installation data or environment file is included.
//
//go:embed all:dist
var content embed.FS

func Files() fs.FS {
	root, err := fs.Sub(content, "dist")
	if err != nil {
		panic("embedded UI is missing")
	}
	return root
}
