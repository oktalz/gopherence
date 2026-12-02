// Package htmlbundle builds a self-contained, offline HTML export of a deck:
// the existing viewer shell + every static asset it needs + the deck's media,
// with all slide data baked in so it runs with no server. Output is a .zip
// containing:
//
//	index.html          the viewer, with absolute /static and /assets paths
//	                    rewritten relative and the offline shim injected
//	deck-data.js        window.__SLIDES_BUNDLE = { deck, slides, slide, render, terminal }
//	bundle-runtime.js   the fetch/EventSource shim (answers /api from baked data)
//	static/…            copy of ui/static (Prism, KaTeX, mermaid, chart.js, …)
//	assets/…            copy of the deck's assets/ dir
//
// It deliberately reuses render.Slide output verbatim (animations live), so the
// exported deck behaves like the online viewer — code highlighting, charts,
// math, mermaid, QR and click-step animations all keep working offline.
package htmlbundle

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"time"

	"github.com/oktalz/gopherence/ui"
)

//go:embed bundle-runtime.js
var runtimeJS []byte

// Slide is one slide's baked payload: the JSON the viewer's /api/slide returns
// and the HTML its /api/slide/render?live=1 returns.
type Slide struct {
	ID       string
	DataJSON json.RawMessage
	HTML     string
}

// Input is everything Build needs. The caller (an HTTP handler) is responsible
// for producing the rendered HTML and JSON so this package stays free of the
// render/store/handler machinery.
type Input struct {
	// IndexHTML is the viewer template (ui.Viewer).
	IndexHTML []byte
	// DeckJSON is the /api/deck payload.
	DeckJSON json.RawMessage
	// SlidesJSON is the /api/slides summary list payload.
	SlidesJSON json.RawMessage
	// Slides is every slide in deck order (hidden included; the viewer filters
	// using SlidesJSON, exactly as online).
	Slides []Slide
	// Terminal maps "<slideID>:<elID>" → cached run JSON, replayed offline.
	Terminal map[string]json.RawMessage
	// StaticFS is the ui/static tree (ui.StaticFS()).
	StaticFS fs.FS
	// AssetsFS is the deck's assets dir; may be nil when there are none.
	AssetsFS fs.FS
}

// staticRewriteFiles are the text files under static/ that construct absolute
// "/static/..." URLs at runtime. We rewrite them to document-relative so the
// bundle works from file:// and from a hosted subpath. Everything else
// (minified libs, CSS) is copied byte-for-byte.
var staticRewriteFiles = map[string]bool{
	"prism/loader.js":        true, // autoloader languages_path
	"prism/scoped-loader.js": true, // per-element code theme stylesheets
}

// Build writes the zip to w.
func Build(w io.Writer, in Input) error {
	zw := zip.NewWriter(w)

	index := buildIndex(in.IndexHTML)
	if err := writeZip(zw, "index.html", index); err != nil {
		return err
	}
	if err := writeZip(zw, "bundle-runtime.js", runtimeJS); err != nil {
		return err
	}
	if err := writeZip(zw, "deck-data.js", buildDeckData(in)); err != nil {
		return err
	}

	// Deck-provided Prism grammars go where the autoloader looks for them,
	// shadowing a built-in component of the same name (as the server does).
	grammars := ui.DeckGrammars(in.AssetsFS)
	shadowed := make(map[string]bool, len(grammars))
	for lang, p := range grammars {
		data, err := fs.ReadFile(in.AssetsFS, p)
		if err != nil {
			continue
		}
		comp := "prism/components/prism-" + lang + ".min.js"
		if err := writeZip(zw, "static/"+comp, data); err != nil {
			return err
		}
		shadowed[comp] = true
	}

	if in.StaticFS != nil {
		if err := copyTree(zw, in.StaticFS, "static/", staticRewriteFiles, shadowed); err != nil {
			return fmt.Errorf("htmlbundle: copy static: %w", err)
		}
	}
	if in.AssetsFS != nil {
		// Asset failures are non-fatal: an empty/absent assets dir is normal.
		_ = copyTree(zw, in.AssetsFS, "assets/", nil, nil)
	}

	return zw.Close()
}

