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
	"sync"
	"time"

	"github.com/oktalz/slides/export/pdf"
)

// pngWorkers caps how many headless browsers a single PNG export forks at once.
// Each screenshot is its own short-lived Chrome process (~1.4s of mostly
// startup), so capturing slides one-at-a-time makes a big deck feel hung
// (e.g. ~47s for 34 slides). A small pool turns that into roughly
// ceil(N/pngWorkers) screenshots of wall time while keeping peak memory and CPU
// bounded. Kept modest because PDF/PNG exports already share pdfSem.
const pngWorkers = 4

// exportPNG renders each visible slide to a PNG. Multiple slides stream as a
// .zip; a single selected slide streams as a bare .png (same filename it would
// have had inside the zip). Like exportPDF it drives headless Chrome over the
// server's own /print page on loopback — here in for=png mode, one request per
// slide (range=N) with the window sized to the canvas. Slides are captured
// concurrently across a small pool of browsers (see pngWorkers) so a big deck
// doesn't take a browser-launch per slide of wall time. Editor-gated for the
// same reasons as exportPDF (full deck content + server-side dynamic
// rendering). Honours an optional ?range= spec so a subset can be exported.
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
		if sl.Hidden {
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
	// misleading 200. Budget scales with the depth of the worker queue, not the
	// raw slide count, since pngWorkers run in parallel.
	waves := (len(sel) + pngWorkers - 1) / pngWorkers
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(30+15*waves)*time.Second)
	defer cancel()

	// Fan out across a small pool of headless browsers. Results are written to
	// fixed slots so the zip stays in slide order regardless of finish order.
	shots := make([][]byte, len(sel))
	pad := len(strconv.Itoa(visible)) // zero-pad width so filenames sort right
	names := make([]string, len(sel))

	workers := pngWorkers
	if workers > len(sel) {
		workers = len(sel)
	}
	jobs := make(chan int)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	fail := func(e error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = e
			cancel() // stop the other workers promptly
		}
		mu.Unlock()
	}
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				n := sel[idx]
				pageURL := fmt.Sprintf("http://%s/print?for=png&range=%d&export_token=%s", base, n, tok)
				data, err := pdf.Screenshot(ctx, pdf.ScreenshotOptions{URL: pageURL, Width: cw, Height: ch})
				if err != nil {
					fail(fmt.Errorf("slide %d: %w", n, err))
					return
				}
				shots[idx] = data
				names[idx] = fmt.Sprintf("%s-%0*d.png", deckSlug(deck.Title), pad, n)
			}
		}()
	}
	for i := range sel {
		select {
		case jobs <- i:
		case <-ctx.Done(): // a worker failed; stop feeding
		}
	}
	close(jobs)
	wg.Wait()

	if firstErr != nil {
		if errors.Is(firstErr, pdf.ErrChromeNotFound) {
			log.Printf("export png: %v", firstErr)
			http.Error(w,
				"PNG export needs Chrome or Chromium installed on the server "+
					"(set SLIDES_CHROME to its path).",
				http.StatusServiceUnavailable)
			return
		}
		log.Printf("export png: %v", firstErr)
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
		fw, err := zw.Create(names[i])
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
