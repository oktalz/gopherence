package ui

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strings"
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

// staticGzCache holds gzip-compressed copies of compressible static files,
// keyed by path. The embedded tree is immutable for the life of the process, so
// each file is compressed at most once (best ratio) and reused — a 3 MB lib is
// never re-gzipped per request. Bounded by the number of distinct static files.
var (
	staticGzMu    sync.RWMutex
	staticGzCache = map[string][]byte{}
)

func ServeStatic(w http.ResponseWriter, r *http.Request) {
	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Sanitize "/static/<name>" into a clean FS path; reject traversal/dirs.
	name := strings.TrimPrefix(r.URL.Path, "/static/")
	name = strings.TrimPrefix(path.Clean("/"+name), "/")
	if name == "" || strings.HasSuffix(r.URL.Path, "/") {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(sub, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	ctype := mime.TypeByExtension(path.Ext(name))
	if ctype == "" {
		ctype = http.DetectContentType(data)
	}
	w.Header().Set("Content-Type", ctype)
	// Force revalidation so security-relevant JS changes reach existing tabs after restart.
	w.Header().Set("Cache-Control", "no-cache")

	if compressibleType(ctype) && acceptsGzip(r) {
		gz := cachedStaticGzip(name, data)
		if gz != nil {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Vary", "Accept-Encoding")
			_, _ = w.Write(gz)
			return
		}
	}
	_, _ = w.Write(data)
}

// cachedStaticGzip returns the gzip bytes for a static file, compressing and
// caching on first use. Returns nil if compression somehow grows the file
// (tiny inputs), so the caller falls back to the raw bytes.
func cachedStaticGzip(name string, data []byte) []byte {
	staticGzMu.RLock()
	gz, ok := staticGzCache[name]
	staticGzMu.RUnlock()
	if ok {
		return gz
	}
	gz = gzipCompress(data)
	if len(gz) >= len(data) {
		gz = nil // not worth it; cache the decision as nil too
	}
	staticGzMu.Lock()
	staticGzCache[name] = gz
	staticGzMu.Unlock()
	return gz
}

// gzipCompress returns data gzipped at best compression. Used for content that
// is compressed once and cached (static files, bundles), so ratio beats speed.
func gzipCompress(data []byte) []byte {
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	_, _ = zw.Write(data)
	_ = zw.Close()
	return buf.Bytes()
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		if strings.EqualFold(strings.TrimSpace(strings.SplitN(part, ";", 2)[0]), "gzip") {
			return true
		}
	}
	return false
}

// compressibleType mirrors the predicate in package handlers (kept local to
// avoid an import cycle): text/* plus a few structured types; never SSE.
func compressibleType(ct string) bool {
	ct = strings.ToLower(ct)
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	ct = strings.TrimSpace(ct)
	if ct == "text/event-stream" {
		return false
	}
	if strings.HasPrefix(ct, "text/") {
		return true
	}
	switch ct {
	case "application/json",
		"application/javascript", "text/javascript",
		"application/xml", "application/xhtml+xml",
		"image/svg+xml",
		"application/manifest+json",
		"application/wasm":
		return true
	}
	return false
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
	gz      []byte // precomputed gzip of body (built once at startup)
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
	body := buf.Bytes()
	sum := sha256.Sum256(body)
	return assetBundle{
		body:    body,
		gz:      gzipCompress(body), // immutable bundle → compress once here.
		version: hex.EncodeToString(sum[:])[:12],
		ctype:   ctype,
	}, nil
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
	serveBundle(w, r, appCSS)
}

func ServeAppJS(w http.ResponseWriter, r *http.Request) {
	bundleOnce.Do(buildBundles)
	serveBundle(w, r, appJS)
}

func serveBundle(w http.ResponseWriter, r *http.Request, b assetBundle) {
	if bundleErr != nil || b.body == nil {
		http.Error(w, "bundle unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", b.ctype)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	// Serve the gzip computed once at startup when the client accepts it.
	if b.gz != nil && acceptsGzip(r) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Vary", "Accept-Encoding")
		_, _ = w.Write(b.gz)
		return
	}
	_, _ = w.Write(b.body)
}
