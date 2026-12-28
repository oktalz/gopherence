package ui

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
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

// staticEntry is everything ServeStatic needs for one embedded file, built
// once on first request: the embedded tree is immutable for the life of the
// process, so the bytes, the gzip rendition (best ratio), the content type
// and the ETag never change. Bounded by the number of distinct static files.
type staticEntry struct {
	ctype string
	etag  string // strong validator over the raw bytes
	data  []byte
	gz    []byte // nil when not compressible or compression doesn't pay
}

var (
	staticSub     fs.FS
	staticSubErr  error
	staticSubOnce sync.Once

	staticMu    sync.RWMutex
	staticCache = map[string]*staticEntry{}
)

func staticEntryFor(name string) (*staticEntry, error) {
	staticMu.RLock()
	e, ok := staticCache[name]
	staticMu.RUnlock()
	if ok {
		return e, nil
	}
	staticSubOnce.Do(func() { staticSub, staticSubErr = fs.Sub(staticFS, "static") })
	if staticSubErr != nil {
		return nil, staticSubErr
	}
	data, err := fs.ReadFile(staticSub, name)
	if err != nil {
		return nil, err
	}
	e = &staticEntry{data: data}
	e.ctype = mime.TypeByExtension(path.Ext(name))
	if e.ctype == "" {
		e.ctype = http.DetectContentType(data)
	}
	sum := sha256.Sum256(data)
	e.etag = `"` + hex.EncodeToString(sum[:12]) + `"`
	if compressibleType(e.ctype) {
		if gz := gzipCompress(data); len(gz) < len(data) {
			e.gz = gz
		}
	}
	staticMu.Lock()
	if prev, ok := staticCache[name]; ok {
		e = prev // lost a race; keep the first
	} else {
		staticCache[name] = e
	}
	staticMu.Unlock()
	return e, nil
}

// etagMatches reports whether an If-None-Match header lists etag (or "*").
// Weak comparison, as RFC 9110 requires for If-None-Match: a W/ prefix that a
// proxy or the gzip layer may add still matches.
func etagMatches(header, etag string) bool {
	for t := range strings.SplitSeq(header, ",") {
		t = strings.TrimSpace(t)
		if t == "*" || strings.TrimPrefix(t, "W/") == etag {
			return true
		}
	}
	return false
}

func ServeStatic(w http.ResponseWriter, r *http.Request) {
	// Sanitize "/static/<name>" into a clean FS path; reject traversal/dirs.
	name := strings.TrimPrefix(r.URL.Path, "/static/")
	name = strings.TrimPrefix(path.Clean("/"+name), "/")
	if name == "" || strings.HasSuffix(r.URL.Path, "/") {
		http.NotFound(w, r)
		return
	}
	e, err := staticEntryFor(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	h := w.Header()
	h.Set("Content-Type", e.ctype)
	// Force revalidation so security-relevant JS changes reach existing tabs
	// after restart; the ETag turns that revalidation into a bodiless 304.
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", e.etag)
	if e.gz != nil {
		h.Set("Vary", "Accept-Encoding")
	}
	if inm := r.Header.Get("If-None-Match"); inm != "" && etagMatches(inm, e.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if e.gz != nil && acceptsGzip(r) {
		h.Set("Content-Encoding", "gzip")
		_, _ = w.Write(e.gz)
		return
	}
	_, _ = w.Write(e.data)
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
	for part := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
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
	version string // first 12 hex chars of the content's SHA-256
	ctype   string
	body    []byte
	gz      []byte // precomputed gzip of body (built once at startup)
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
		bundleErr = errors.New("ui: viewer BUNDLE markers not found")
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
