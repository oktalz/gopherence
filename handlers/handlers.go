package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/oktalz/slides/model"
	"github.com/oktalz/slides/render"
	"github.com/oktalz/slides/store"
	"github.com/oktalz/slides/ui"
)

type deps struct {
	st *store.Store
}

func Register(mux *http.ServeMux, st *store.Store) {
	d := &deps{st: st}

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	})

	mux.HandleFunc("GET /{$}", d.serveViewer)
	mux.HandleFunc("GET /view", d.serveViewer)
	mux.HandleFunc("GET /print", d.servePrint)
	mux.HandleFunc("GET /editor", d.serveEditor)

	mux.HandleFunc("GET /assets/", d.serveAsset)
	mux.HandleFunc("GET /static/", ui.ServeStatic)

	mux.HandleFunc("GET /api/deck", d.getDeck)
	mux.HandleFunc("PUT /api/deck", d.putDeck)
	mux.HandleFunc("GET /api/slides", d.listSlides)
	mux.HandleFunc("POST /api/slide", d.createSlide)
	mux.HandleFunc("GET /api/slide", d.getSlide)
	mux.HandleFunc("PUT /api/slide", d.putSlide)
	mux.HandleFunc("DELETE /api/slide", d.deleteSlide)
	mux.HandleFunc("POST /api/slide/render", d.renderSlide)
	mux.HandleFunc("POST /api/slide/duplicate", d.duplicateSlide)
	mux.HandleFunc("POST /api/slide/move", d.moveSlide)
	mux.HandleFunc("POST /api/upload", d.upload)
	mux.HandleFunc("GET /api/assets", d.listAssets)
	mux.HandleFunc("DELETE /api/asset", d.deleteAsset)
	mux.HandleFunc("POST /api/asset/rename", d.renameAsset)
	mux.HandleFunc("GET /api/asset/refs", d.countAssetRefs)
	mux.HandleFunc("POST /api/asset/folder", d.createFolder)
	mux.HandleFunc("GET /api/file", d.readFile)
}

func (d *deps) serveEditor(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(ui.Editor)
}

func (d *deps) serveViewer(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(ui.Viewer)
}

