// Package pdf renders the server's own /print page to PDF or PNG by driving a
// headless Chrome/Chromium over the DevTools Protocol (CDP) — no Go module
// dependency, matching the project's "no new runtime deps" stance (the
// WebSocket and CDP clients are hand-rolled in this package; see wscodec.go,
// wsconn.go, cdp.go).
//
// One Chrome process is launched per export run and drives every slide as a
// separate page target over a single connection — so a deck export starts the
// browser once instead of forking it per slide, and Chrome's font/JS caches
// (mermaid/KaTeX/Prism) warm up across slides. Capture timing is deterministic:
// each page sets window.__printReady once its async renderers settle (see
// handlers.printReadyScript) and we poll for that before capturing, replacing
// the old --virtual-time-budget guess.
package pdf

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// defaultPerPageTimeout bounds a single slide's navigate+render+capture so one
// wedged page (e.g. __printReady never flips) fails just that slide rather than
// hanging the whole run until the outer deadline.
const defaultPerPageTimeout = 45 * time.Second

// withPerPageTimeout derives a context bounded by defaultPerPageTimeout, but
// never extends the parent — if the parent's deadline is sooner, it wins.
func withPerPageTimeout(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, defaultPerPageTimeout)
}

// defaultBatchConcurrency caps how many page targets render at once inside the
// single browser. Each target is still its own renderer process, so this is the
// real resource bound (it replaces the old per-browser worker pool).
const defaultBatchConcurrency = 4

// Options configures a Generate (PDF) call.
type Options struct {
	// URL is the page to render. Required.
	URL string
	// ChromePath overrides binary discovery. Empty → Find().
	ChromePath string
	// ExtraHeaders is attached to every request the page makes (navigation and
	// all subresources) via Network.setExtraHTTPHeaders. The slim export uses
	// this to tell the server's own /assets handler to serve recompressed
	// images without touching any asset URL in the rendered HTML.
	ExtraHeaders map[string]string
	// DisableTaggedPDF turns off Chrome's tagged (accessible) PDF output —
	// headless emits the accessibility structure tree by default, which is
	// pure size overhead when a small file is the goal. Leave false to keep
	// the embedder default (accessible PDFs).
	DisableTaggedPDF bool
}

// ScreenshotOptions / ScreenshotJob configure PNG capture.
type ScreenshotOptions struct {
	URL           string
	Width, Height int
	ChromePath    string
}

// ScreenshotJob is one slide to capture in a batch.
type ScreenshotJob struct {
	URL           string
	Width, Height int
	// Format selects the capture encoding: "png" (default) or "jpeg".
	Format string
	// Quality is the JPEG quality 1–100 (ignored for PNG; 0 → Chrome default).
	Quality int
}

// Generate renders opts.URL to PDF bytes. The supplied context bounds the whole
// operation; on cancellation/deadline Chrome is killed and the context error is
// returned. Returns ErrChromeNotFound (wrapped) when no browser is available.
func Generate(ctx context.Context, opts Options) ([]byte, error) {
	if opts.URL == "" {
		return nil, fmt.Errorf("pdf: empty URL")
	}
	b, err := launchBrowser(ctx, opts.ChromePath)
	if err != nil {
		return nil, err
	}
	defer b.Close()

	pageCtx, cancel := withPerPageTimeout(ctx)
	defer cancel()

	targetID, sessionID, err := b.newPage(pageCtx)
	if err != nil {
		return nil, err
	}
	defer b.closePage(targetID)

	if err := b.setExtraHeaders(pageCtx, sessionID, opts.ExtraHeaders); err != nil {
		return nil, err
	}
	if err := b.navigateAndWait(pageCtx, sessionID, opts.URL, 0, 0); err != nil {
		return nil, err
	}
	return b.printPDF(pageCtx, sessionID, opts.DisableTaggedPDF)
}

// Screenshot renders one URL to a PNG. Thin wrapper over CaptureBatch.
func Screenshot(ctx context.Context, opts ScreenshotOptions) ([]byte, error) {
	shots, err := CaptureBatch(ctx, opts.ChromePath,
		[]ScreenshotJob{{URL: opts.URL, Width: opts.Width, Height: opts.Height}}, 1)
	if err != nil {
		return nil, err
	}
	return shots[0], nil
}

// CaptureBatch launches one browser and captures every job as a PNG, up to
// maxConcurrent targets in flight at once. Results are returned in job order.
// The first failure cancels the run and is returned (fail-fast). chromePath ==
// "" → Find(); maxConcurrent <= 0 → defaultBatchConcurrency.
func CaptureBatch(ctx context.Context, chromePath string, jobs []ScreenshotJob, maxConcurrent int) ([][]byte, error) {
	if len(jobs) == 0 {
		return nil, nil
	}
	for _, j := range jobs {
		if j.URL == "" {
			return nil, fmt.Errorf("pdf: empty URL in batch")
		}
		if j.Width <= 0 || j.Height <= 0 {
			return nil, fmt.Errorf("pdf: screenshot needs a positive window size")
		}
	}
	if maxConcurrent <= 0 {
		maxConcurrent = defaultBatchConcurrency
	}

	b, err := launchBrowser(ctx, chromePath)
	if err != nil {
		return nil, err
	}
	defer b.Close()

	// Run jobs concurrently; first error cancels the rest.
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	out := make([][]byte, len(jobs))
	sem := make(chan struct{}, maxConcurrent)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error

	fail := func(e error) {
		mu.Lock()
		if firstErr == nil {
			firstErr = e
			cancel()
		}
		mu.Unlock()
	}

	for i := range jobs {
		select {
		case sem <- struct{}{}:
		case <-runCtx.Done():
		}
		mu.Lock()
		stop := firstErr != nil
		mu.Unlock()
		if stop {
			break
		}

		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			data, err := b.capturePNG(runCtx, jobs[i])
			if err != nil {
				fail(fmt.Errorf("slide %d: %w", i+1, err))
				return
			}
			out[i] = data
		}(i)
	}
	wg.Wait()

	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// capturePNG drives one slide: open a target, navigate, wait for readiness,
// screenshot, close the target. Bounded by a per-page timeout.
func (b *browser) capturePNG(ctx context.Context, job ScreenshotJob) ([]byte, error) {
	pageCtx, cancel := withPerPageTimeout(ctx)
	defer cancel()

	targetID, sessionID, err := b.newPage(pageCtx)
	if err != nil {
		return nil, err
	}
	defer b.closePage(targetID)

	if err := b.navigateAndWait(pageCtx, sessionID, job.URL, job.Width, job.Height); err != nil {
		return nil, err
	}
	return b.screenshot(pageCtx, sessionID, job.Format, job.Quality)
}
