package pdf

// Manual verification for the "move-start" action: the server resolves its
// destination to the target's start position (a stale stored one is ignored),
// the viewer plays it as a move back home, and the editor offers it, pins its
// destination when the element moves, and keeps the X/Y fields hidden.
//
// Needs a deck whose slide 3 is examples/animations' anim-motion with
// "loopActions": true and, after e-ball's two moves, an after-previous
// {"type":"move-start","to":{"position":{"x":1,"y":1}}} on e-ball.
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestMoveStartVerify -v

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestMoveStartVerify(t *testing.T) {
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
		deadline := time.Now().Add(30 * time.Second)
		for {
			v, err := cdpEval(ctx, b, sessionID, expr)
			if err == nil && v == "true" {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timeout waiting for %s (last=%q err=%v)", desc, v, err)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	navigate := func(url string) {
		if _, err := b.cdp.call(ctx, sessionID, "Page.navigate", map[string]any{"url": url}); err != nil {
			t.Fatal(err)
		}
	}

	// ── Viewer ──
	navigate(base + "/#3")
	waitFor("loop slide", `(() => { try { return !!runtime && !!activeScaler.querySelector('[data-actions-loop]'); } catch { return false; } })()`)
	if got := eval(`(() => { const a = JSON.parse(activeScaler.querySelector('[data-slide-actions]').dataset.slideActions).find(a => a.type === 'move-start'); return a.to.position.x + ',' + a.to.position.y; })()`); got != "160,420" {
		t.Fatalf("resolved move-start = %s, want 160,420", got)
	}
	ballX := `(() => { const n = activeScaler.querySelector('[data-el-id="e-ball"]'); const c = n.closest('.slide-canvas'); const s = c.getBoundingClientRect().width / c.offsetWidth; return String(Math.round((n.getBoundingClientRect().left - c.getBoundingClientRect().left) / s)); })()`
	x := func() int { v, _ := strconv.Atoi(eval(ballX)); return v }
	// Pass = 1200 + 900 + 700 ms: the ball reaches 1560, then comes home.
	sawEnd, home := false, false
	for range 40 {
		v := x()
		if v > 1500 {
			sawEnd = true
		}
		if sawEnd && v < 200 {
			home = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !home {
		t.Fatal("ball never moved back to its start")
	}
	// Stop the loop: the pass ends at the start position.
	eval(`go(1), 'ok'`)
	time.Sleep(3500 * time.Millisecond)
	if v := x(); v > 200 {
		t.Fatalf("after stop ball x = %d, want resting at start (~160)", v)
	}

	// ── Editor ──
	navigate(base + "/editor")
	waitFor("editor boot", `(() => { try { return !!state.currentSlide; } catch { return false; } })()`)
	eval(`(selectSlide('anim-motion'), 'ok')`)
	waitFor("motion slide", `(() => state.currentSlide && state.currentSlide.id === 'anim-motion')()`)
	if got := eval(`String(ACTION_TYPE_OPTIONS.some(o => o.value === 'move-start'))`); got != "true" {
		t.Fatal("move-start missing from action types")
	}
	if got := eval(`(() => { const a = state.currentSlide.actions.find(a => a.type === 'move-start'); return a.to.position.x + ',' + a.to.position.y + ',' + actionTypeKey(a); })()`); got != "160,420,move-start" {
		t.Fatalf("editor move-start after load = %s", got)
	}
	// Move the element: the destination follows.
	if got := eval(`(() => { const el = state.currentSlide.elements.find(e => e.id === 'e-ball'); el.position.x = 300; markDirty(); const a = state.currentSlide.actions.find(a => a.type === 'move-start'); return a.to.position.x + ',' + a.to.position.y; })()`); got != "300,420" {
		t.Fatalf("move-start after element move = %s, want 300,420", got)
	}
	// Default for a new one, and the menu lists it.
	if got := eval(`(() => { const el = state.currentSlide.elements.find(e => e.id === 'e-ball'); const a = defaultSlideActionFor(state.currentSlide, el, 'move-start'); return a.type + ',' + a.to.position.x; })()`); got != "move-start,300" {
		t.Fatalf("default move-start = %s", got)
	}

	// Timeline strip: selected move-start shows its type, no X/Y fields.
	eval(`(openTimeline(), timelineState.sel = state.currentSlide.actions.find(a => a.type === 'move-start'), Timeline.scheduleRender(), 'ok')`)
	waitFor("timeline strip", `(() => { const s = document.getElementById('tl-type'); return !!s && s.value === 'move-start'; })()`)
	if got := eval(`String(!!document.getElementById('tl-px'))`); got != "false" {
		t.Fatal("move-start shows X/Y fields")
	}
}
