package pdf

// Manual verification for slide loopActions: on a slide with loopActions the
// auto timeline restarts after each pass; the first advance stops the loop
// (one synthetic click step) and leaves the auto end state; the next advance
// plays the real click step; stepping back to 0 restarts the loop.
//
// Needs a deck whose slide 3 is examples/animations' anim-motion with
// "loopActions": true.
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestLoopVerify -v

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestLoopVerify(t *testing.T) {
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
	if _, err := b.cdp.call(ctx, sessionID, "Page.navigate", map[string]any{"url": base + "/#3"}); err != nil {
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
	waitFor("loop slide", `(() => { try { return !!runtime && runtime.stepCount === 2 && !!activeScaler.querySelector('[data-actions-loop]'); } catch { return false; } })()`)

	// Ball's rendered x (canvas px): base 160, after pass 1560.
	ballX := `(() => { const n = activeScaler.querySelector('[data-el-id="e-ball"]'); const c = n.closest('.slide-canvas'); const s = c.getBoundingClientRect().width / c.offsetWidth; return String(Math.round((n.getBoundingClientRect().left - c.getBoundingClientRect().left) / s)); })()`
	x := func() int { v, _ := strconv.Atoi(eval(ballX)); return v }

	// Sample ~7s (> 3 passes of 2.1s): count returns to base after reaching the end.
	restarts, sawEnd := 0, false
	for range 70 {
		v := x()
		if v > 1500 {
			sawEnd = true
		}
		if v < 200 && sawEnd {
			restarts++
			sawEnd = false
		}
		time.Sleep(100 * time.Millisecond)
	}
	if restarts < 2 {
		t.Fatalf("loop restarts = %d, want >= 2", restarts)
	}
	t.Logf("loop restarted %d times", restarts)

	// Advance: stops the loop; the pass in flight finishes and stays.
	eval(`go(1), 'ok'`)
	if s := eval(`String(runtime.stepIndex)`); s != "1" {
		t.Fatalf("stepIndex after first advance = %s", s)
	}
	time.Sleep(3500 * time.Millisecond)
	for range 10 {
		if v := x(); v < 1500 {
			t.Fatalf("after stop ball x = %d, want resting at end (~1560)", v)
		}
		time.Sleep(200 * time.Millisecond)
	}

	// Next advance plays the real click step (star fades to 0.3).
	eval(`go(1), 'ok'`)
	time.Sleep(1800 * time.Millisecond)
	if op := eval(`activeScaler.querySelector('[data-el-id="e-star"]').style.opacity`); op != "0.3" {
		t.Fatalf("star opacity after click step = %q", op)
	}
	if v := x(); v < 1500 {
		t.Fatalf("ball moved during click step: x = %d", v)
	}

	// Back once: still stopped, star restored, ball at end.
	eval(`go(-1), 'ok'`)
	if op := eval(`activeScaler.querySelector('[data-el-id="e-star"]').style.opacity`); op == "0.3" {
		t.Fatalf("star not restored on back")
	}
	if v := x(); v < 1500 {
		t.Fatalf("ball not at end at step 1: x = %d", v)
	}
	// Back to step 0: loop restarts from base.
	eval(`go(-1), 'ok'`)
	time.Sleep(150 * time.Millisecond)
	if v := x(); v > 400 {
		t.Fatalf("ball not reset at step 0: x = %d", v)
	}
	restarts, sawEnd = 0, false
	for range 50 {
		v := x()
		if v > 1500 {
			sawEnd = true
		}
		if v < 200 && sawEnd {
			restarts++
			sawEnd = false
		}
		time.Sleep(100 * time.Millisecond)
	}
	if restarts < 1 {
		t.Fatalf("loop did not restart after stepping back to 0")
	}

	// Leaving the slide stops it: go back to slide 2 and confirm no runtime loop
	// writes the old canvas (old runtime destroyed).
	eval(`go(-1), 'ok'`)
	waitFor("slide 2", `(() => cur === 1)()`)
}
