package handlers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/oktalz/gopherence/export/pdf"
)

// parseSlideRange parses a 1-based slide-range spec ("2-5", "1,3,7-9", "2-",
// "-4") against a deck of n slides and returns the selected 1-based indices in
// spec order, deduped and clamped to [1,n]. An empty or fully-invalid spec
// returns nil, which callers treat as "all slides". Open-ended tokens default
// to 1 (no lower bound) or n (no upper bound); reversed ranges are normalised.
func parseSlideRange(spec string, n int) []int {
	spec = strings.TrimSpace(spec)
	if spec == "" || n <= 0 {
		return nil
	}
	seen := make(map[int]bool, n)
	var out []int
	add := func(i int) {
		if i >= 1 && i <= n && !seen[i] {
			seen[i] = true
			out = append(out, i)
		}
	}
	for tok := range strings.SplitSeq(spec, ",") {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if dash := strings.IndexByte(tok, '-'); dash >= 0 {
			lo, hi := 1, n
			if s := strings.TrimSpace(tok[:dash]); s != "" {
				v, err := strconv.Atoi(s)
				if err != nil {
					continue
				}
				lo = v
			}
			if s := strings.TrimSpace(tok[dash+1:]); s != "" {
				v, err := strconv.Atoi(s)
				if err != nil {
					continue
				}
				hi = v
			}
			if lo > hi {
				lo, hi = hi, lo
			}
			for i := lo; i <= hi; i++ {
				add(i)
			}
		} else {
			v, err := strconv.Atoi(tok)
			if err != nil {
				continue
			}
			add(v)
		}
	}
	return out
}

// exportTokenTTL bounds how long a minted export token stays valid. The window
// only has to cover one headless render, so keep it short.
const exportTokenTTL = 2 * time.Minute

// issueExportToken mints a loopback-only credential for the headless browser to
// load /print?for=pdf. Returned token is valid for exportTokenTTL.
func (d *deps) issueExportToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	v := hex.EncodeToString(b[:])
	d.exportMu.Lock()
	d.exportTokens[v] = time.Now().Add(exportTokenTTL)
	// Opportunistic GC of expired entries — the map never grows past a handful.
	now := time.Now()
	for k, exp := range d.exportTokens {
		if now.After(exp) {
			delete(d.exportTokens, k)
		}
	}
	d.exportMu.Unlock()
	return v
}

// consumeExportToken reports whether the request carries a valid export token
// AND originates from loopback. It is intentionally not single-use: the print
// page itself only navigates once, but keeping the token live for its TTL
// avoids fragility if the render is retried. Loopback is the real boundary.
func (d *deps) consumeExportToken(r *http.Request) bool {
	v := r.URL.Query().Get("export_token")
	if v == "" || !remoteIsLoopback(r) {
		return false
	}
	d.exportMu.Lock()
	defer d.exportMu.Unlock()
	exp, ok := d.exportTokens[v]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(d.exportTokens, v)
		return false
	}
	return true
}

