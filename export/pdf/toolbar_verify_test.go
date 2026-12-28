package pdf

// Manual verification of the editor's top toolbar: at common window widths
// every control is inside the window (the toolbar wraps rather than
// clipping), and the Arrange / Present / Export / ⋯ menus open exclusively
// and route their items. Run against a private server:
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestToolbarVerify -v
//
// GOPHERENCE_VERIFY_SHOTS=<dir> also saves a screenshot per width. Skipped
// unless GOPHERENCE_VERIFY_URL is set.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestToolbarVerify(t *testing.T) {
	base, shots := environment.Getenv("VERIFY_URL"), environment.Getenv("VERIFY_SHOTS")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	b, err := launchBrowser(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	for _, width := range []int{1024, 1262, 1440, 1920} {
		targetID, sid, err := b.newPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = b.cdp.call(ctx, sid, "Page.enable", nil)
		_, _ = b.cdp.call(ctx, sid, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": width, "height": 800, "deviceScaleFactor": 1, "mobile": false,
		})
		_, _ = b.cdp.call(ctx, sid, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
			"source": `try { localStorage.setItem('slides.email', 'verify@example.com'); localStorage.removeItem('slides.keybindingsPanel'); } catch {}`,
		})
		if _, err := b.cdp.call(ctx, sid, "Page.navigate", map[string]any{"url": base + "/editor"}); err != nil {
			t.Fatal(err)
		}
		eval := func(expr string) string {
			t.Helper()
			v, err := cdpEval(ctx, b, sid, expr)
			if err != nil {
				t.Fatalf("%dpx: %v", width, err)
			}
			return v
		}
		deadline := time.Now().Add(20 * time.Second)
		for eval(`(() => { try { return !!state.currentSlide && document.querySelectorAll('#canvas-scaler .el').length > 0; } catch { return false; } })()`) != "true" {
			if time.Now().After(deadline) {
				t.Fatalf("%dpx: editor did not boot", width)
			}
			time.Sleep(150 * time.Millisecond)
		}

		// Every visible toolbar control lies inside the window.
		layout := eval(`(() => {
			const tb = document.querySelector('.toolbar');
			const out = [];
			for (const c of tb.children) {
				const r = c.getBoundingClientRect();
				if (r.width === 0) continue;
				if (r.right > innerWidth + 0.5 || r.left < -0.5) out.push((c.id || c.className) + '@' + Math.round(r.left) + '-' + Math.round(r.right));
			}
			// width the controls need on one row (spacer at 0), for tuning
			const title = document.getElementById('deck-title'), spacer = tb.querySelector('.spacer');
			tb.style.flexWrap = 'nowrap'; title.style.flex = 'none'; title.style.width = getComputedStyle(title).flexBasis; spacer.style.display = 'none';
			const need = tb.scrollWidth;
			title.style.flex = ''; title.style.width = ''; spacer.style.display = '';
			const items = [...tb.children].filter(c => c.getBoundingClientRect().width)
				.map(c => (c.id || c.className).split(' ')[0] + ':' + Math.round(c.getBoundingClientRect().width));
			tb.style.flexWrap = '';
			const top0 = tb.children[0].getBoundingClientRect().top;
			const tall = [...tb.children].filter(c => c.getBoundingClientRect().width).map(c => { const cs = getComputedStyle(c);
				return [(c.id || c.className).split(' ')[0], Math.round(c.getBoundingClientRect().height + parseFloat(cs.marginTop) + parseFloat(cs.marginBottom))]; })
				.filter(x => x[1] > 30).map(x => x.join(':'));
			const row2 = [...tb.children].filter(c => c.getBoundingClientRect().width && c.getBoundingClientRect().top > top0 + 20).map(c => (c.id || c.className).split(' ')[0]);
			return JSON.stringify({ height: Math.round(tb.getBoundingClientRect().height), outside: out, oneRow: need, row2, tall, items });
		})()`)
		t.Logf("%dpx: %s", width, layout)
		if want := `"outside":[]`; !strings.Contains(layout, want) {
			t.Errorf("%dpx: controls outside the window: %s", width, layout)
		}

		// Arrange: disabled with nothing selected, enabled with a selection.
		if v := eval(`(state.selectedIDs.clear(), renderInspector(), document.getElementById('btn-arrange').disabled)`); v != "true" {
			t.Errorf("%dpx: Arrange should be disabled without a selection", width)
		}
		eval(`(() => { const id = state.currentSlide.elements[0].id; selectOnly(id); renderInspector(); return true; })()`)
		eval(`(document.getElementById('btn-arrange').click(), true)`)
		arr := eval(`JSON.stringify({ disabled: document.getElementById('btn-arrange').disabled,
			open: document.getElementById('arrange-menu').classList.contains('open'),
			visible: [...document.querySelectorAll('#align-bar button')].filter(b => b.offsetParent).map(b => b.textContent.trim()) })`)
		t.Logf("%dpx arrange: %s", width, arr)
		if !strings.Contains(arr, `"disabled":false`) || !strings.Contains(arr, `"open":true`) || !strings.Contains(arr, `⇤ Left`) || strings.Contains(arr, `Group`) {
			t.Errorf("%dpx: arrange menu wrong for one selected element: %s", width, arr)
		}
		// Align left moves the element to x=0 and closes the menu.
		eval(`(document.querySelector('#align-bar [data-align="left"]').click(), true)`)
		v := eval(`JSON.stringify({ x: state.currentSlide.elements.find(e => state.selectedIDs.has(e.id)).position.x,
			open: document.getElementById('arrange-menu').classList.contains('open') })`)
		if v != `{"x":0,"open":false}` {
			t.Errorf("%dpx: align left: %s", width, v)
		}
		eval(`(undo(), true)`)

		// Menus are exclusive and hold their items.
		menus := eval(`(() => {
			const res = {};
			for (const [btn, menu] of [['btn-present','present-menu'], ['btn-export','export-menu'], ['btn-more','more-menu']]) {
				document.getElementById(btn).click();
				const open = [...document.querySelectorAll('.toolbar .open')].map(m => m.id);
				const items = [...document.querySelectorAll('#' + menu + ' .export-menu-list > *')].filter(i => i.offsetParent).map(i => i.textContent.trim()).filter(Boolean);
				const r = document.querySelector('#' + menu + ' .export-menu-list').getBoundingClientRect();
				res[menu] = { open, items: items.length, inside: r.left >= 0 && r.right <= innerWidth };
			}
			document.body.click();
			res.afterOutsideClick = document.querySelectorAll('.toolbar .open').length;
			return JSON.stringify(res);
		})()`)
		t.Logf("%dpx menus: %s", width, menus)
		// Present: View, Presenter, Print, Admin. Export: three PDFs, page
		// range, two PNGs, HTML bundle, raw deck. ⋯: Keys, History, theme,
		// two cache clears.
		for _, want := range []string{
			`"present-menu":{"open":["present-menu"],"items":4,"inside":true}`,
			`"export-menu":{"open":["export-menu"],"items":8,"inside":true}`,
			`"more-menu":{"open":["more-menu"],"items":5,"inside":true}`,
			`"afterOutsideClick":0`,
		} {
			if !strings.Contains(menus, want) {
				t.Errorf("%dpx: menus: want %s in %s", width, want, menus)
			}
		}

		// Keys in the ⋯ menu still toggles its panel.
		v = eval(`(() => { const p = document.getElementById('keybindings-panel'); const was = p.hidden;
			document.getElementById('btn-more').click(); document.getElementById('btn-keybindings').click();
			const now = p.hidden; if (!now) document.getElementById('btn-keybindings').click();
			return JSON.stringify({ toggled: was !== now, menuClosed: !document.getElementById('more-menu').classList.contains('open') }); })()`)
		if v != `{"toggled":true,"menuClosed":true}` {
			t.Errorf("%dpx: Keys from ⋯ menu: %s", width, v)
		}

		if shots != "" {
			eval(`(state.selectedIDs.clear(), renderInspector(), document.getElementById('btn-present').click(), true)`)
			if png, err := b.screenshot(ctx, sid, "png", 0); err == nil {
				_ = os.WriteFile(filepath.Join(shots, fmt.Sprintf("toolbar-%d.png", width)), png, 0o644)
			}
		}
		b.closePage(targetID)
	}
}