func (d *deps) servePrint(w http.ResponseWriter, r *http.Request) {
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}

	paper := resolvePaper(r.URL.Query().Get("paper"), deck.Canvas)
	fit := strings.ToLower(r.URL.Query().Get("fit"))
	if fit != "contain" && fit != "cover" {
		// Default: contain when aspects differ (so nothing is cropped),
		// cover when they match (so identical-aspect prints are full-bleed
		// with no thin white border from float rounding).
		canvasAspect := float64(deck.Canvas.Width) / float64(deck.Canvas.Height)
		paperAspect := paper.WidthMM / paper.HeightMM
		if approxEq(canvasAspect, paperAspect, 0.02) {
			fit = "cover"
		} else {
			fit = "contain"
		}
	}
	scaleX := paper.WidthMM / mmFromPx(deck.Canvas.Width)
	scaleY := paper.HeightMM / mmFromPx(deck.Canvas.Height)
	var scale float64
	if fit == "cover" {
		// Fill paper; any overshoot on the longer axis is clipped by overflow:hidden.
		if scaleX > scaleY {
			scale = scaleX
		} else {
			scale = scaleY
		}
	} else {
		// Fit inside paper; any shortage is left as white margin (letterbox).
		if scaleX < scaleY {
			scale = scaleX
		} else {
			scale = scaleY
		}
	}
	// Centering offsets so cover-mode crops symmetrically and contain-mode
	// letterboxes symmetrically.
	scaledWmm := mmFromPx(deck.Canvas.Width) * scale
	scaledHmm := mmFromPx(deck.Canvas.Height) * scale
	offsetXmm := (paper.WidthMM - scaledWmm) / 2
	offsetYmm := (paper.HeightMM - scaledHmm) / 2

	var body strings.Builder
	total := len(deck.Slides)
	for i, id := range deck.Slides {
		sl, err := d.st.ReadSlide(id)
		if err != nil {
			log.Printf("print: skip slide %s: %v", id, err)
			continue
		}
		body.WriteString(`<section class="page">`)
		body.WriteString(`<div class="page-canvas">`)
		body.WriteString(render.Slide(deck, sl))
		body.WriteString(`</div>`)
		if deck.ShowSlideNumbers {
			fmt.Fprintf(&body, `<div class="page-num">%d / %d</div>`, i+1, total)
		}
		body.WriteString(`</section>`)
	}

	page := strings.ReplaceAll(string(ui.Print), "<!--SLIDES-->", body.String())
	page = strings.ReplaceAll(page, "<!--TITLE-->", htmlEscape(deck.Title))
	page = strings.ReplaceAll(page, "<!--CW-->", fmt.Sprintf("%d", deck.Canvas.Width))
	page = strings.ReplaceAll(page, "<!--CH-->", fmt.Sprintf("%d", deck.Canvas.Height))

	prismTheme := deck.Theme.CodeTheme
	if prismTheme == "" {
		prismTheme = "prism-tomorrow"
	}
	page = strings.ReplaceAll(page, "<!--PRISM_THEME-->", htmlEscape(prismTheme))

	page = strings.ReplaceAll(page, "<!--PAPER-W-->", trimFloat(paper.WidthMM))
	page = strings.ReplaceAll(page, "<!--PAPER-H-->", trimFloat(paper.HeightMM))
	page = strings.ReplaceAll(page, "<!--SCALE-->", trimFloat(scale))
	page = strings.ReplaceAll(page, "<!--OFFSET-X-->", trimFloat(offsetXmm))
	page = strings.ReplaceAll(page, "<!--OFFSET-Y-->", trimFloat(offsetYmm))
	page = strings.ReplaceAll(page, "<!--FIT-->", fit)
	page = strings.ReplaceAll(page, "<!--PAPER-LABEL-->", htmlEscape(paper.Label))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, page)
}

// paperSize is the printable area in mm.
type paperSize struct {
	WidthMM  float64
	HeightMM float64
	Label    string
}

// mmFromPx maps the 96-CSS-DPI px convention to mm so the canvas's aspect
// ratio is honored consistently in computations even though the canvas
// itself is rendered at 1920×1080 px.
func mmFromPx(px int) float64 { return float64(px) * 25.4 / 96.0 }

// approxEq reports whether |a-b| / max(|a|,|b|) ≤ tol — i.e. relative tolerance.
func approxEq(a, b, tol float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	m := a
	if b > m {
		m = b
	}
	if m == 0 {
		return d == 0
	}
	return d/m <= tol
}

// resolvePaper interprets the ?paper= query. Empty / "auto" picks a paper
// matching the canvas aspect ratio at a sensible default size.
func resolvePaper(spec string, canvas model.Canvas) paperSize {
	switch strings.ToLower(spec) {
	case "a4-landscape":
		return paperSize{WidthMM: 297, HeightMM: 210, Label: "A4 landscape"}
	case "a4-portrait":
		return paperSize{WidthMM: 210, HeightMM: 297, Label: "A4 portrait"}
	case "letter-landscape":
		return paperSize{WidthMM: 279.4, HeightMM: 215.9, Label: "Letter landscape"}
	case "letter-portrait":
		return paperSize{WidthMM: 215.9, HeightMM: 279.4, Label: "Letter portrait"}
	case "16x9-181x102":
		return paperSize{WidthMM: 181, HeightMM: 102, Label: "16:9 181×102 mm"}
	case "16x9-102x181":
		return paperSize{WidthMM: 102, HeightMM: 181, Label: "16:9 102×181 mm"}
	case "4x6":
		return paperSize{WidthMM: 152.4, HeightMM: 101.6, Label: "4×6 in"}
	case "":
	case "auto":
	default:
		// custom:WxH where W and H are mm.
		if strings.HasPrefix(spec, "custom:") {
			rest := strings.TrimPrefix(spec, "custom:")
			parts := strings.SplitN(strings.ToLower(rest), "x", 2)
			if len(parts) == 2 {
				w, errW := strconv.ParseFloat(parts[0], 64)
				h, errH := strconv.ParseFloat(parts[1], 64)
				if errW == nil && errH == nil && w > 5 && h > 5 && w < 2000 && h < 2000 {
					return paperSize{WidthMM: w, HeightMM: h, Label: fmt.Sprintf("Custom %g×%g mm", w, h)}
				}
			}
		}
	}
	// auto: match canvas aspect, fit within A4 landscape width.
	aspect := float64(canvas.Width) / float64(canvas.Height)
	if aspect <= 0 {
		aspect = 16.0 / 9.0
	}
	const defaultW = 297.0
	return paperSize{
		WidthMM:  defaultW,
		HeightMM: defaultW / aspect,
		Label:    fmt.Sprintf("Auto (%g×%g mm)", defaultW, round1(defaultW/aspect)),
	}
}

