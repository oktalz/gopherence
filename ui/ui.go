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

func ServeStatic(w http.ResponseWriter, r *http.Request) {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Disable heuristic caching for embedded UI assets. Without this, browsers
	// happily hold onto auth.js / editor.js for hours, so a security-relevant
	// JS change (the CSRF header path is the canonical example) silently
	// fails on existing tabs even after the operator restarts the server.
	// "no-cache" still lets the browser cache the bytes — it just forces a
	// validating request on every load, and our embedded FS doesn't return
	// 304s, so each load gets the current bytes. That's the right tradeoff
	// for embedded assets that change with the binary.
	w.Header().Set("Cache-Control", "no-cache")
	http.StripPrefix("/static/", http.FileServer(http.FS(sub))).ServeHTTP(w, r)
}
