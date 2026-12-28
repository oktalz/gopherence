package pdf

// Manual verification harness for the shared mermaid renderer
// (ui/static/mermaid-render.js): a gantt element must lay out identically
// regardless of the browser viewport, and the print page (what the export
// captures) and the editor canvas must produce the same SVG as the viewer.
// Run against a live server whose deck has a gantt on the slide named by
// GOPHERENCE_VERIFY_SLIDE (1-based, default 5), e.g.:
//
//	GOPHERENCE_VERIFY_URL=http://localhost:8099 go test ./export/pdf -run TestGanttViewportIndependent -v
//
// Set GOPHERENCE_VERIFY_SHOTS to a directory to also save a PNG of each probed
// page there (gantt-<page>-<width>.png) for eyeballing.
//
// Skipped unless GOPHERENCE_VERIFY_URL is set. Not meant for CI.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

type ganttProbe struct {
	ViewBox     string  `json:"viewBox"`
	SvgW        float64 `json:"svgW"`
	SvgH        float64 `json:"svgH"`
	BoxW        float64 `json:"boxW"`
	BoxH        float64 `json:"boxH"`
	LabelH      float64 `json:"labelH"`
	Scale       float64 `json:"scale"`
	Viewport    float64 `json:"viewport"`
	TaskText    string  `json:"taskText"`
	SlideNumber string  `json:"slideNumber"`
}

// probeJS reads the first rendered gantt SVG under `root`: its viewBox, its
// on-screen size, the element box, one task label's on-screen glyph height,
// and the scaler's CSS scale (viewer only; 1 elsewhere).
const probeJS = `(() => {
  const svg = document.querySelector(':is(%s) .el-mermaid svg[aria-roledescription="gantt"]');
  if (!svg) return null;
  const vb = svg.getAttribute('viewBox') || '';
  const r = svg.getBoundingClientRect();
  const host = svg.closest('.el-mermaid');
  const hb = host.getBoundingClientRect();
  const label = svg.querySelector('text.taskText, text.taskTextOutsideRight, text.taskTextOutsideLeft');
  const lr = label ? label.getBoundingClientRect() : { height: 0 };
  let scale = 1;
  const sc = svg.closest('.scaler');
  if (sc) { const m = /scale\(([\d.]+)\)/.exec(sc.style.transform || ''); if (m) scale = parseFloat(m[1]); }
  return JSON.stringify({
    viewBox: vb, svgW: r.width, svgH: r.height, boxW: hb.width, boxH: hb.height,
    labelH: lr.height, scale, viewport: window.innerWidth,
    taskText: label ? label.textContent : '',
  });
})()`

