package pdf

// Manual verification of the editor's mermaid theme / look / layout pickers:
// the element inspector offers them with a "Deck default" sentinel, the deck
// panel offers the deck-wide defaults, and changing either re-renders the
// canvas with the resolved options (element > deck > built-in), checked on
// the config each render hands to mermaid.initialize. Run
// against a private server (any deck; the test adds its own slide):
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestMermaidEditorOptions -v
//
// GOPHERENCE_VERIFY_SHOTS=<dir> also saves the inspector and deck panel.
//
// Skipped unless GOPHERENCE_VERIFY_URL is set. Not meant for CI.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestMermaidEditorOptions(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	sl := apiJSON(t, "POST", base+"/api/slide", map[string]any{
		"title": "mermaid-options",
		"elements": []map[string]any{{
			"id": "mm", "type": "mermaid",
			"position":  map[string]int{"x": 60, "y": 60},
			"size":      map[string]int{"w": 1800, "h": 960},
			"transform": map[string]any{"scale": map[string]int{"x": 1, "y": 1}, "rotate": 0, "skew": map[string]int{"x": 0, "y": 0}},
			"align":     map[string]string{"h": "left", "v": "top"},
			"z":         1,
			"content":   map[string]any{"source": "flowchart LR\n  A[Start] --> B{Ok?}\n  B -->|yes| C[Done]\n  B -->|no| A"},
		}},
	})
	slideID := sl["id"].(string)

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
	for _, m := range []string{"Page.enable", "Runtime.enable"} {
		if _, err := b.cdp.call(ctx, sessionID, m, nil); err != nil {
			t.Fatalf("%s: %v", m, err)
		}
	}
	if _, err := b.cdp.call(ctx, sessionID, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1600, "height": 1000, "deviceScaleFactor": 1, "mobile": false,
	}); err != nil {
		t.Fatalf("viewport: %v", err)
	}
	if _, err := b.cdp.call(ctx, sessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": `try { localStorage.setItem('slides.email', 'verify@example.com'); } catch {}`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.cdp.call(ctx, sessionID, "Page.navigate", map[string]any{"url": base + "/editor"}); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	eval := func(expr string) string {
		t.Helper()
		v, err := cdpEval(ctx, b, sessionID, expr)
		if err != nil {
			t.Fatalf("eval %s: %v", expr, err)
		}
		return v
	}
	waitFor := func(desc, expr string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			if v, err := cdpEval(ctx, b, sessionID, expr); err == nil && v == "true" {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timeout waiting for %s", desc)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	// lastCfg is the config of the most recent canvas render, captured by
	// wrapping mermaid.initialize (mermaid-render.js calls it per render).
	const lastCfg = `(() => { const c = window.__mmCfgs && __mmCfgs[__mmCfgs.length - 1]; return c ? [c.theme, c.look, c.layout || ''].join('|') : 'none'; })()`
	shot := func(name string) {
		dir := environment.Getenv("VERIFY_SHOTS")
		if dir == "" {
			return
		}
		png, err := b.screenshot(ctx, sessionID, "png", 0)
		if err != nil {
			t.Fatalf("screenshot: %v", err)
		}
		_ = os.WriteFile(filepath.Join(dir, name), png, 0o644)
	}
	waitForCfg := func(desc, want string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			v := eval(lastCfg)
			if v == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: last render config %q, want %q", desc, v, want)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}

	waitFor("editor boot", `(() => { try { return !!state.currentSlide; } catch { return false; } })()`)
	eval(fmt.Sprintf(`(selectSlide(%q), true)`, slideID))
	waitFor("slide loaded", fmt.Sprintf(`state.currentSlide && state.currentSlide.id === %q`, slideID))
	eval(`(() => { const init = mermaid.initialize.bind(mermaid); window.__mmCfgs = []; mermaid.initialize = c => (__mmCfgs.push(c), init(c)); renderCanvas(); return true; })()`)
	waitForCfg("initial render", "default|classic|dagre")

	eval(`(state.selectedIDs = new Set(['mm']), state.selectedElID = 'mm', renderInspector(), true)`)
	waitFor("inspector pickers", `!!document.getElementById('c-look') && !!document.getElementById('c-layout')`)
	if v := eval(`[...document.getElementById('c-look').options].map(o => o.value).join(',')`); v != ",classic,neo,handDrawn" {
		t.Errorf("look options = %q", v)
	}
	if v := eval(`document.getElementById('c-theme').value`); v != "" {
		t.Errorf("unset theme should select Deck default, got %q", v)
	}

	// Element override: neo look.
	eval(`(() => { const s = document.getElementById('c-look'); s.value = 'neo'; s.dispatchEvent(new Event('change')); return true; })()`)
	if v := eval(`JSON.stringify(state.currentSlide.elements.find(e => e.id === 'mm').content.look)`); v != `"neo"` {
		t.Errorf("content.look after pick = %s", v)
	}
	waitForCfg("element neo", "default|neo|dagre")

	// Element layout override reaches the flowchart.
	eval(`(() => { const s = document.getElementById('c-layout'); s.value = 'elk'; s.dispatchEvent(new Event('change')); return true; })()`)
	waitForCfg("element elk", "default|neo|elk")
	eval(`(document.getElementById('c-layout').scrollIntoView({ block: 'center' }), true)`)
	shot("mermaid-editor-inspector.png")

	// Back to Deck default drops the key.
	eval(`(() => { const s = document.getElementById('c-look'); s.value = ''; s.dispatchEvent(new Event('change')); return true; })()`)
	if v := eval(`'look' in state.currentSlide.elements.find(e => e.id === 'mm').content`); v != "false" {
		t.Errorf("Deck default should delete content.look")
	}
	waitForCfg("look back to deck default", "default|classic|elk")

	// Deck default: dark theme reaches the inheriting element.
	eval(`(initDeckPanel(), $('deck-panel').hidden = false, true)`)
	waitFor("deck pickers", `!!document.getElementById('d-mermaid-theme')`)
	eval(`(() => { const s = document.getElementById('d-mermaid-theme'); s.value = 'dark'; s.dispatchEvent(new Event('change')); return true; })()`)
	if v := eval(`state.deck.theme.mermaidTheme`); v != "dark" {
		t.Errorf("deck mermaidTheme = %q", v)
	}
	waitForCfg("deck dark", "dark|classic|elk")
	// Deck look reaches the element too; its own layout still wins.
	eval(`(() => { const s = document.getElementById('d-mermaid-look'); s.value = 'handDrawn'; s.dispatchEvent(new Event('change')); return true; })()`)
	waitForCfg("deck handDrawn", "dark|handDrawn|elk")
	eval(`(() => { const s = document.getElementById('d-mermaid-theme'); s.scrollIntoView({ block: 'center' }); return true; })()`)
	shot("mermaid-editor-deck.png")
	eval(`(() => { const s = document.getElementById('d-mermaid-look'); s.value = ''; s.dispatchEvent(new Event('change')); return true; })()`)
	// Reset so a saved deck isn't left dark.
	eval(`(() => { const s = document.getElementById('d-mermaid-theme'); s.value = ''; s.dispatchEvent(new Event('change')); return true; })()`)
	if v := eval(`'mermaidTheme' in state.deck.theme`); v != "false" {
		t.Errorf("deck Default should delete theme.mermaidTheme")
	}
}
