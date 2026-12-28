package pdf

// Per-target (per-slide) CDP driving: create a page, navigate, wait for the
// window.__printReady sentinel the /print page sets once async renderers
// (fonts, mermaid, KaTeX, charts, QR) settle, then capture a screenshot or PDF.
// Deterministic readiness replaces the old --virtual-time-budget guess.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"
)

// readyPollInterval is how often we poll window.__printReady between navigation
// and capture.
const readyPollInterval = 50 * time.Millisecond

// newPage opens a fresh about:blank target and attaches a flattened session to
// it. Returns the targetId (for closeTarget) and sessionId (for page calls).
//
// Each target gets its own window (newWindow). As tabs of one shared window,
// only the foreground tab is rendered normally: when several slides render
// concurrently (CaptureBatch), Page.captureScreenshot on the others could
// return a frame whose raster tiles were not painted yet — partly drawn or
// all-white PNGs, a few per bulk export. Separate windows render in parallel,
// which also makes the concurrent export actually faster.
func (b *browser) newPage(ctx context.Context) (targetID, sessionID string, err error) {
	res, err := b.cdp.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank", "newWindow": true})
	if err != nil {
		return "", "", err
	}
	var ct struct {
		TargetID string `json:"targetId"`
	}
	if err := json.Unmarshal(res, &ct); err != nil {
		return "", "", fmt.Errorf("pdf: createTarget result: %w", err)
	}

	res, err = b.cdp.call(ctx, "", "Target.attachToTarget", map[string]any{
		"targetId": ct.TargetID,
		"flatten":  true,
	})
	if err != nil {
		return ct.TargetID, "", err
	}
	var at struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(res, &at); err != nil {
		return ct.TargetID, "", fmt.Errorf("pdf: attachToTarget result: %w", err)
	}
	return ct.TargetID, at.SessionID, nil
}

// closePage best-effort closes a target. Errors are ignored — the browser Close
// reaps everything anyway.
func (b *browser) closePage(targetID string) {
	if targetID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = b.cdp.call(ctx, "", "Target.closeTarget", map[string]any{"targetId": targetID})
}

// setExtraHeaders attaches headers to every request the target makes
// (navigation and subresources). No-op for an empty map. Must run before
// navigation so the first document request already carries them.
func (b *browser) setExtraHeaders(ctx context.Context, sessionID string, headers map[string]string) error {
	if len(headers) == 0 {
		return nil
	}
	if _, err := b.cdp.call(ctx, sessionID, "Network.enable", nil); err != nil {
		return err
	}
	_, err := b.cdp.call(ctx, sessionID, "Network.setExtraHTTPHeaders", map[string]any{
		"headers": headers,
	})
	return err
}

// navigateAndWait enables the Page domain, navigates to url, and blocks until
// window.__printReady === true (or ctx expires). For screenshots, viewport is
// pinned via Emulation.setDeviceMetricsOverride so the PNG is exactly w×h.
func (b *browser) navigateAndWait(ctx context.Context, sessionID, url string, w, h int) error {
	if _, err := b.cdp.call(ctx, sessionID, "Page.enable", nil); err != nil {
		return err
	}
	if w > 0 && h > 0 {
		_, err := b.cdp.call(ctx, sessionID, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width":             w,
			"height":            h,
			"deviceScaleFactor": 1,
			"mobile":            false,
		})
		if err != nil {
			return err
		}
	}

	res, err := b.cdp.call(ctx, sessionID, "Page.navigate", map[string]any{"url": url})
	if err != nil {
		return err
	}
	var nav struct {
		ErrorText string `json:"errorText"`
	}
	_ = json.Unmarshal(res, &nav)
	if nav.ErrorText != "" {
		return fmt.Errorf("pdf: navigate %s: %s", url, nav.ErrorText)
	}

	return b.waitPrintReady(ctx, sessionID)
}

// waitPrintReady polls until window.__printReady is true. The sentinel is set
// by printReadyScript after fonts load + two animation frames.
func (b *browser) waitPrintReady(ctx context.Context, sessionID string) error {
	t := time.NewTicker(readyPollInterval)
	defer t.Stop()
	for {
		res, err := b.cdp.call(ctx, sessionID, "Runtime.evaluate", map[string]any{
			"expression":    "window.__printReady===true",
			"returnByValue": true,
		})
		if err != nil {
			return err
		}
		type remoteObject struct {
			Value bool `json:"value"`
		}
		var eval struct {
			Result remoteObject `json:"result"`
		}
		if err := json.Unmarshal(res, &eval); err != nil {
			return fmt.Errorf("pdf: evaluate result: %w", err)
		}
		if eval.Result.Value {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("pdf: page never became print-ready: %w", ctx.Err())
		case <-t.C:
		}
	}
}

// screenshot captures the current page at the pinned viewport size. format is
// "png" (default) or "jpeg"; quality applies to JPEG only (1–100, 0 → Chrome's
// default).
func (b *browser) screenshot(ctx context.Context, sessionID, format string, quality int) ([]byte, error) {
	params := map[string]any{"format": "png"}
	magic, kind := "\x89PNG\r\n\x1a\n", "PNG"
	if format == "jpeg" {
		params["format"] = "jpeg"
		if quality > 0 {
			params["quality"] = quality
		}
		magic, kind = "\xff\xd8\xff", "JPEG"
	}
	res, err := b.cdp.call(ctx, sessionID, "Page.captureScreenshot", params)
	if err != nil {
		return nil, err
	}
	return decodeCDPData(res, magic, kind)
}

// printPDF captures the current page as a PDF, honoring the page's own
// @page { size } CSS (preferCSSPageSize) so the output keeps the deck's ratio.
// disableTagged omits the accessibility structure tree (smaller file).
func (b *browser) printPDF(ctx context.Context, sessionID string, disableTagged bool) ([]byte, error) {
	res, err := b.cdp.call(ctx, sessionID, "Page.printToPDF", printPDFParams(disableTagged))
	if err != nil {
		return nil, err
	}
	return decodeCDPData(res, "%PDF-", "PDF")
}

// printPDFParams builds the Page.printToPDF arguments. Split out so tests can
// assert the tagged-PDF switch: when disableTagged is false the key is absent
// entirely, leaving Chrome's embedder default (accessible PDFs) in charge.
func printPDFParams(disableTagged bool) map[string]any {
	params := map[string]any{
		"printBackground":   true,
		"preferCSSPageSize": true,
	}
	if disableTagged {
		params["generateTaggedPDF"] = false
	}
	return params
}

// decodeCDPData pulls the base64 "data" field out of a capture result, decodes
// it, and verifies the expected magic prefix.
func decodeCDPData(res json.RawMessage, magic, kind string) ([]byte, error) {
	var out struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, fmt.Errorf("pdf: %s result: %w", kind, err)
	}
	data, err := base64.StdEncoding.DecodeString(out.Data)
	if err != nil {
		return nil, fmt.Errorf("pdf: %s base64: %w", kind, err)
	}
	if len(data) < len(magic) || string(data[:len(magic)]) != magic {
		return nil, fmt.Errorf("pdf: output is not a %s (got %d bytes)", kind, len(data))
	}
	return data, nil
}
