package pdf

// Manual verification for the keystroke path: typing into an inspector
// textarea must coalesce canvas rebuilds onto one rAF instead of a
// synchronous full rebuild per input event, and the typed text must still
// reach the canvas. Also checks /static/ answers revalidation with a 304.
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestKeystrokeVerify -v

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestKeystrokeVerify(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// /static/ ETag round trip.
	resp, err := http.Get(base + "/static/editor.js")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	etag := resp.Header.Get("ETag")
	req, _ := http.NewRequest("GET", base+"/static/editor.js", nil)
	req.Header.Set("If-None-Match", etag)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if etag == "" || resp.StatusCode != http.StatusNotModified {
		t.Fatalf("static revalidation: etag %q, status %d", etag, resp.StatusCode)
	}

	b, err := launchBrowser(ctx, "")
	if err != nil {
		t.Fatalf("launch chrome: %v", err)
	}
	defer b.Close()
	targetID, sessionID, err := b.newPage(ctx)
	if err != nil {
		t.Fatalf("newPage: %v", err)
	}
	defer b.closePage(targetID)
	if _, err := b.cdp.call(ctx, sessionID, "Page.enable", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := b.cdp.call(ctx, sessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": `try { localStorage.setItem('slides.email', 'verify@example.com'); } catch {}`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.cdp.call(ctx, sessionID, "Page.navigate", map[string]any{"url": base + "/editor"}); err != nil {
		t.Fatal(err)
	}
	waitFor := func(desc, expr string) {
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
	waitFor("editor boot", `(() => { try { return !!state.currentSlide; } catch { return false; } })()`)

	// Put a text element on the current slide, select it, open its inspector.
	if _, err := cdpEval(ctx, b, sessionID, `(() => {
		state.currentSlide.elements.push({
			id: 'kv1', type: 'text', position: {x: 100, y: 100}, size: {w: 600, h: 200},
			transform: {scale: {x: 1, y: 1}, rotate: 0, skew: {x: 0, y: 0}},
			align: {h: 'left', v: 'top'}, z: 99, content: {markdown: 'start'},
		});
		selectOnly('kv1'); renderCanvas(); renderInspector();
		return true;
	})()`); err != nil {
		t.Fatal(err)
	}
	waitFor("text inspector", `!!document.getElementById('c-md')`)

	// Count full rebuilds while firing 20 input events in one task.
	v, err := cdpEval(ctx, b, sessionID, `new Promise(res => {
		let n = 0;
		const orig = renderCanvas;
		renderCanvas = function (...a) { n++; return orig.apply(this, a); };
		const md = document.getElementById('c-md');
		const t0 = performance.now();
		for (let i = 0; i < 20; i++) { md.value = 'typed ' + i; md.dispatchEvent(new Event('input')); }
		const sync = n, dt = performance.now() - t0;
		requestAnimationFrame(() => requestAnimationFrame(() => {
			renderCanvas = orig;
			const node = document.querySelector('.el[data-id="kv1"]');
			res(JSON.stringify({ sync, total: n, dispatchMs: Math.round(dt), text: node && node.textContent.trim() }));
		}));
	})`)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("result: %s", v)
	want := `{"sync":0,"total":1,`
	if len(v) < len(want) || v[:len(want)] != want {
		t.Fatalf("expected 0 sync rebuilds and 1 coalesced rebuild, got %s", v)
	}
	if !contains(v, `"text":"typed 19"`) {
		t.Fatalf("canvas did not show final text: %s", v)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
