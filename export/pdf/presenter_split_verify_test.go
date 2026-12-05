package pdf

// Manual verification: the presenter's notes splitter drag still refits the
// preview and next-slide thumb (via ResizeObserver only), and its window
// listeners are gone after mouseup.
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestPresenterSplitterVerify -v

import (
	"context"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestPresenterSplitterVerify(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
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
		{"Page.navigate", map[string]any{"url": base + "/presenter"}},
	} {
		if _, err := b.cdp.call(ctx, sid, c.m, c.p); err != nil {
			t.Fatalf("%s: %v", c.m, err)
		}
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		v, _ := cdpEval(ctx, b, sid, `(() => { try { return !!deck && !!document.querySelector('#scaler .slide-canvas'); } catch { return false; } })()`)
		if v == "true" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("presenter boot timeout")
		}
		time.Sleep(150 * time.Millisecond)
	}
	v, err := cdpEval(ctx, b, sid, `(async () => {
		const frame = () => new Promise(r => requestAnimationFrame(() => r()));
		const fitted = () => {
			const pane = document.getElementById('preview-pane');
			const sc = document.getElementById('scaler');
			const s = Math.min(pane.clientWidth / deck.canvas.width, pane.clientHeight / deck.canvas.height);
			const m = /scale\(([\d.]+)\)/.exec(sc.style.transform);
			return !!m && Math.abs(parseFloat(m[1]) - s) < 1e-5;
		};
		const dbg = () => { const pane = document.getElementById('preview-pane'); return [pane.clientWidth, pane.clientHeight, document.getElementById('scaler').style.transform, deck.canvas.width, deck.canvas.height]; };
		const before = { fitted: fitted(), d: dbg() };
		if (!before.fitted) return JSON.stringify({ notFittedAtStart: before });
		const main = document.getElementById('main');
		const sp = document.getElementById('splitter-h');
		const h0 = document.getElementById('preview-pane').getBoundingClientRect().height;
		const r = sp.getBoundingClientRect();
		sp.dispatchEvent(new MouseEvent('mousedown', { clientX: r.left + 5, clientY: r.top + 2, bubbles: true }));
		for (let i = 1; i <= 10; i++) {
			window.dispatchEvent(new MouseEvent('mousemove', { clientX: r.left + 5, clientY: r.top + 2 - i * 40 }));
			await frame();
		}
		await frame();
		const during = { fitted: fitted(), h: document.getElementById('preview-pane').getBoundingClientRect().height };
		window.dispatchEvent(new MouseEvent('mouseup', {}));
		const topAfter = main.style.getPropertyValue('--top-h');
		window.dispatchEvent(new MouseEvent('mousemove', { clientX: r.left + 5, clientY: r.top - 400 }));
		await frame(); await frame();
		return JSON.stringify({ scaleChanged: dbg()[2] !== before.d[2], shrunk: during.h < h0 - 100, fitted: during.fitted, detached: main.style.getPropertyValue('--top-h') === topAfter, fittedAfter: fitted() });
	})()`)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("splitter: %s", v)
	if v != `{"scaleChanged":true,"shrunk":true,"fitted":true,"detached":true,"fittedAfter":true}` {
		t.Fatalf("unexpected: %s", v)
	}
}
