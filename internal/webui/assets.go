package webui

import (
	"bytes"
	"embed"
	"io/fs"
	"net/http"
	"strings"
	"time"
)

//go:embed all:dist
var embeddedAssets embed.FS

// Handler serves only the non-sensitive demo page and its assets.
func Handler() http.Handler {
	return pageHandler("index.html")
}

// SyntheticHandler serves the interactive application entry page and assets.
func SyntheticHandler() http.Handler {
	return pageHandler("synthetic.html")
}

func HasSyntheticPage() bool {
	files, err := fs.Sub(embeddedAssets, "dist/site")
	if err != nil {
		return false
	}
	if _, err := fs.Stat(files, "synthetic.html"); err != nil {
		return false
	}
	_, err = fs.Sub(files, "assets")
	return err == nil
}

func pageHandler(entry string) http.Handler {
	files, err := fs.Sub(embeddedAssets, "dist/site")
	if err != nil {
		panic(err)
	}
	assets, err := fs.Sub(files, "assets")
	if err != nil {
		panic(err)
	}
	assetServer := http.StripPrefix("/assets/", http.FileServer(http.FS(assets)))
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet && request.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "método no permitido", http.StatusMethodNotAllowed)
			return
		}
		if request.URL.Path == "/" {
			page, err := fs.ReadFile(files, entry)
			if err != nil {
				http.NotFound(w, request)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			http.ServeContent(w, request, entry, time.Time{}, bytes.NewReader(page))
			return
		}
		if strings.HasPrefix(request.URL.Path, "/assets/") && len(request.URL.Path) > len("/assets/") {
			assetServer.ServeHTTP(w, request)
			return
		}
		http.NotFound(w, request)
	})
}