func round1(v float64) float64 { return float64(int(v*10+0.5)) / 10 }

func trimFloat(v float64) string {
	s := fmt.Sprintf("%.4f", v)
	// strip trailing zeros after the decimal point, then a trailing dot.
	for strings.Contains(s, ".") && (strings.HasSuffix(s, "0") || strings.HasSuffix(s, ".")) {
		s = s[:len(s)-1]
	}
	return s
}

func (d *deps) serveAsset(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/assets/")
	if rel == "" || strings.Contains(rel, "..") {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, filepath.Join(d.st.AssetsDir(), rel))
}

func (d *deps) getDeck(w http.ResponseWriter, _ *http.Request) {
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, deck)
}

func (d *deps) putDeck(w http.ResponseWriter, r *http.Request) {
	var deck model.Deck
	if err := json.NewDecoder(r.Body).Decode(&deck); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if err := d.st.WriteDeck(deck); err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, deck)
}

func (d *deps) listSlides(w http.ResponseWriter, _ *http.Request) {
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	type summary struct {
		ID    string `json:"id"`
		Title string `json:"title,omitempty"`
	}
	out := make([]summary, 0, len(deck.Slides))
	for _, id := range deck.Slides {
		sl, err := d.st.ReadSlide(id)
		if err != nil {
			out = append(out, summary{ID: id})
			continue
		}
		out = append(out, summary{ID: sl.ID, Title: sl.Title})
	}
	writeJSON(w, out)
}

func (d *deps) createSlide(w http.ResponseWriter, r *http.Request) {
	var sl model.Slide
	if r.ContentLength > 0 {
		_ = json.NewDecoder(r.Body).Decode(&sl)
	}
	sl.ID = store.NewID()
	if sl.Elements == nil {
		sl.Elements = []model.Element{}
	}
	if err := d.st.WriteSlide(sl); err != nil {
		httpErr(w, err)
		return
	}
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	deck.Slides = append(deck.Slides, sl.ID)
	if err := d.st.WriteDeck(deck); err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, sl)
}

func (d *deps) getSlide(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	sl, err := d.st.ReadSlide(id)
	if err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, sl)
}

func (d *deps) putSlide(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	var sl model.Slide
	if err := json.NewDecoder(r.Body).Decode(&sl); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	sl.ID = id
	if err := d.st.WriteSlide(sl); err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, sl)
}

