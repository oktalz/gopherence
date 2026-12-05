package pdf

// Manual screenshot harness for editor UI work: boots the editor on a slide,
// selects an element and saves dark + light screenshots, plus one with a
// toolbar menu open. Writes PNGs to GOPHERENCE_VERIFY_SHOTS.
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8098 GOPHERENCE_VERIFY_SHOTS=/tmp/shots \
//	  go test ./export/pdf -run TestEditorShots -v

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestEditorShots(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	dir := os.Getenv("GOPHERENCE_VERIFY_SHOTS")
	if base == "" || dir == "" {
		t.Skip("GOPHERENCE_VERIFY_URL / GOPHERENCE_VERIFY_SHOTS not set")
	}
	slide := os.Getenv("GOPHERENCE_VERIFY_SLIDE") // 1-based index, optional
	if slide == "" {
		slide = "3"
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
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": 1600, "height": 960, "deviceScaleFactor": 1, "mobile": false}},
		{"Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `try { localStorage.setItem('slides.email', 'verify@example.com'); localStorage.removeItem('slides.theme'); } catch {}`}},
		{"Page.navigate", map[string]any{"url": base + "/editor#" + slide}},
	} {
		if _, err := b.cdp.call(ctx, sid, c.m, c.p); err != nil {
			t.Fatalf("%s: %v", c.m, err)
		}
	}
	eval := func(expr string) string {
		t.Helper()
		v, err := cdpEval(ctx, b, sid, expr)
		if err != nil {
			t.Fatalf("eval: %v", err)
		}
		return v
	}
	deadline := time.Now().Add(30 * time.Second)
	for eval(`(() => { try { return !!state.currentSlide && document.querySelectorAll('#rail-list .thumb').length > 3; } catch { return false; } })()`) != "true" {
		if time.Now().After(deadline) {
			t.Fatal("boot timeout")
		}
		time.Sleep(200 * time.Millisecond)
	}
	time.Sleep(1500 * time.Millisecond) // thumbs, fonts, lazy libs
	shot := func(name string) {
		t.Helper()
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
	// Select the first text-ish element so the inspector has content.
	eval(`(() => { const e = state.currentSlide.elements.find(e => e.type === 'text') || state.currentSlide.elements[0]; if (e) { selectOnly(e.id); renderCanvas(); renderInspector(); } return true; })()`)
	time.Sleep(600 * time.Millisecond)
	shot("editor-dark")
	eval(`(() => { if (!document.body.classList.contains('light')) toggleTheme(); return true; })()`)
	time.Sleep(600 * time.Millisecond)
	shot("editor-light")
	eval(`(() => { if (document.body.classList.contains('light')) toggleTheme(); return true; })()`)
	// Open the first toolbar dropdown.
	eval(`(() => { const b = document.getElementById('btn-export'); if (b) b.click(); return !!b; })()`)
	time.Sleep(400 * time.Millisecond)
	shot("editor-menu")
	fmt.Fprint(os.Stderr)
}
