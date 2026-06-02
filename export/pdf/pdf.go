// Package pdf renders a URL to a PDF by driving a headless Chrome/Chromium
// over os/exec — no Go module dependency, matching the project's "no new
// runtime deps" stance. It is the engine behind GET /api/export/pdf: the
// handler points it at the server's own /print?for=pdf page on loopback and
// streams the bytes back.
//
// v1 uses Chrome's `--headless --print-to-pdf` CLI path. Page size is taken
// from the page's own `@page { size: … }` CSS (the /print?for=pdf page emits a
// box matching the deck's aspect ratio), so we don't set paper dimensions here.
// Async client renderers (mermaid/KaTeX/charts/QR) are given time to settle via
// `--virtual-time-budget`. A future v2 can swap this for CDP `Page.printToPDF`
// driven off the window.__printReady sentinel for deterministic timing.
package pdf

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// Options configures one Generate call.
type Options struct {
	// URL is the page to render. Required.
	URL string
	// ChromePath overrides binary discovery. Empty → Find().
	ChromePath string
	// VirtualTimeBudget caps how long Chrome lets the page's timers/promises
	// run before printing (advances a virtual clock, so it's not pure wall
	// time). Zero → defaultVirtualTimeBudget.
	VirtualTimeBudget time.Duration
}

const defaultVirtualTimeBudget = 12 * time.Second

// Generate renders opts.URL to PDF bytes. The supplied context bounds the whole
// operation; on cancellation or deadline the Chrome process is killed and the
// context error is returned. Returns ErrChromeNotFound (wrapped) when no
// browser is available so callers can degrade gracefully.
func Generate(ctx context.Context, opts Options) ([]byte, error) {
	if opts.URL == "" {
		return nil, fmt.Errorf("pdf: empty URL")
	}
	bin := opts.ChromePath
	if bin == "" {
		var err error
		if bin, err = Find(); err != nil {
			return nil, err
		}
	}
	budget := opts.VirtualTimeBudget
	if budget <= 0 {
		budget = defaultVirtualTimeBudget
	}

	// Chrome needs a writable profile and an output path. Use one throwaway
	// dir for both so cleanup is a single RemoveAll.
	work, err := os.MkdirTemp("", "slides-pdf-")
	if err != nil {
		return nil, fmt.Errorf("pdf: temp dir: %w", err)
	}
	defer os.RemoveAll(work)
	outPath := filepath.Join(work, "out.pdf")

	args := []string{
		"--headless=new",
		"--no-sandbox", // required when running as root / in containers; we render trusted local content
		"--disable-gpu",
		"--disable-dev-shm-usage",
		"--hide-scrollbars",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--user-data-dir=" + work,
		"--run-all-compositor-stages-before-draw",
		fmt.Sprintf("--virtual-time-budget=%d", budget.Milliseconds()),
		"--print-to-pdf=" + outPath,
		"--no-pdf-header-footer",
		opts.URL,
	}

	cmd := exec.CommandContext(ctx, bin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("pdf: render timed out/cancelled: %w", ctx.Err())
		}
		return nil, fmt.Errorf("pdf: chrome failed: %w; stderr: %s", err, trimErr(stderr.String()))
	}

	data, err := os.ReadFile(outPath)
	if err != nil {
		return nil, fmt.Errorf("pdf: chrome produced no output: %w; stderr: %s", err, trimErr(stderr.String()))
	}
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		return nil, fmt.Errorf("pdf: output is not a PDF (got %d bytes); stderr: %s", len(data), trimErr(stderr.String()))
	}
	return data, nil
}

// ScreenshotOptions configures one Screenshot call.
type ScreenshotOptions struct {
	// URL is the page to capture. Required.
	URL string
	// Width, Height are the headless window size in CSS pixels — the captured
	// PNG comes out at exactly these dimensions (device-scale-factor is pinned
	// to 1). Both required and positive.
	Width, Height int
	// ChromePath overrides binary discovery. Empty → Find().
	ChromePath string
	// VirtualTimeBudget caps async work before capture. Zero → default.
	VirtualTimeBudget time.Duration
}

// Screenshot renders opts.URL to a PNG at the given window size by driving a
// headless Chrome/Chromium, same engine and constraints as Generate. It is the
// engine behind GET /api/export/png: the handler points it at the server's own
// /print?for=png&range=N page on loopback, once per slide, and zips the
// results. Returns ErrChromeNotFound (wrapped) when no browser is available.
func Screenshot(ctx context.Context, opts ScreenshotOptions) ([]byte, error) {
	if opts.URL == "" {
		return nil, fmt.Errorf("pdf: empty URL")
	}
	if opts.Width <= 0 || opts.Height <= 0 {
		return nil, fmt.Errorf("pdf: screenshot needs a positive window size")
	}
	bin := opts.ChromePath
	if bin == "" {
		var err error
		if bin, err = Find(); err != nil {
			return nil, err
		}
	}
	budget := opts.VirtualTimeBudget
	if budget <= 0 {
		budget = defaultVirtualTimeBudget
	}

	work, err := os.MkdirTemp("", "slides-png-")
	if err != nil {
		return nil, fmt.Errorf("pdf: temp dir: %w", err)
	}
	defer os.RemoveAll(work)
	outPath := filepath.Join(work, "out.png")

	args := []string{
		"--headless=new",
		"--no-sandbox", // required when running as root / in containers; we render trusted local content
		"--disable-gpu",
		"--disable-dev-shm-usage",
		"--hide-scrollbars",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--user-data-dir=" + work,
		"--run-all-compositor-stages-before-draw",
		"--force-device-scale-factor=1", // keep PNG pixels == canvas pixels
		fmt.Sprintf("--window-size=%d,%d", opts.Width, opts.Height),
		fmt.Sprintf("--virtual-time-budget=%d", budget.Milliseconds()),
		"--screenshot=" + outPath,
		opts.URL,
	}

	cmd := exec.CommandContext(ctx, bin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("pdf: screenshot timed out/cancelled: %w", ctx.Err())
		}
		return nil, fmt.Errorf("pdf: chrome failed: %w; stderr: %s", err, trimErr(stderr.String()))
	}

	data, err := os.ReadFile(outPath)
	if err != nil {
		return nil, fmt.Errorf("pdf: chrome produced no screenshot: %w; stderr: %s", err, trimErr(stderr.String()))
	}
	if !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
		return nil, fmt.Errorf("pdf: output is not a PNG (got %d bytes); stderr: %s", len(data), trimErr(stderr.String()))
	}
	return data, nil
}

// trimErr keeps Chrome's stderr in error messages bounded — it can be chatty
// with GPU/font warnings that aren't the actual failure.
func trimErr(s string) string {
	const max = 2000
	if len(s) > max {
		return s[len(s)-max:]
	}
	return s
}
