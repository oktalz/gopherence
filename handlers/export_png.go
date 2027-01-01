package handlers

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/oktalz/gopherence/export/pdf"
)

// pngExportConcurrency caps how many slides render at once inside the single
// headless Chrome a PNG export launches (each is its own page target, hence its
// own renderer process — the real resource bound). Capturing slides
// one-at-a-time makes a big deck feel hung; rendering a few concurrently turns
// the wall time into roughly ceil(N/pngExportConcurrency) renders while keeping
// peak memory and CPU bounded. Kept modest because PDF/PNG exports share pdfSem.
const pngExportConcurrency = 4

// exportPNG renders each visible slide to a PNG. Multiple slides stream as a
// .zip; a single selected slide streams as a bare .png (same filename it would
// have had inside the zip). Like exportPDF it drives headless Chrome over the
// server's own /print page on loopback — here in for=png mode, one request per
// slide (range=N) with the window sized to the canvas. A single browser renders
// the slides as concurrent page targets (see pdf.CaptureBatch /
// pngExportConcurrency) so a big deck doesn't pay a browser launch per slide.
// Editor-gated for the same reasons as exportPDF (full deck content +
// server-side dynamic rendering). Honours an optional ?range= spec so a subset
// can be exported.
//
//revive:disable-next-line:function-length
func (d *deps) exportPNG(w http.ResponseWriter, r *http.Request) {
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
			log.Printf("export png: skip slide %s: %v", id, err)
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

	// Bound concurrent renders — this forks a browser per slide. Share the PDF
	// semaphore so PDF and PNG exports don't pile browsers on top of each other.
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

	cw, ch := deck.Canvas.Width, deck.Canvas.Height

	// Render every PNG up front (before touching the response) so an early
	// failure becomes a clean HTTP error rather than a half-written zip with a
	// misleading 200. One browser drives all slides as concurrent page targets
	// (see pdf.CaptureBatch), so the budget scales with the queue depth, not the
	// raw slide count.
	waves := (len(sel) + pngExportConcurrency - 1) / pngExportConcurrency
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(30+15*waves)*time.Second)
	defer cancel()

	pad := len(strconv.Itoa(visible)) // zero-pad width so filenames sort right
	names := make([]string, len(sel))
	jobs := make([]pdf.ScreenshotJob, len(sel))
	for i, n := range sel {
		jobs[i] = pdf.ScreenshotJob{
			//revive:disable-next-line:unsecure-url-scheme // loopback request to this server
			URL:    fmt.Sprintf("http://%s/print?for=png&range=%d&export_token=%s", base, n, tok),
			Width:  cw,
			Height: ch,
		}
		names[i] = fmt.Sprintf("%s-%0*d.png", deckSlug(deck.Title), pad, n)
	}

	shots, err := pdf.CaptureBatch(ctx, "", jobs, pngExportConcurrency)
	if err != nil {
		if errors.Is(err, pdf.ErrChromeNotFound) {
			log.Printf("export png: %v", err)
			http.Error(w,
				"PNG export needs Chrome or Chromium installed on the server "+
					"(set SLIDES_CHROME to its path).",
				http.StatusServiceUnavailable)
			return
		}
		log.Printf("export png: %v", err)
		http.Error(w, "PNG export failed; see server logs", http.StatusInternalServerError)
		return
	}

	// A single slide downloads as a bare .png (not a one-file zip), keeping the
	// exact filename it would have had inside the zip.
	if len(shots) == 1 {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, names[0]))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Length", strconv.Itoa(len(shots[0])))
		if _, err := w.Write(shots[0]); err != nil {
			log.Printf("export png: write single: %v", err)
		}
		return
	}

	filename := deckSlug(deck.Title) + "-png.zip"
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, filename))
	w.Header().Set("Cache-Control", "no-store")

	zw := zip.NewWriter(w)
	for i := range shots {
		// PNGs are already compressed: Store, don't re-Deflate.
		fw, err := zw.CreateHeader(&zip.FileHeader{Name: names[i], Method: zip.Store, Modified: time.Now()})
		if err != nil {
			log.Printf("export png: zip create %s: %v", names[i], err)
			break
		}
		if _, err := fw.Write(shots[i]); err != nil {
			log.Printf("export png: zip write %s: %v", names[i], err)
			break
		}
	}
	if err := zw.Close(); err != nil {
		// Headers/body are likely already sent; a truncated zip is the worst
		// case, which the client detects as corrupt.
		log.Printf("export png: zip close: %v", err)
	}
}
