package pdf

// Manual verification: batched thumb fitting and rAF-coalesced canvas fitting
// still produce correctly scaled thumbs and canvas after boot, a rail width
// change, and a window resize.
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestFitVerify -v

import (
	"context"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestFitVerify(t *testing.T) {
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
	for _, c := range []struct {
		m string
		p map[string]any
	}{
		{"Page.enable", nil},
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": 1400, "height": 900, "deviceScaleFactor": 1, "mobile": false}},
		{"Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `try { localStorage.setItem('slides.email', 'verify@example.com'); } catch {}`}},
		{"Page.navigate", map[string]any{"url": base + "/editor"}},
	} {
		if _, err := b.cdp.call(ctx, sid, c.m, c.p); err != nil {
			t.Fatalf("%s: %v", c.m, err)
		}
	}
	waitFor := func(desc, expr string) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			v, err := cdpEval(ctx, b, sid, expr)
			if err == nil && v == "true" {
				return
			}
			if time.Now().After(deadline) {
				diag, _ := cdpEval(ctx, b, sid, `JSON.stringify([...document.querySelectorAll('#rail-list .thumb-frame')].slice(0, 3).map(f => [f.clientWidth, (f.querySelector('.slide-canvas')||{style:{}}).style.transform]))`)
				t.Fatalf("timeout waiting for %s (last=%q err=%v) %s", desc, v, err, diag)
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	// Every thumb's scale matches its frame width; canvas scale matches the stage.
	thumbsOK := `(() => {
		const cw = state.deck.canvas.width;
		const frames = [...document.querySelectorAll('#rail-list .thumb-frame')];
		return frames.length > 0 && frames.every(f => {
			const inner = f.querySelector('.slide-canvas');
			if (!inner) return true;
			const m = /scale\(([\d.]+)\)/.exec(inner.style.transform);
			return m && Math.abs(parseFloat(m[1]) - f.clientWidth / cw) < 1e-6;
		});
	})()`
	canvasOK := `(() => {
		const box = document.querySelector('.canvas-stage');
		const cw = state.deck.canvas.width, ch = state.deck.canvas.height;
		const want = Math.max(0.05, Math.min((box.clientWidth - 32) / cw, (box.clientHeight - 32) / ch));
		return Math.abs(state.scale - want) < 1e-9;
	})()`
	waitFor("boot", `(() => { try { return !!state.currentSlide && document.querySelectorAll('#rail-list .thumb-frame .slide-canvas').length > 0; } catch { return false; } })()`)
	waitFor("thumbs fitted after boot", thumbsOK)
	waitFor("canvas fitted after boot", canvasOK)

	if _, err := cdpEval(ctx, b, sid, `(() => { document.querySelector('.app').style.setProperty('--rail-w', '320px'); return true; })()`); err != nil {
		t.Fatal(err)
	}
	waitFor("thumbs refitted after rail resize", thumbsOK)

	if _, err := b.cdp.call(ctx, sid, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 1100, "height": 700, "deviceScaleFactor": 1, "mobile": false}); err != nil {
		t.Fatal(err)
	}
	waitFor("canvas refitted after window resize", canvasOK)
	t.Log("thumbs and canvas fitted after boot, rail resize and window resize")
}
