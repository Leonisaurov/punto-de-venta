package webui

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed all:dist
var embeddedAssets embed.FS

// Handler serves the frontend files compiled into the executable.
func Handler() http.Handler {
	files, err := fs.Sub(embeddedAssets, "dist/site")
	if err != nil {
		panic(err)
	}
	return http.FileServer(http.FS(files))
}
