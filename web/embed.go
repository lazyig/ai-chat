// Package web embeds the built SPA (web/dist).
//
// web/dist/.gitkeep is committed so that `go build` works on a fresh clone
// before the frontend has been built; the Vite config recreates it after
// each build (Vite empties outDir). Without index.html the server shows a
// placeholder page.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist returns the built frontend rooted at dist/.
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
