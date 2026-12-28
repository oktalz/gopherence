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
	_ = resp.Body.Close()
	etag := resp.Header.Get("ETag")
	req, _ := http.NewRequest("GET", base+"/static/editor.js", nil)
	req.Header.Set("If-None-Match", etag)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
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
	_, err = b.cdp.call(ctx, sessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": `try { localStorage.setItem('slides.email', 'verify@example.com'); } catch {}`,
	})
	if err != nil {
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

	// A text element, a mermaid diagram, a container with a text child and a
	// table on the current slide; select the text, open its inspector.
	_, err = cdpEval(ctx, b, sessionID, `(() => {
		const geo = () => ({ transform: {scale: {x: 1, y: 1}, rotate: 0, skew: {x: 0, y: 0}}, align: {h: 'left', v: 'top'} });
		state.currentSlide.elements.push(
			Object.assign({ id: 'kv1', type: 'text', position: {x: 100, y: 100}, size: {w: 600, h: 200}, z: 99, content: {markdown: 'start'} }, geo()),
			Object.assign({ id: 'kv-m', type: 'mermaid', position: {x: 800, y: 100}, size: {w: 500, h: 300}, z: 98, content: {source: 'graph TD; A-->B'} }, geo()),
			Object.assign({ id: 'kv-c', type: 'container', position: {x: 100, y: 500}, size: {w: 600, h: 300}, z: 97, content: {children: [
				Object.assign({ id: 'kv-ct', type: 'text', position: {x: 10, y: 10}, size: {w: 400, h: 100}, z: 1, content: {markdown: 'child'} }, geo()),
			]} }, geo()),
			Object.assign({ id: 'kv-t', type: 'table', position: {x: 800, y: 500}, size: {w: 400, h: 200}, z: 96, content: {
				columns: [{width: 200}, {width: 200}], rows: [0, 1].map(() => ({ height: 100, cells: [{markdown: 'a'}, {markdown: 'b'}] })) } }, geo()));
		selectOnly('kv1'); renderCanvas(); renderInspector();
		return true;
	})()`)
	if err != nil {
		t.Fatal(err)
	}
	waitFor("text inspector", `!!document.getElementById('c-md')`)
	waitFor("mermaid rendered", `!!document.querySelector('.el[data-id="kv-m"] svg')`)

	// Fire 20 input events in one task; count full rebuilds, and check the
	// mermaid node (and its SVG) survive untouched.
	v, err := cdpEval(ctx, b, sessionID, `new Promise(res => {
		let n = 0;
		const orig = renderCanvas;
		renderCanvas = function (...a) { n++; return orig.apply(this, a); };
		const mer = document.querySelector('.el[data-id="kv-m"]');
		const svg = mer.querySelector('svg');
		const handles = document.querySelector('#canvas-scaler > [data-handles]');
		const md = document.getElementById('c-md');
		for (let i = 0; i < 20; i++) { md.value = 'typed ' + i; md.dispatchEvent(new Event('input')); }
		requestAnimationFrame(() => requestAnimationFrame(() => {
			renderCanvas = orig;
			const node = document.querySelector('.el[data-id="kv1"]');
			res(JSON.stringify({ full: n, text: node && node.textContent.trim(),
				mermaidKept: document.querySelector('.el[data-id="kv-m"]') === mer && mer.querySelector('svg') === svg,
				handlesKept: document.querySelector('#canvas-scaler > [data-handles]') === handles,
				selected: node.classList.contains('selected') }));
		}));
	})`)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("text typing: %s", v)
	if v != `{"full":0,"text":"typed 19","mermaidKept":true,"handlesKept":true,"selected":true}` {
		t.Fatalf("unexpected: %s", v)
	}

	// Container child: the container node is rebuilt, the rest is not.
	if _, err := cdpEval(ctx, b, sessionID, `(() => { selectOnly('kv-ct'); renderCanvas(); renderInspector(); return true; })()`); err != nil {
		t.Fatal(err)
	}
	waitFor("child inspector", `!!document.getElementById('c-md')`)
	v, err = cdpEval(ctx, b, sessionID, `new Promise(res => {
		let n = 0;
		const orig = renderCanvas;
		renderCanvas = function (...a) { n++; return orig.apply(this, a); };
		const mer = document.querySelector('.el[data-id="kv-m"]');
		const md = document.getElementById('c-md');
		md.value = 'child edited'; md.dispatchEvent(new Event('input'));
		requestAnimationFrame(() => requestAnimationFrame(() => {
			renderCanvas = orig;
			const child = document.querySelector('#canvas-scaler > .el[data-id="kv-c"] .el[data-id="kv-ct"]');
			res(JSON.stringify({ full: n, text: child && child.textContent.trim(), mermaidKept: document.querySelector('.el[data-id="kv-m"]') === mer }));
		}));
	})`)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("container child: %s", v)
	if v != `{"full":0,"text":"child edited","mermaidKept":true}` {
		t.Fatalf("unexpected: %s", v)
	}

	// Table cell markdown.
	if _, err := cdpEval(ctx, b, sessionID, `(() => { selectOnly('kv-t'); activateCell(state.currentSlide.elements.find(e => e.id === 'kv-t'), 0, 1); renderCanvas(); renderInspector(); return true; })()`); err != nil {
		t.Fatal(err)
	}
	waitFor("cell inspector", `!!document.getElementById('cell-md')`)
	v, err = cdpEval(ctx, b, sessionID, `new Promise(res => {
		let n = 0;
		const orig = renderCanvas;
		renderCanvas = function (...a) { n++; return orig.apply(this, a); };
		const md = document.getElementById('cell-md');
		md.value = 'cell edited'; md.dispatchEvent(new Event('input'));
		requestAnimationFrame(() => requestAnimationFrame(() => {
			renderCanvas = orig;
			const cells = [...document.querySelectorAll('.el[data-id="kv-t"] td, .el[data-id="kv-t"] th')].map(c => c.textContent.trim());
			res(JSON.stringify({ full: n, cells }));
		}));
	})`)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("table cell: %s", v)
	if v != `{"full":0,"cells":["a","cell edited","a","b"]}` {
		t.Fatalf("unexpected: %s", v)
	}
}