func (d *deps) deleteSlide(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if err := d.st.DeleteSlide(id); err != nil {
		httpErr(w, err)
		return
	}
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	out := deck.Slides[:0]
	for _, sid := range deck.Slides {
		if sid != id {
			out = append(out, sid)
		}
	}
	deck.Slides = out
	if err := d.st.WriteDeck(deck); err != nil {
		httpErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (d *deps) duplicateSlide(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	src, err := d.st.ReadSlide(id)
	if err != nil {
		httpErr(w, err)
		return
	}
	src.ID = store.NewID()
	if src.Title != "" {
		src.Title = src.Title + " (copy)"
	}
	if err := d.st.WriteSlide(src); err != nil {
		httpErr(w, err)
		return
	}
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	idx := -1
	for i, sid := range deck.Slides {
		if sid == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		deck.Slides = append(deck.Slides, src.ID)
	} else {
		deck.Slides = append(deck.Slides[:idx+1], append([]string{src.ID}, deck.Slides[idx+1:]...)...)
	}
	if err := d.st.WriteDeck(deck); err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, src)
}

func (d *deps) moveSlide(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
		To int    `json:"to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	from := -1
	for i, sid := range deck.Slides {
		if sid == req.ID {
			from = i
			break
		}
	}
	if from < 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	to := req.To
	if to < 0 {
		to = 0
	}
	if to >= len(deck.Slides) {
		to = len(deck.Slides) - 1
	}
	out := append(deck.Slides[:from], deck.Slides[from+1:]...)
	out = append(out[:to], append([]string{req.ID}, out[to:]...)...)
	deck.Slides = out
	if err := d.st.WriteDeck(deck); err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, deck)
}

func (d *deps) upload(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(64 << 20); err != nil {
		http.Error(w, "bad multipart: "+err.Error(), http.StatusBadRequest)
		return
	}
	f, fh, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "missing file field", http.StatusBadRequest)
		return
	}
	defer f.Close()

	name := safeAssetName(fh.Filename)
	if name == "" {
		http.Error(w, "invalid filename", http.StatusBadRequest)
		return
	}
	targetPath := r.FormValue("path")
	if targetPath != "" {
		cleanPath := safeAssetName(targetPath + "/" + name)
		if cleanPath != "" {
			name = cleanPath
		}
	}
	dst := filepath.Join(d.st.AssetsDir(), name)
	// avoid clobbering: append -1, -2, ... if needed
	dst, name = uniquePath(d.st.AssetsDir(), name)

	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		httpErr(w, err)
		return
	}

	out, err := os.Create(dst)
	if err != nil {
		httpErr(w, err)
		return
	}
	defer out.Close()
	if _, err := io.Copy(out, f); err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, map[string]string{"path": "assets/" + name, "name": name})
}

func (d *deps) listAssets(w http.ResponseWriter, _ *http.Request) {
	type asset struct {
		Name    string `json:"name"`
		Path    string `json:"path"`
		Size    int64  `json:"size"`
		IsImage bool   `json:"isImage"`
		ModTime int64  `json:"modTime"`
	}
	var out []asset

	baseDir := d.st.AssetsDir()
	err := filepath.WalkDir(baseDir, func(path string, e os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if path == baseDir {
			return nil
		}

		rel, err := filepath.Rel(baseDir, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if e.IsDir() {
			rel = rel + "/"
		}

		info, err := e.Info()
		if err != nil {
			return nil
		}

		out = append(out, asset{
			Name:    rel,
			Path:    "assets/" + rel,
			Size:    info.Size(),
			IsImage: isImageExt(e.Name()),
			ModTime: info.ModTime().Unix(),
		})
		return nil
	})

	if err != nil && !os.IsNotExist(err) {
		httpErr(w, err)
		return
	}

	// newest first
	sort.Slice(out, func(i, j int) bool { return out[i].ModTime > out[j].ModTime })
	writeJSON(w, out)
}

func (d *deps) renameAsset(w http.ResponseWriter, r *http.Request) {
	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	from := safeAssetName(req.From)
	to := safeAssetName(req.To)
	if from == "" || from != req.From {
		http.Error(w, "invalid from name", http.StatusBadRequest)
		return
	}
	if to == "" || to != req.To {
		http.Error(w, "invalid to name", http.StatusBadRequest)
		return
	}
	if from == to {
		writeJSON(w, map[string]any{"name": to, "path": "assets/" + to, "updatedSlides": 0})
		return
	}
	src := filepath.Join(d.st.AssetsDir(), from)
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	} else if err != nil {
		httpErr(w, err)
		return
	}
	dst := filepath.Join(d.st.AssetsDir(), to)
	if _, err := os.Stat(dst); err == nil {
		http.Error(w, "destination exists", http.StatusConflict)
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		httpErr(w, err)
		return
	}

	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		httpErr(w, err)
		return
	}

	if err := os.Rename(src, dst); err != nil {
		httpErr(w, err)
		return
	}

	updated, err := d.st.RewriteAssetRefs(from, to)
	if err != nil {
		// File was renamed but reference rewrite failed — surface the error,
		// the user can manually fix or rename back.
		log.Printf("rename: file moved but rewrite failed: %v", err)
		http.Error(w, "renamed but reference rewrite failed: "+err.Error(),
			http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{
		"name":          to,
		"path":          "assets/" + to,
		"updatedSlides": updated,
	})
}

func (d *deps) deleteAsset(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	clean := safeAssetName(name)
	if clean == "" || clean != name {
		http.Error(w, "invalid name", http.StatusBadRequest)
		return
	}
	full := filepath.Join(d.st.AssetsDir(), clean)
	if err := os.Remove(full); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		httpErr(w, err)
		return
	}
	// Clear any slide references so dangling links don't render as broken images.
	updated, err := d.st.RewriteAssetRefs(clean, "")
	if err != nil {
		log.Printf("delete asset %s: file removed but reference cleanup failed: %v", clean, err)
		http.Error(w, "asset removed but reference cleanup failed: "+err.Error(),
			http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"name": clean, "updatedSlides": updated})
}

// countAssetRefs powers the optional "preview impact before deleting" flow.
func (d *deps) readFile(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	// Basic security to avoid obvious absolute paths or deep escapes if we wanted to enforce it,
	// but the `slides` server is a local developer tool, so we allow reading relative to CWD.
	cleanPath := filepath.Clean(filepath.ToSlash(path))
	if strings.HasPrefix(cleanPath, "../") || cleanPath == ".." || filepath.IsAbs(cleanPath) {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}

	fullPath := filepath.Join(d.st.Root(), cleanPath)
	b, err := os.ReadFile(fullPath)
	if err != nil {
		http.Error(w, "failed to read file: "+err.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(b)
}

func (d *deps) createFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}

	clean := safeAssetName(req.Name)
	if clean == "" {
		http.Error(w, "invalid folder name", http.StatusBadRequest)
		return
	}

	dst := filepath.Join(d.st.AssetsDir(), clean)
	if err := os.MkdirAll(dst, 0755); err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, map[string]string{"name": clean, "path": "assets/" + clean})
}

func (d *deps) countAssetRefs(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	clean := safeAssetName(name)
	if clean == "" || clean != name {
		http.Error(w, "invalid name", http.StatusBadRequest)
		return
	}
	n, err := d.st.CountAssetRefs(clean)
	if err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"name": clean, "refs": n})
}

func isImageExt(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".avif", ".bmp":
		return true
	}
	return false
}

func safeAssetName(in string) string {
	in = filepath.ToSlash(filepath.Clean(in))
	if in == "" || in == "." || in == ".." || strings.HasPrefix(in, "../") || strings.HasPrefix(in, "/") {
		return ""
	}
	var b strings.Builder
	for _, r := range in {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '.' || r == '-' || r == '_' || r == '/':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	s := b.String()
	if s == "" || strings.HasPrefix(s, ".") {
		return ""
	}
	for _, part := range strings.Split(s, "/") {
		if part == ".." || part == "." || part == "" {
			return ""
		}
	}
	return s
}

func uniquePath(dir, name string) (string, string) {
	full := filepath.Join(dir, name)
	if _, err := os.Stat(full); errors.Is(err, os.ErrNotExist) {
		return full, name
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d%s", stem, i, ext)
		full = filepath.Join(dir, cand)
		if _, err := os.Stat(full); errors.Is(err, os.ErrNotExist) {
			return full, cand
		}
	}
	return full, name
}

func (d *deps) renderSlide(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	sl, err := d.st.ReadSlide(id)
	if err != nil {
		httpErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, render.Slide(deck, sl))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func httpErr(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	log.Printf("err: %v", err)
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}
