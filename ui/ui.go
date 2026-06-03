package ui

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"regexp"
	"sync"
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

// --- Asset bundling ------------------------------------------------------
//
// The viewer's head links ~17 small first-party CSS/JS files. On HTTP/1.1
// that's a request per file. We concatenate the bundleable ones into a single
// /static/app.css and /static/app.js, served with a content-hash version and
// immutable caching, collapsing those ~17 requests into 2.
//
// The list of files to bundle is read straight from viewer.html's BUNDLE
// markers, so the HTML tags stay the single source of truth — no second list
// to keep in sync, and the offline export (which leaves the markers as inert
// comments and copies each file individually) is unaffected.

type assetBundle struct {
	body    []byte
	version string // first 12 hex chars of the content's SHA-256
	ctype   string
}

var (
	bundleOnce sync.Once
	appCSS     assetBundle
	appJS      assetBundle
	viewerHTML []byte // Viewer with each BUNDLE marker block collapsed to one tag
	bundleErr  error

	cssBlockRe = regexp.MustCompile(`(?s)<!--BUNDLE:CSS-START-->(.*?)<!--BUNDLE:CSS-END-->`)
	jsBlockRe  = regexp.MustCompile(`(?s)<!--BUNDLE:JS-START-->(.*?)<!--BUNDLE:JS-END-->`)
	hrefRe     = regexp.MustCompile(`href="/static/([^"?]+)"`)
	srcRe      = regexp.MustCompile(`src="/static/([^"?]+)"`)
)

func buildBundles() {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		bundleErr = err
		return
	}
	cssBlock := cssBlockRe.FindSubmatch(Viewer)
	jsBlock := jsBlockRe.FindSubmatch(Viewer)
	if cssBlock == nil || jsBlock == nil {
		bundleErr = fmt.Errorf("ui: viewer BUNDLE markers not found")
		return
	}
	if appCSS, err = concatAssets(sub, hrefRe.FindAllSubmatch(cssBlock[1], -1), "text/css; charset=utf-8"); err != nil {
		bundleErr = err
		return
	}
	if appJS, err = concatAssets(sub, srcRe.FindAllSubmatch(jsBlock[1], -1), "text/javascript; charset=utf-8"); err != nil {
		bundleErr = err
		return
	}
	html := cssBlockRe.ReplaceAllLiteral(Viewer,
		[]byte(`<link rel="stylesheet" href="/static/app.css?v=`+appCSS.version+`">`))
	html = jsBlockRe.ReplaceAllLiteral(html,
		[]byte(`<script src="/static/app.js?v=`+appJS.version+`"></script>`))
	viewerHTML = html
}

func concatAssets(sub fs.FS, matches [][][]byte, ctype string) (assetBundle, error) {
	var buf bytes.Buffer
	for _, m := range matches {
		name := string(m[1])
		data, err := fs.ReadFile(sub, name)
		if err != nil {
			return assetBundle{}, fmt.Errorf("ui: bundle asset %q: %w", name, err)
		}
		fmt.Fprintf(&buf, "\n/* %s */\n", name)
		buf.Write(data)
		buf.WriteByte('\n')
	}
	sum := sha256.Sum256(buf.Bytes())
	return assetBundle{body: buf.Bytes(), version: hex.EncodeToString(sum[:])[:12], ctype: ctype}, nil
}

// ViewerHTML returns the viewer shell for the live server, with the per-file
// CSS/JS tags collapsed to the two bundle tags. If bundling fails for any
// reason it falls back to the raw Viewer (whose individual tags still work).
func ViewerHTML() []byte {
	bundleOnce.Do(buildBundles)
	if bundleErr != nil || viewerHTML == nil {
		return Viewer
	}
	return viewerHTML
}

// ServeAppCSS and ServeAppJS serve the concatenated bundles. The URL carries a
// ?v=<hash> that changes whenever the contents change, so we can mark them
// immutable: a code change yields a new URL (referenced by ViewerHTML), which
// preserves the "new JS reaches tabs after restart" property without revalidating.
func ServeAppCSS(w http.ResponseWriter, r *http.Request) {
	bundleOnce.Do(buildBundles)
	serveBundle(w, appCSS)
}

func ServeAppJS(w http.ResponseWriter, r *http.Request) {
	bundleOnce.Do(buildBundles)
	serveBundle(w, appJS)
}

func serveBundle(w http.ResponseWriter, b assetBundle) {
	if bundleErr != nil || b.body == nil {
		http.Error(w, "bundle unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", b.ctype)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	_, _ = w.Write(b.body)
}