// remoteIsLoopback reports whether the request's peer is a loopback address.
func remoteIsLoopback(r *http.Request) bool {
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// printGate guards /print. It first honours a valid loopback export token
// (so the PDF exporter's headless browser gets in regardless of viewer-auth),
// then falls back to the normal viewer page gate for human visitors.
func (d *deps) printGate(h http.HandlerFunc) http.HandlerFunc {
	gated := d.viewerPageGate(h)
	return func(w http.ResponseWriter, r *http.Request) {
		if d.consumeExportToken(r) {
			h.ServeHTTP(w, r)
			return
		}
		gated(w, r)
	}
}

// exportPDF renders the whole deck to a PDF by driving a headless browser over
// the server's own /print?for=pdf page (loopback), and streams the result.
// Editor-gated (it can trigger server-side terminal/dynamic-code rendering and
// exposes full deck content). The page is sized to the deck's aspect ratio, so
// the PDF keeps whatever ratio the deck was authored in — never paper-fitted.
//
// Two size-reduction variants share this endpoint. Chrome's Page.printToPDF
// embeds every raster asset losslessly at intrinsic resolution (it never
// downsamples or re-compresses), so image-heavy decks blow up; each variant
// attacks that differently:
//
//   - ?slim=1 keeps the vector pipeline (text stays selectable) but has the
//     headless browser tag every request with slimImagesHeader, so serveAsset
//     feeds it downscaled/recompressed images instead of the originals, and
//     skips the tagged-PDF structure tree. ?quality= (1–100, default 82) and
//     ?maxpx= (longest image side, default = the deck canvas's longest side)
//     tune the trade-off.
//   - ?compact=1 switches to the raster pipeline (exportPDFCompact): one JPEG
//     per page, smallest output, no selectable text.
func (d *deps) exportPDF(w http.ResponseWriter, r *http.Request) {
	if v := r.URL.Query().Get("compact"); v == "1" || v == "true" {
		d.exportPDFCompact(w, r)
		return
	}
	slim := r.URL.Query().Get("slim") == "1" || r.URL.Query().Get("slim") == "true"
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}

	// Bound concurrent renders — each forks a browser.
	select {
	case d.pdfSem <- struct{}{}:
		defer func() { <-d.pdfSem }()
	default:
		http.Error(w, "a PDF export is already running; try again in a moment", http.StatusServiceUnavailable)
		return
	}

	tok := d.issueExportToken()
	base := d.localAddr
	if base == "" {
		// Fall back to the port the request came in on.
		base = "127.0.0.1"
		if _, port, err := net.SplitHostPort(r.Host); err == nil && port != "" {
			base = "127.0.0.1:" + port
		}
	}
	pageURL := "http://" + base + "/print?for=pdf&export_token=" + tok
	// Optional page-range subset (e.g. "2-5", "1,3,7-9"). /print validates it;
	// an empty or bogus spec falls back to the whole deck there.
	if spec := strings.TrimSpace(r.URL.Query().Get("range")); spec != "" {
		pageURL += "&range=" + url.QueryEscape(spec)
	}

	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()

	opts := pdf.Options{URL: pageURL}
	filename := pdfFilename(deck.Title)
	if slim {
		// Longest canvas side is the natural resolution ceiling: a full-bleed
		// image at exactly canvas size matches what the viewer shows, and the
		// PDF page maps the canvas 1:1.
		maxPx := max(deck.Canvas.Width, deck.Canvas.Height)
		if n, err := strconv.Atoi(r.URL.Query().Get("maxpx")); err == nil {
			maxPx = n
		}
		maxPx = min(max(maxPx, 320), 8192)
		quality := defaultSlimQuality
		if q, err := strconv.Atoi(r.URL.Query().Get("quality")); err == nil {
			quality = min(max(q, 1), 100)
		}
		opts.ExtraHeaders = map[string]string{
			slimImagesHeader: fmt.Sprintf("maxpx=%d,q=%d", maxPx, quality),
		}
		opts.DisableTaggedPDF = true
		filename = deckSlug(deck.Title) + "-slim.pdf"
	}

	data, err := pdf.Generate(ctx, opts)
	if err != nil {
		if errors.Is(err, pdf.ErrChromeNotFound) {
			log.Printf("export pdf: %v", err)
			http.Error(w,
				"PDF export needs Chrome or Chromium installed on the server "+
					"(set SLIDES_CHROME to its path). Meanwhile, open /print and use the browser's Print → Save as PDF.",
				http.StatusServiceUnavailable)
			return
		}
		log.Printf("export pdf: %v", err)
		http.Error(w, "PDF export failed; see server logs", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
	_, _ = w.Write(data)
}

// compactJPEGQuality is the default JPEG quality for ?compact=1 exports. 80 is
// visually clean for slide content while staying a fraction of lossless size.
const compactJPEGQuality = 80

// exportPDFCompact renders each visible slide to a JPEG screenshot (same
// /print?for=png path and single-browser batch the PNG exporter uses) and
// assembles them into a raster PDF (pdf.RasterPDF). Output size is bounded and
// predictable — one JPEG per page at the capture resolution — at the cost of
// selectable text. Honours ?range=; ?quality= (1–100, default 80) tunes JPEG
// quality and ?scale= (0.25–2, default 1) multiplies the capture resolution
// relative to the canvas.
//
//revive:disable-next-line:function-length
func (d *deps) exportPDFCompact(w http.ResponseWriter, r *http.Request) {
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}

	// Visible slides in deck order — mirrors /print's own filtering so the
	// 1-based range maps to the same slides the print page numbers.
	visible := 0
	for _, id := range deck.Slides {
		sl, err := d.st.ReadSlide(id)
		if err != nil {
			log.Printf("export pdf compact: skip slide %s: %v", id, err)
			continue
		}
		if sl.HiddenInPrint() || sl.Excluded(deck.Vars) {
			continue
		}
		visible++
	}
	if visible == 0 {
		http.Error(w, "no visible slides to export", http.StatusBadRequest)
		return
	}

	sel := parseSlideRange(r.URL.Query().Get("range"), visible)
	if len(sel) == 0 {
		sel = make([]int, visible)
		for i := range sel {
			sel[i] = i + 1
		}
	}

	quality := compactJPEGQuality
	if q, err := strconv.Atoi(r.URL.Query().Get("quality")); err == nil {
		quality = min(max(q, 1), 100)
	}
	scale := 1.0
	if s, err := strconv.ParseFloat(r.URL.Query().Get("scale"), 64); err == nil {
		scale = math.Min(math.Max(s, 0.25), 2)
	}

	// Bound concurrent renders — shares the PDF/PNG semaphore so exports don't
	// pile browsers on top of each other.
	select {
	case d.pdfSem <- struct{}{}:
		defer func() { <-d.pdfSem }()
	default:
		http.Error(w, "an export is already running; try again in a moment", http.StatusServiceUnavailable)
		return
	}

	tok := d.issueExportToken()
	base := d.localAddr
	if base == "" {
		base = "127.0.0.1"
		if _, port, err := net.SplitHostPort(r.Host); err == nil && port != "" {
			base = "127.0.0.1:" + port
		}
	}

	capW := int(math.Round(float64(deck.Canvas.Width) * scale))
	capH := int(math.Round(float64(deck.Canvas.Height) * scale))

	// One browser drives all slides as concurrent page targets; budget scales
	// with queue depth, not raw slide count (same shape as exportPNG).
	waves := (len(sel) + pngExportConcurrency - 1) / pngExportConcurrency
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(30+15*waves)*time.Second)
	defer cancel()

	jobs := make([]pdf.ScreenshotJob, len(sel))
	for i, n := range sel {
		jobs[i] = pdf.ScreenshotJob{
			//revive:disable-next-line:unsecure-url-scheme // loopback request to this server
			URL:     fmt.Sprintf("http://%s/print?for=png&range=%d&export_token=%s", base, n, tok),
			Width:   capW,
			Height:  capH,
			Format:  "jpeg",
			Quality: quality,
		}
	}

	shots, err := pdf.CaptureBatch(ctx, "", jobs, pngExportConcurrency)
	if err != nil {
		if errors.Is(err, pdf.ErrChromeNotFound) {
			log.Printf("export pdf compact: %v", err)
			http.Error(w,
				"PDF export needs Chrome or Chromium installed on the server "+
					"(set SLIDES_CHROME to its path). Meanwhile, open /print and use the browser's Print → Save as PDF.",
				http.StatusServiceUnavailable)
			return
		}
		log.Printf("export pdf compact: %v", err)
		http.Error(w, "PDF export failed; see server logs", http.StatusInternalServerError)
		return
	}

	wIn, hIn := pdfPageInches(deck.Canvas.Width, deck.Canvas.Height)
	data, err := pdf.RasterPDF(shots, wIn*72, hIn*72, deck.Title)
	if err != nil {
		log.Printf("export pdf compact: assemble: %v", err)
		http.Error(w, "PDF export failed; see server logs", http.StatusInternalServerError)
		return
	}

	filename := deckSlug(deck.Title) + "-compact.pdf"
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

// pdfFilename derives a safe PDF download filename from the deck title.
func pdfFilename(title string) string { return deckSlug(title) + ".pdf" }

// deckSlug turns a deck title into a filesystem-safe base name (no extension),
// keeping alphanumerics and underscores, collapsing other runs to a single
// dash, and falling back to "gopherence" when nothing usable remains.
func deckSlug(title string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.TrimSpace(title) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
			prevDash = false
		case r == ' ' || r == '-':
			// Collapse runs of separators into a single dash.
			if !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	name := strings.Trim(b.String(), "-")
	if name == "" {
		name = "gopherence"
	}
	return name
}