// buildIndex rewrites the viewer HTML for offline use: absolute /static and
// /favicon references become relative, and the offline data + shim scripts are
// injected ahead of the viewer's own scripts so they take effect first. /api/
// and /login are intentionally left absolute — the shim matches on /api/, and
// /login is never reached offline.
func buildIndex(viewer []byte) []byte {
	s := string(viewer)
	s = strings.NewReplacer(
		`"/static/`, `"static/`,
		`'/static/`, `'static/`,
		`"/favicon`, `"favicon`,
		`'/favicon`, `'favicon`,
	).Replace(s)

	inject := "<script src=\"deck-data.js\"></script>\n" +
		"<script src=\"bundle-runtime.js\"></script>\n"
	// Inject right after the charset meta so the shim installs before the
	// viewer's inline fetch wrapper and before any /static script loads.
	if i := strings.Index(s, "<meta charset=\"utf-8\">"); i >= 0 {
		at := i + len("<meta charset=\"utf-8\">")
		s = s[:at] + "\n" + inject + s[at:]
	} else if i := strings.Index(s, "<head>"); i >= 0 {
		at := i + len("<head>")
		s = s[:at] + "\n" + inject + s[at:]
	} else {
		s = inject + s
	}
	return []byte(s)
}

// buildDeckData serializes the baked payload into a JS file that assigns the
// global the shim reads. The slide render HTML has its absolute /assets URLs
// rewritten relative here, so images/media resolve inside the bundle.
func buildDeckData(in Input) []byte {
	render := make(map[string]string, len(in.Slides))
	slide := make(map[string]json.RawMessage, len(in.Slides))
	for _, sl := range in.Slides {
		render[sl.ID] = rewriteAssetURLs(sl.HTML)
		if sl.DataJSON != nil {
			slide[sl.ID] = sl.DataJSON
		}
	}
	payload := map[string]any{
		"deck":     orNull(in.DeckJSON),
		"slides":   orEmptyArr(in.SlidesJSON),
		"slide":    slide,
		"render":   render,
		"terminal": in.Terminal,
	}
	// deck-data.js is loaded as an EXTERNAL <script src>, so a literal
	// "</script>" inside a JSON string is just data — no HTML-parser breakout
	// to guard against (that only affects inline scripts). We must NOT rewrite
	// it, or we'd corrupt embed-element HTML that legitimately contains scripts.
	b, _ := json.Marshal(payload)
	out := make([]byte, 0, len(b)+32)
	out = append(out, []byte("window.__SLIDES_BUNDLE = ")...)
	out = append(out, b...)
	out = append(out, ';')
	return out
}

// rewriteAssetURLs turns absolute /assets/ references in rendered slide HTML
// into bundle-relative ones. assetURL() only ever emits /assets/… so matching
// the common URL delimiters covers src=, href=, and CSS url().
var assetURLReplacer = strings.NewReplacer(
	`"/assets/`, `"assets/`,
	`'/assets/`, `'assets/`,
	`(/assets/`, `(assets/`,
)

func rewriteAssetURLs(html string) string { return assetURLReplacer.Replace(html) }

// copyTree walks src and writes every regular file into the zip under prefix.
// Files named in rewrite get their absolute /static/ paths made relative.
func copyTree(zw *zip.Writer, src fs.FS, prefix string, rewrite, skip map[string]bool) error {
	return fs.WalkDir(src, ".", func(path string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if de.IsDir() || skip[path] {
			return nil
		}
		data, err := fs.ReadFile(src, path)
		if err != nil {
			return err
		}
		if rewrite != nil && rewrite[path] {
			data = bytes.ReplaceAll(data, []byte("/static/"), []byte("static/"))
		}
		return writeZip(zw, prefix+path, data)
	})
}

// storedExts are formats that are already compressed: Deflating them again
// burns CPU for a ~0% (sometimes negative) gain, so they go in uncompressed.
var storedExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".avif": true,
	".woff": true, ".woff2": true,
	".mp4": true, ".webm": true, ".mov": true, ".m4v": true, ".mp3": true, ".m4a": true,
	".ogg": true, ".opus": true, ".zip": true, ".gz": true, ".tgz": true, ".br": true,
	".zst": true, ".xz": true, ".7z": true, ".pdf": true,
}

func writeZip(zw *zip.Writer, name string, data []byte) error {
	method := zip.Deflate
	if storedExts[strings.ToLower(path.Ext(name))] {
		method = zip.Store
	}
	f, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method, Modified: time.Now()})
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return err
}

func orNull(r json.RawMessage) json.RawMessage {
	if len(r) == 0 {
		return json.RawMessage("null")
	}
	return r
}

func orEmptyArr(r json.RawMessage) json.RawMessage {
	if len(r) == 0 {
		return json.RawMessage("[]")
	}
	return r
}
