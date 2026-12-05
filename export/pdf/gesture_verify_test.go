package pdf

// Manual verification: rotate and table column/row resize drags must not
// rebuild the inspector per frame; the inspector is right after mouseup.
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestGestureInspectorVerify -v

import (
	"context"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestGestureInspectorVerify(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	b, err := launchBrowser(ctx, "")
	if err != nil {
		t.Fatalf("launch chrome: %v", err)
	}
	defer b.Close()
	targetID, sid, err := b.newPage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer b.closePage(targetID)
	if _, err := b.cdp.call(ctx, sid, "Page.enable", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := b.cdp.call(ctx, sid, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": `try { localStorage.setItem('slides.email', 'verify@example.com'); } catch {}`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.cdp.call(ctx, sid, "Page.navigate", map[string]any{"url": base + "/editor"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		v, err := cdpEval(ctx, b, sid, `(() => { try { return !!state.currentSlide; } catch { return false; } })()`)
		if err == nil && v == "true" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("editor boot timeout")
		}
		time.Sleep(200 * time.Millisecond)
	}

	// Drives a gesture with real document mouse events, one rAF apart, and
	// reports how often renderInspector ran during the moves and after up.
	v, err := cdpEval(ctx, b, sid, `(async () => {
		const frame = () => new Promise(r => requestAnimationFrame(() => r()));
		const geo = { transform: { scale: { x: 1, y: 1 }, rotate: 0, skew: { x: 0, y: 0 } }, align: { h: 'left', v: 'top' }, z: 50 };
		state.currentSlide.elements.push(
			Object.assign({ id: 'gv-box', type: 'shape', position: { x: 300, y: 300 }, size: { w: 300, h: 200 }, content: { shape: 'rect', fill: '#88f' } }, structuredClone(geo)),
			Object.assign({ id: 'gv-tbl', type: 'table', position: { x: 900, y: 200 }, size: { w: 600, h: 300 },
				content: { columns: [{ width: 200 }, { width: 200 }, { width: 200 }],
					rows: [0, 1, 2].map(() => ({ height: 100, cells: [0, 1, 2].map(() => ({ markdown: 'x' })) })) } }, structuredClone(geo)));
		let n = 0;
		const orig = renderInspector;
		renderInspector = function () { n++; return orig.apply(this, arguments); };
		const out = {};
		const run = async (name, select, start, steps, read) => {
			selectOnly(select); renderCanvas(); renderInspector();
			await frame();
			n = 0;
			const ev0 = new MouseEvent('mousedown', { clientX: 400, clientY: 400, bubbles: true });
			start(ev0);
			for (let i = 1; i <= steps; i++) {
				document.dispatchEvent(new MouseEvent('mousemove', { clientX: 400 + i * 8, clientY: 400 + i * 5, bubbles: true }));
				await frame();
			}
			const during = n;
			const live = read();
			document.dispatchEvent(new MouseEvent('mouseup', { clientX: 400, clientY: 400, bubbles: true }));
			await frame();
			out[name] = { during, after: n - during, live };
		};
		const box = () => state.currentSlide.elements.find(e => e.id === 'gv-box');
		const tbl = () => state.currentSlide.elements.find(e => e.id === 'gv-tbl');
		await run('rotate', 'gv-box', ev => startRotate(ev, box()), 12,
			() => ({ model: box().transform.rotate, field: Number(document.getElementById('i-rot').value) }));
		out.rotate.afterField = Number(document.getElementById('i-rot').value);
		out.rotate.afterModel = box().transform.rotate;
		await run('col', 'gv-tbl', ev => startColResize(ev, tbl(), 0), 12, () => tbl().content.columns[0].width);
		await run('row', 'gv-tbl', ev => startRowResize(ev, tbl(), 0), 12, () => tbl().content.rows[0].height);
		renderInspector = orig;
		return JSON.stringify(out);
	})()`)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("gestures: %s", v)
	want := []string{`"rotate":{"during":0,"after":1`, `"col":{"during":0,"after":1`, `"row":{"during":0,"after":1`}
	for _, w := range want {
		if !containsStr(v, w) {
			t.Fatalf("want %s in %s", w, v)
		}
	}
}

func containsStr(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
