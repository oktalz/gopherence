package ui

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed viewer.html
var Viewer []byte

//go:embed print.html
var Print []byte

//go:embed editor.html
var Editor []byte

//go:embed presenter.html
var Presenter []byte

//go:embed login.html
var Login []byte

//go:embed static/favicon.svg
var DefaultFavicon []byte

//go:embed static
var staticFS embed.FS

// StaticFS returns the embedded ui/static tree rooted at its top level (so
// "viewer.css", "prism/loader.js", etc. are valid names). Used by the HTML
// bundle exporter to copy every asset the offline viewer needs.
func StaticFS() (fs.FS, error) {
	return fs.Sub(staticFS, "static")
}

func ServeStatic(w http.ResponseWriter, r *http.Request) {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Force revalidation so security-relevant JS changes reach existing tabs after restart.
	w.Header().Set("Cache-Control", "no-cache")
	http.StripPrefix("/static/", http.FileServer(http.FS(sub))).ServeHTTP(w, r)
}