func TestGanttViewportIndependent(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	slide := environment.Getenv("VERIFY_SLIDE")
	if slide == "" {
		slide = "5"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	b, err := launchBrowser(ctx, "")
	if err != nil {
		t.Fatalf("launch chrome: %v", err)
	}
	defer b.Close()

	// openAndProbe opens a fresh page at the given viewport, navigates, and
	// polls until a gantt SVG is rendered under rootSel (or times out).
	shots := environment.Getenv("VERIFY_SHOTS")
	openAndProbe := func(name, url string, w, h int, rootSel string, prep func(sessionID string)) ganttProbe {
		t.Helper()
		targetID, sessionID, err := b.newPage(ctx)
		if err != nil {
			t.Fatalf("newPage: %v", err)
		}
		defer b.closePage(targetID)
		if _, err := b.cdp.call(ctx, sessionID, "Page.enable", nil); err != nil {
			t.Fatalf("Page.enable: %v", err)
		}
		_, err = b.cdp.call(ctx, sessionID, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": w, "height": h, "deviceScaleFactor": 1, "mobile": false,
		})
		if err != nil {
			t.Fatalf("setDeviceMetricsOverride: %v", err)
		}
		// Editor boot in --no-admin mode blocks on an email prompt otherwise.
		_, err = b.cdp.call(ctx, sessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
			"source": `try { localStorage.setItem('slides.email', 'verify@example.com'); } catch {}`,
		})
		if err != nil {
			t.Fatalf("seed localStorage: %v", err)
		}
		if _, err := b.cdp.call(ctx, sessionID, "Page.navigate", map[string]any{"url": url}); err != nil {
			t.Fatalf("navigate %s: %v", url, err)
		}
		if prep != nil {
			prep(sessionID)
		}
		expr := fmt.Sprintf(probeJS, rootSel)
		deadline := time.Now().Add(40 * time.Second)
		var last string
		var lastErr error
		for time.Now().Before(deadline) {
			v, err := cdpEval(ctx, b, sessionID, expr)
			last, lastErr = v, err
			if err == nil && v != "" && v != "null" {
				var p ganttProbe
				if err := json.Unmarshal([]byte(v), &p); err != nil {
					t.Fatalf("decode probe %q: %v", v, err)
				}
				if p.ViewBox != "" && p.LabelH > 0 {
					if shots != "" {
						if png, err := b.screenshot(ctx, sessionID, "png", 0); err == nil {
							_ = os.WriteFile(filepath.Join(shots, fmt.Sprintf("gantt-%s-%d.png", name, w)), png, 0o644)
						} else {
							t.Logf("screenshot %s: %v", name, err)
						}
					}
					return p
				}
			}
			time.Sleep(250 * time.Millisecond)
		}
		diag, _ := cdpEval(ctx, b, sessionID, `(document.body && document.body.innerText || '').slice(0, 300)`)
		t.Fatalf("timeout waiting for gantt at %s (%dx%d) under %q: last=%q err=%v\nbody: %s", url, w, h, rootSel, last, lastErr, diag)
		return ganttProbe{}
	}

	waitFor := func(sessionID, desc, expr string) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			v, err := cdpEval(ctx, b, sessionID, expr)
			if err == nil && v == "true" {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timeout waiting for %s (last=%q err=%v)", desc, v, err)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}

	viewURL := base + "/view#" + slide
	small := openAndProbe("viewer", viewURL, 1280, 720, ".scaler", nil)
	large := openAndProbe("viewer", viewURL, 3840, 1600, ".scaler", nil)
	t.Logf("viewer 1280x720:  %+v", small)
	t.Logf("viewer 3840x1600: %+v", large)

	// 1. Layout must not depend on the viewport: same viewBox both times.
	if small.ViewBox != large.ViewBox {
		t.Errorf("gantt viewBox depends on viewport: %q (1280) vs %q (3840)", small.ViewBox, large.ViewBox)
	}
	// 2. On-screen size must scale exactly with the slide, not the screen. With
	// identical viewBoxes the SVG's rendered width is the exact measure of the
	// text scale (glyph bounding boxes are pixel-snapped, so they are not).
	if small.SvgW > 0 && small.Scale > 0 {
		wantRatio := large.Scale / small.Scale
		gotRatio := large.SvgW / small.SvgW
		if math.Abs(gotRatio-wantRatio) > 0.01*wantRatio {
			t.Errorf("svg width ratio %.3f, want slide scale ratio %.3f (px %.1f → %.1f)", gotRatio, wantRatio, small.SvgW, large.SvgW)
		}
	}
	// 3. The chart fills its element box (fit-to-box), within rounding.
	for _, p := range []ganttProbe{small, large} {
		if p.BoxW > 0 && p.BoxH > 0 {
			if math.Abs(p.SvgW-p.BoxW) > 4 || math.Abs(p.SvgH-p.BoxH) > 4 {
				t.Errorf("viewport %.0f: svg %.1fx%.1f does not fill box %.1fx%.1f", p.Viewport, p.SvgW, p.SvgH, p.BoxW, p.BoxH)
			}
		}
	}

	// 4. Print page (export input) must lay the gantt out the same way.
	printed := openAndProbe("print", base+"/print", 1920, 1080, ".page", nil)
	t.Logf("print: %+v", printed)
	if printed.ViewBox != small.ViewBox {
		t.Errorf("print gantt viewBox %q differs from viewer %q", printed.ViewBox, small.ViewBox)
	}

	// 5. Editor canvas: select the slide via its rail thumb, then probe.
	n, _ := strconv.Atoi(slide)
	editor := openAndProbe("editor", base+"/editor", 1600, 900, "#canvas-scaler", func(sessionID string) {
		waitFor(sessionID, "editor boot", `(() => { try { return !!(state.currentSlide && document.querySelectorAll('#rail-list .thumb').length >= 1); } catch { return false; } })()`)
		if _, err := cdpEval(ctx, b, sessionID, fmt.Sprintf(`(() => { const t = document.querySelectorAll('#rail-list .thumb')[%d]; if (!t) return false; t.querySelector('.thumb-frame').click(); return true; })()`, n-1)); err != nil {
			t.Fatalf("click thumb %d: %v", n, err)
		}
	})
	t.Logf("editor: %+v", editor)
	if editor.ViewBox != small.ViewBox {
		t.Errorf("editor canvas gantt viewBox %q differs from viewer %q", editor.ViewBox, small.ViewBox)
	}
}
