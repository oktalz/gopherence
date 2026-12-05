package pdf

// Manual verification for lazy renderer libraries in the editor and
// presenter. Needs two private servers:
//
//	GOPHERENCE_VERIFY_URL       deck with no mermaid/math/QR/chart: no library may load
//	GOPHERENCE_VERIFY_RICH_URL  deck with mermaid, QR and chart slides (a math slide is added)
//
//	go test ./export/pdf -run TestLazyLibsVerify -v

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestLazyLibsVerify(t *testing.T) {
	plain := environment.Getenv("VERIFY_URL")
	rich := os.Getenv("GOPHERENCE_VERIFY_RICH_URL")
	if plain == "" || rich == "" {
		t.Skip("GOPHERENCE_VERIFY_URL / GOPHERENCE_VERIFY_RICH_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	defer cancel()

	b, err := launchBrowser(ctx, "")
	if err != nil {
		t.Fatalf("launch chrome: %v", err)
	}
	defer b.Close()

	open := func(url string) (string, func(desc, expr string)) {
		targetID, sessionID, err := b.newPage(ctx)
		if err != nil {
			t.Fatalf("newPage: %v", err)
		}
		t.Cleanup(func() { b.closePage(targetID) })
		if _, err := b.cdp.call(ctx, sessionID, "Page.enable", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := b.cdp.call(ctx, sessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
			"source": `try { localStorage.setItem('slides.email', 'verify@example.com'); } catch {}
				window.__errs = []; window.addEventListener('error', e => window.__errs.push(String(e.message)));`,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := b.cdp.call(ctx, sessionID, "Page.navigate", map[string]any{"url": url}); err != nil {
			t.Fatal(err)
		}
		waitFor := func(desc, expr string) {
			t.Helper()
			deadline := time.Now().Add(40 * time.Second)
			for {
				v, err := cdpEval(ctx, b, sessionID, expr)
				if err == nil && v == "true" {
					return
				}
				if time.Now().After(deadline) {
					errs, _ := cdpEval(ctx, b, sessionID, `JSON.stringify(window.__errs)`)
					t.Fatalf("timeout waiting for %s (last=%q err=%v) page errors: %s", desc, v, err, errs)
				}
				time.Sleep(200 * time.Millisecond)
			}
		}
		return sessionID, waitFor
	}
	eval := func(sid, expr string) string {
		t.Helper()
		v, err := cdpEval(ctx, b, sid, expr)
		if err != nil {
			t.Fatalf("eval: %v", err)
		}
		return v
	}
	loaded := `JSON.stringify(['mermaid','katex','chart','qrcode'].filter(n => SlidesLibs.has(n)).concat(
		performance.getEntriesByType('resource').map(e => e.name).filter(n => /mermaid\.min|katex\.min|qrcode\.min|\/chart\.js/.test(n)).map(n => n.replace(/^.*\/static\//, ''))))`

	// --- Plain deck: editor + presenter load none of the heavy libraries.
	sid, waitFor := open(plain + "/editor")
	waitFor("plain editor boot", `(() => { try { return !!state.currentSlide && document.querySelectorAll('#rail-list .thumb').length >= 1; } catch { return false; } })()`)
	time.Sleep(1500 * time.Millisecond)
	if v := eval(sid, loaded); v != "[]" {
		t.Fatalf("plain deck editor loaded heavy libs: %s", v)
	}
	sid, waitFor = open(plain + "/presenter")
	waitFor("plain presenter boot", `!!document.querySelector('#scaler .slide-canvas')`)
	time.Sleep(1000 * time.Millisecond)
	if v := eval(sid, loaded); v != "[]" {
		t.Fatalf("plain deck presenter loaded heavy libs: %s", v)
	}
	t.Log("plain deck: no heavy libraries loaded in editor or presenter")

	// --- Rich deck: add a math slide (block + inline math).
	mathID := apiJSON(t, "POST", rich+"/api/slide", map[string]any{
		"title": "verify-math",
		"elements": []map[string]any{
			{
				"id": "m1", "type": "math",
				"position":  map[string]int{"x": 100, "y": 100},
				"size":      map[string]int{"w": 800, "h": 200},
				"transform": map[string]any{"scale": map[string]int{"x": 1, "y": 1}, "rotate": 0, "skew": map[string]int{"x": 0, "y": 0}},
				"align":     map[string]string{"h": "left", "v": "top"},
				"z":         1,
				"content":   map[string]any{"latex": `E = mc^2 + \rme`, "displayMode": true},
			},
			{
				"id": "t1", "type": "text",
				"position":  map[string]int{"x": 100, "y": 400},
				"size":      map[string]int{"w": 800, "h": 200},
				"transform": map[string]any{"scale": map[string]int{"x": 1, "y": 1}, "rotate": 0, "skew": map[string]int{"x": 0, "y": 0}},
				"align":     map[string]string{"h": "left", "v": "top"},
				"z":         2,
				"content":   map[string]any{"markdown": `inline $a^2 + b^2$ math`},
			},
		},
	})["id"].(string)

	sid, waitFor = open(rich + "/editor")
	waitFor("rich editor boot", `(() => { try { return !!state.currentSlide && document.querySelectorAll('#rail-list .thumb').length > 10; } catch { return false; } })()`)
	waitFor("all libs loaded", `['mermaid','katex','chart','qrcode'].every(n => SlidesLibs.has(n))`)
	// Rail thumbs re-decorated once the libraries landed.
	for _, c := range []struct{ desc, sel string }{
		{"thumb mermaid svg", `.thumb-frame .el-mermaid-render svg`},
		{"thumb qrcode svg", `.thumb-frame .el-qrcode-render svg`},
		{"thumb chart svg", `.thumb-frame .el-chart svg`},
		{"thumb math", `.thumb-frame .el-math-render .katex`},
		{"thumb inline math", `.thumb-frame .el-math-inline .katex`},
	} {
		waitFor(c.desc, fmt.Sprintf(`!!document.querySelector(%q)`, c.sel))
	}
	ids := map[string]string{}
	// Canvas: select a slide of each kind and check it rendered.
	slideWith := func(typ string) string {
		return fmt.Sprintf(`(() => { const t = [...document.querySelectorAll('#rail-list .thumb')].find(t => t.querySelector('.el-%s')); return t ? t.dataset.id : ''; })()`, typ)
	}
	for _, c := range []struct{ typ, sel string }{
		{"mermaid", `.el[data-type="mermaid"] svg, #canvas-scaler .el-mermaid-render svg`},
		{"qrcode", `#canvas-scaler .el-qrcode-render svg`},
		{"chart", `#canvas-scaler .el-chart-render svg`},
		{"math", `#canvas-scaler .el-math-render .katex`},
	} {
		id := strings.Trim(eval(sid, slideWith(c.typ)), `"`)
		ids[c.typ] = id
		if c.typ == "math" {
			id = mathID
		}
		if id == "" {
			t.Fatalf("no rail thumb with %s", c.typ)
		}
		eval(sid, fmt.Sprintf(`selectSlide(%q).then(() => true)`, id))
		waitFor("canvas "+c.typ, fmt.Sprintf(`!!document.querySelector(%q)`, c.sel))
	}
	waitFor("canvas inline math", `!!document.querySelector('#canvas-scaler .el-math-inline .katex')`)
	if v := eval(sid, `JSON.stringify(window.__errs)`); v != "[]" {
		t.Fatalf("editor page errors: %s", v)
	}
	t.Log("rich deck editor: libs lazy-loaded, thumbs + canvas rendered")

	// Presenter: a fresh page per slide, so each one starts with no libraries.
	// slideIDs (top-level in presenter.html) skips hidden slides, so index
	// through it rather than the deck order.
	presenterOn := func(id string) (string, func(desc, expr string)) {
		sid, waitFor := open(rich + "/presenter")
		waitFor("presenter boot", `(() => { try { return slideIDs.length > 0 && !!document.querySelector('#scaler .slide-canvas'); } catch { return false; } })()`)
		eval(sid, fmt.Sprintf(`(() => { cur = slideIDs.indexOf(%q); renderCurrent(); return cur; })()`, id))
		return sid, waitFor
	}
	sid, waitFor = presenterOn(mathID)
	waitFor("presenter math", `!!document.querySelector('#scaler .el-math-render .katex') && !!document.querySelector('#scaler .el-math-inline .katex')`)
	t.Log("presenter: math rendered (was never rendered before)")

	sid, waitFor = presenterOn(ids["mermaid"])
	waitFor("presenter mermaid", `!!document.querySelector('#scaler .el-mermaid-render svg')`)
	if v := eval(sid, `JSON.stringify(window.__errs)`); v != "[]" {
		t.Fatalf("presenter page errors: %s", v)
	}
	t.Log("presenter: mermaid rendered")
}
