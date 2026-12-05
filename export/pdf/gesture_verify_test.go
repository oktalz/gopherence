package pdf

// Manual verification: rotate and table column/row resize drags must not
// rebuild the inspector per frame; the inspector is right after mouseup.
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestGestureInspectorVerify -v

import (
	"context"
	"encoding/json"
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
		// Line endpoint drag (Alt: no snapping) lands where the pointer is.
		state.currentSlide.elements.push(Object.assign({ id: 'gv-line', type: 'shape', position: { x: 0, y: 0 }, size: { w: 10, h: 10 },
			content: { shape: 'line', stroke: '#000', strokeWidth: 4, from: { x: 100, y: 900 }, to: { x: 500, y: 950 } } }, structuredClone(geo)));
		recomputeLineBox(state.currentSlide.elements.at(-1));
		selectOnly('gv-line'); renderCanvas(); renderInspector();
		await frame();
		const rect = document.getElementById('canvas-scaler').getBoundingClientRect();
		const line = state.currentSlide.elements.find(e => e.id === 'gv-line');
		startLineEndpointDrag(new MouseEvent('mousedown', { clientX: 0, clientY: 0 }), line, 'to');
		const want = [];
		for (let i = 1; i <= 5; i++) {
			const cx = Math.round(rect.left + (600 + i * 20) * state.scale), cy = Math.round(rect.top + (700 + i * 10) * state.scale);
			document.dispatchEvent(new MouseEvent('mousemove', { clientX: cx, clientY: cy, altKey: true, bubbles: true }));
			want.push([Math.round((cx - rect.left) / state.scale), Math.round((cy - rect.top) / state.scale)]);
			await frame();
		}
		document.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }));
		out.lineEnd = { got: [line.content.to.x, line.content.to.y], want: want.at(-1) };
		// A bound endpoint follows its target through reflowLines.
		line.content.from.bind = { elementId: 'gv-box', anchor: 'c' };
		box().position.x += 40;
		renderCanvas();
		const anchor = elementAnchorPoints(box()).c;
		out.bound = { got: [line.content.from.x, line.content.from.y], want: [anchor.x, anchor.y], kept: !!line.content.from.bind };
		line.content.to.bind = { elementId: 'gv-line', anchor: 'c' }; // self-bind is dropped
		renderCanvas();
		out.selfBindDropped = !line.content.to.bind;
		renderInspector = orig;
		return JSON.stringify(out);
	})()`)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("gestures: %s", v)
	want := []string{`"rotate":{"during":0,"after":1`, `"col":{"during":0,"after":1`, `"row":{"during":0,"after":1`}
	var parsed struct{ LineEnd struct{ Got, Want [2]int } }
	_ = json.Unmarshal([]byte(v), &parsed)
	if parsed.LineEnd.Got != parsed.LineEnd.Want || parsed.LineEnd.Got == [2]int{} {
		t.Fatalf("line endpoint drag: got %v want %v", parsed.LineEnd.Got, parsed.LineEnd.Want)
	}
	var bound struct {
		Bound struct {
			Got, Want [2]float64
			Kept      bool
		}
		SelfBindDropped bool
	}
	_ = json.Unmarshal([]byte(v), &bound)
	if bound.Bound.Got != bound.Bound.Want || !bound.Bound.Kept || !bound.SelfBindDropped {
		t.Fatalf("bound line reflow wrong: %+v", bound)
	}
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
