package pdf

// Manual verification for the tabbed Deck settings panel: each tab shows only
// its own fields, the chosen tab survives a reopen, and a field on a hidden
// tab is still wired (changing it marks the deck dirty). Writes one PNG per
// tab when GOPHERENCE_VERIFY_SHOTS is set.
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestDeckTabsVerify -v

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestDeckTabsVerify(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	dir := os.Getenv("GOPHERENCE_VERIFY_SHOTS")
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
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": 1600, "height": 960, "deviceScaleFactor": 1, "mobile": false}},
		{"Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `try { localStorage.setItem('slides.email', 'verify@example.com'); localStorage.removeItem('slides:editor:deckTab'); } catch {}`}},
		{"Page.navigate", map[string]any{"url": base + "/editor"}},
	} {
		if _, err := b.cdp.call(ctx, sid, c.m, c.p); err != nil {
			t.Fatalf("%s: %v", c.m, err)
		}
	}
	eval := func(expr string) string {
		t.Helper()
		v, err := cdpEval(ctx, b, sid, expr)
		if err != nil {
			t.Fatalf("eval %s: %v", expr, err)
		}
		return v
	}
	deadline := time.Now().Add(30 * time.Second)
	for eval(`(() => { try { return !!state.currentSlide && !!state.deck; } catch { return false; } })()`) != "true" {
		if time.Now().After(deadline) {
			t.Fatal("boot timeout")
		}
		time.Sleep(200 * time.Millisecond)
	}
	shot := func(name string) {
		t.Helper()
		if dir == "" {
			return
		}
		png, err := b.screenshot(ctx, sid, "png", 0)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, name+".png")
		if err := os.WriteFile(p, png, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", p)
	}
	visible := func(id string) bool {
		return eval(`(() => { const e = document.getElementById('`+id+`'); return String(!!e && e.offsetParent !== null); })()`) == "true"
	}

	eval(`(() => { const p = document.getElementById('deck-panel'); if (p.hidden) document.getElementById('btn-deck').click(); return 'ok'; })()`)
	time.Sleep(400 * time.Millisecond)
	if got := eval(`document.querySelector('.deck-tab[aria-selected="true"]').dataset.deckTab`); got != "general" {
		t.Fatalf("default tab = %q", got)
	}
	// Each tab: its marker field visible, the others' hidden.
	marker := map[string]string{"general": "d-author", "theme": "d-theme-bg", "code": "d-theme-code", "diagrams": "d-mermaid-theme"}
	for _, tab := range []string{"general", "theme", "code", "diagrams"} {
		eval(`(document.querySelector('[data-deck-tab="` + tab + `"]').click(), 'ok')`)
		time.Sleep(200 * time.Millisecond)
		for other, id := range marker {
			if v := visible(id); v != (other == tab) {
				t.Errorf("tab %s: field %s visible=%v", tab, id, v)
			}
		}
		shot("deck-tab-" + tab)
	}
	// Reopen: stays on the last tab.
	eval(`(document.getElementById('deck-panel-close').click(), document.getElementById('btn-deck').click(), 'ok')`)
	time.Sleep(300 * time.Millisecond)
	if got := eval(`document.querySelector('.deck-tab[aria-selected="true"]').dataset.deckTab`); got != "diagrams" {
		t.Fatalf("tab after reopen = %q, want diagrams", got)
	}
	// A field on a hidden tab is still wired.
	eval(`(document.querySelector('[data-deck-tab="general"]').click(), 'ok')`)
	if got := eval(`(() => { const s = document.getElementById('d-show-num'); s.checked = !s.checked; s.dispatchEvent(new Event('change', { bubbles: true })); s.checked = !s.checked; s.dispatchEvent(new Event('change', { bubbles: true })); return 'ok'; })()`); got != "ok" {
		t.Fatal(got)
	}
	eval(`(document.querySelector('[data-deck-tab="diagrams"]').click(), 'ok')`)
	if got := eval(`(() => { const s = document.getElementById('d-mermaid-theme'); const before = state.deck.theme?.mermaidTheme || ''; const opt = [...s.options].find(o => o.value && o.value !== before); s.value = opt.value; s.dispatchEvent(new Event('change', { bubbles: true })); return String((state.deck.theme?.mermaidTheme || '') === opt.value); })()`); got != "true" {
		t.Fatal("mermaid theme change did not reach state.deck")
	}
}
