package pdf

// Manual verification of terminal recording ("take") elements in the live
// viewer: the gotake player mounts from the vendored scripts under the CSP,
// is scaled into the element box, plays, is stopped when the slide is left
// and resumes on return, and does not swallow slide navigation keys. Run
// against a private server whose deck has assets/demo.take:
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestTakeVerify -v
//
// GOPHERENCE_VERIFY_SHOTS=<dir> also saves screenshots. Skipped unless
// GOPHERENCE_VERIFY_URL is set.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestTakeVerify(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	shots := environment.Getenv("VERIFY_SHOTS")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	el := func(id, typ string, x, y, w, h int, content map[string]any) map[string]any {
		return map[string]any{
			"id": id, "type": typ,
			"position":  map[string]int{"x": x, "y": y},
			"size":      map[string]int{"w": w, "h": h},
			"transform": map[string]any{"scale": map[string]int{"x": 1, "y": 1}, "rotate": 0, "skew": map[string]int{"x": 0, "y": 0}},
			"align":     map[string]string{"h": "left", "v": "top"},
			"z":         1,
			"content":   content,
		}
	}
	// Centered elements emit text-align:center, which must not reach the terminal rows.
	centered := func(e map[string]any) map[string]any {
		e["align"] = map[string]string{"h": "center", "v": "middle"}
		return e
	}
	takeSlide := apiJSON(t, "POST", base+"/api/slide", map[string]any{
		"title": "take",
		"elements": []map[string]any{
			el("t1", "text", 60, 20, 1800, 100, map[string]any{"markdown": "# Recording", "color": "#222"}),
			centered(el("rec", "take", 160, 140, 1600, 900, map[string]any{"src": "demo.take", "poster": "6", "speed": 2})),
		},
	})
	apiJSON(t, "POST", base+"/api/slide", map[string]any{
		"title":    "after",
		"elements": []map[string]any{el("t2", "text", 100, 100, 800, 200, map[string]any{"markdown": "next slide"})},
	})

	// Print and the editor endpoint get the poster without any JS.
	resp, err := http.Get(base + "/print")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(body), `class="el-take-poster" alt="" src="data:image/svg+xml;base64,`) {
		t.Error("/print: no inline poster")
	}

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
	_, err = b.cdp.call(ctx, sessionID, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 720, "deviceScaleFactor": 1, "mobile": false,
	})
	if err != nil {
		t.Fatalf("viewport: %v", err)
	}
	// Collect CSP violations and errors the page reports.
	_, err = b.cdp.call(ctx, sessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": `window.__errs = [];
			document.addEventListener('securitypolicyviolation', e => __errs.push('csp: ' + e.violatedDirective + ' ' + e.blockedURI));
			window.addEventListener('error', e => __errs.push('error: ' + e.message));`,
	})
	if err != nil {
		t.Fatal(err)
	}
	takeNum := slideNumber(t, base, func(id, _ string) bool { return id == takeSlide["id"] })
	if _, err := b.cdp.call(ctx, sessionID, "Page.navigate", map[string]any{"url": fmt.Sprintf("%s/#%d", base, takeNum)}); err != nil {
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
				t.Fatalf("timeout waiting for %s; errs=%s", desc, eval(`JSON.stringify(window.__errs)`))
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	shot := func(name string) {
		if shots == "" {
			return
		}
		png, err := b.screenshot(ctx, sessionID, "png", 0)
		if err != nil {
			t.Fatalf("screenshot: %v", err)
		}
		_ = os.WriteFile(filepath.Join(shots, name), png, 0o644)
	}
	key := func(k, code string, vk int) {
		for _, typ := range []string{"keyDown", "keyUp"} {
			_, err := b.cdp.call(ctx, sessionID, "Input.dispatchKeyEvent", map[string]any{
				"type": typ, "key": k, "code": code, "windowsVirtualKeyCode": vk,
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	const player = `document.querySelector('.scaler-active .el-take-player').__take`

	waitFor("player mounted", `!!document.querySelector('.scaler-active .el-take.take-ready')`)
	geom := eval(`(() => {
		const host = document.querySelector('.scaler-active .el-take-player');
		const r = host.getBoundingClientRect(), g = host.querySelector('.xterm-screen').getBoundingClientRect();
		const p = ` + player + `;
		return JSON.stringify({
			terminal: typeof window.Terminal, cols: p.term.cols, rows: p.term.rows, time: p.time, scale: p._scale,
			box: [r.left, r.top, r.width, r.height].map(Math.round),
			screen: [g.left, g.top, g.width, g.height].map(Math.round),
			poster: getComputedStyle(document.querySelector('.scaler-active .el-take-poster')).visibility,
			rowAlign: getComputedStyle(host.querySelector('.xterm-rows')).textAlign,
		});
	})()`)
	t.Logf("mounted: %s", geom)
	if !strings.Contains(geom, `"terminal":"function"`) || !strings.Contains(geom, `"cols":143`) {
		t.Errorf("xterm not loaded or wrong size: %s", geom)
	}
	if !strings.Contains(geom, `"rowAlign":"left"`) {
		t.Errorf("terminal rows inherit the element's alignment: %s", geom)
	}
	if !strings.Contains(geom, `"poster":"hidden"`) {
		t.Errorf("poster should hide once the player is ready: %s", geom)
	}
	// fit: 'contain': the player fills the box, the scaled terminal screen sits
	// inside the player's viewport and fills it on one axis (minus padding).
	v := eval(`(() => {
		const host = document.querySelector('.scaler-active .el-take-player');
		const r = host.getBoundingClientRect(), pr = host.querySelector('.gotake').getBoundingClientRect();
		const v = host.querySelector('.gotake-viewport').getBoundingClientRect();
		const g = host.querySelector('.xterm-screen').getBoundingClientRect();
		const filled = Math.abs(pr.width - r.width) < 2 && Math.abs(pr.height - r.height) < 2;
		const inside = g.left >= v.left - 1 && g.top >= v.top - 1 && g.right <= v.right + 1 && g.bottom <= v.bottom + 1;
		const touches = g.width > v.width * 0.9 || g.height > v.height * 0.85;
		return filled && inside && touches;
	})()`)
	if v != "true" {
		t.Errorf("player not contained in the element box: %s", geom)
	}
	shot("take-1-poster.png")

	// Play via the player's own overlay button, as a presenter would.
	eval(`document.querySelector('.scaler-active .gotake-overlay').click(), true`)
	waitFor("playing", player+`.playing && `+player+`.time > 1`)
	if v := eval(`document.activeElement && document.activeElement.closest && !!document.activeElement.closest('.gotake')`); v != "false" {
		t.Error("player kept focus; slide navigation keys would be swallowed")
	}
	time.Sleep(1500 * time.Millisecond)
	shot("take-2-playing.png")
	tLeft := eval(player + `.time`)

	// Leaving the slide stops the player; arrow keys still navigate.
	key("ArrowRight", "ArrowRight", 39)
	// the "after" slide was created right after the take slide
	waitFor("next slide", fmt.Sprintf("location.hash.startsWith('#%d')", takeNum+1))
	waitFor("old player disposed", `!document.querySelector('.el-take-player')`)

	key("ArrowLeft", "ArrowLeft", 37)
	waitFor("back on the take slide", fmt.Sprintf("location.hash.startsWith('#%d') && !!document.querySelector('.scaler-active .el-take.take-ready')", takeNum))
	resumed := eval(fmt.Sprintf(`(() => { const p = %s; return JSON.stringify({t: p.time, playing: p.playing, left: %s}); })()`, player, tLeft))
	t.Logf("resumed: %s", resumed)
	if !strings.Contains(resumed, `"playing":true`) {
		t.Errorf("recording should continue playing on return: %s", resumed)
	}

	if errs := eval(`JSON.stringify(window.__errs)`); errs != "[]" {
		t.Errorf("page errors: %s", errs)
	}
}

// TestTakeVerifyShots screenshots the editor canvas and /print, which show
// the server-rendered poster instead of the player. Run after TestTakeVerify.
func TestTakeVerifyShots(t *testing.T) {
	base, shots := environment.Getenv("VERIFY_URL"), environment.Getenv("VERIFY_SHOTS")
	if base == "" || shots == "" {
		t.Skip("GOPHERENCE_VERIFY_URL / GOPHERENCE_VERIFY_SHOTS not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	b, err := launchBrowser(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	// The editor opens slide #N; earlier verify tests may have added slides first.
	editorPath := fmt.Sprintf("/editor#%d", slideNumber(t, base, func(_, title string) bool { return title == "take" }))
	for _, page := range []struct{ path, ready, name string }{
		{editorPath, `!!document.querySelector('#canvas-scaler .el-take img') && document.querySelector('#canvas-scaler .el-take img').complete`, "take-3-editor.png"},
		{"/print", `!!document.querySelector('.el-take-poster') && document.querySelector('.el-take-poster').complete`, "take-4-print.png"},
	} {
		targetID, sessionID, err := b.newPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = b.cdp.call(ctx, sessionID, "Page.enable", nil)
		_, _ = b.cdp.call(ctx, sessionID, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": 1600, "height": 900, "deviceScaleFactor": 1, "mobile": false,
		})
		_, _ = b.cdp.call(ctx, sessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
			"source": `try { localStorage.setItem('slides.email', 'verify@example.com'); } catch {}`,
		})
		if _, err := b.cdp.call(ctx, sessionID, "Page.navigate", map[string]any{"url": base + page.path}); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(20 * time.Second)
		for {
			if v, _ := cdpEval(ctx, b, sessionID, page.ready); v == "true" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: not ready", page.path)
			}
			time.Sleep(200 * time.Millisecond)
		}
		time.Sleep(500 * time.Millisecond)
		png, err := b.screenshot(ctx, sessionID, "png", 0)
		if err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(shots, page.name), png, 0o644)
		b.closePage(targetID)
	}
}

// TestTakeVerifyMarkers drives the editor inspector of a recording with
// markers (assets/markers.take): the start/stop/poster fields offer the
// markers, picking one stores its label and re-renders the poster, and an
// unknown label is flagged.
func TestTakeVerifyMarkers(t *testing.T) {
	base, shots := environment.Getenv("VERIFY_URL"), environment.Getenv("VERIFY_SHOTS")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	sl := apiJSON(t, "POST", base+"/api/slide", map[string]any{
		"title": "markers",
		"elements": []map[string]any{{
			"id": "mrec", "type": "take",
			"position":  map[string]int{"x": 160, "y": 140},
			"size":      map[string]int{"w": 1600, "h": 900},
			"transform": map[string]any{"scale": map[string]int{"x": 1, "y": 1}, "rotate": 0, "skew": map[string]int{"x": 0, "y": 0}},
			"align":     map[string]string{"h": "left", "v": "top"},
			"z":         1,
			"content":   map[string]any{"src": "markers.take"},
		}},
	})
	slideID := sl["id"].(string)

	b, err := launchBrowser(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	targetID, sessionID, err := b.newPage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer b.closePage(targetID)
	_, _ = b.cdp.call(ctx, sessionID, "Page.enable", nil)
	_, _ = b.cdp.call(ctx, sessionID, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1600, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	})
	_, _ = b.cdp.call(ctx, sessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": `try { localStorage.setItem('slides.email', 'verify@example.com'); } catch {}`,
	})
	if _, err := b.cdp.call(ctx, sessionID, "Page.navigate", map[string]any{"url": base + "/editor"}); err != nil {
		t.Fatal(err)
	}
	eval := func(expr string) string {
		t.Helper()
		v, err := cdpEval(ctx, b, sessionID, expr)
		if err != nil {
			t.Fatalf("eval: %v", err)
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
				diag, _ := cdpEval(ctx, b, sessionID, `JSON.stringify({
					sel: [...state.selectedIDs], src: !!document.getElementById('c-src'),
					srcVal: document.getElementById('c-src') && document.getElementById('c-src').value,
					pick: !!document.getElementById('c-poster-marker'),
					hidden: document.getElementById('c-poster-marker') && document.getElementById('c-poster-marker').hidden,
					hint: document.getElementById('c-take-markers-hint') && document.getElementById('c-take-markers-hint').textContent,
					labels: takeMarkerLabels })`)
				t.Fatalf("timeout waiting for %s; %s", desc, diag)
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	waitFor("editor boot", `(() => { try { return !!state.currentSlide; } catch { return false; } })()`)
	eval(fmt.Sprintf(`(document.querySelector('#rail-list .thumb[data-id="%s"]').click(), true)`, slideID))
	waitFor("slide open", fmt.Sprintf(`state.currentSlide && state.currentSlide.id === %q && !!document.querySelector('#canvas-scaler .el-take')`, slideID))
	eval(`(selectOnly('mrec'), renderInspector(), true)`)
	waitFor("markers loaded", `!!document.getElementById('c-poster-marker') && !document.getElementById('c-poster-marker').hidden`)

	opts := eval(`JSON.stringify([...document.getElementById('c-start-at-marker').options].map(o => o.value + '|' + o.text))`)
	t.Logf("options: %s  hint: %s", opts, eval(`document.getElementById('c-take-markers-hint').textContent`))
	for _, want := range []string{`contexts|contexts`, `switch|switch`, `error toast|error toast`} {
		if !strings.Contains(opts, want) {
			t.Errorf("marker select lacks %s: %s", want, opts)
		}
	}

	// Pick "switch" as the poster.
	eval(`(() => { const s = document.getElementById('c-poster-marker'); s.value = 'switch'; s.dispatchEvent(new Event('change')); return true; })()`)
	got := eval(`JSON.stringify({poster: state.currentSlide.elements.find(e => e.id === 'mrec').content.poster,
		field: document.getElementById('c-poster').value, sel: document.getElementById('c-poster-marker').value})`)
	if got != `{"poster":"switch","field":"switch","sel":""}` {
		t.Errorf("after picking a marker: %s", got)
	}
	waitFor("canvas poster uses the marker", `(() => { const i = document.querySelector('#canvas-scaler .el-take img'); return !!i && i.src.includes('poster=switch') && i.complete && i.naturalWidth > 0; })()`)

	// Unknown label is flagged, a number or a real marker is not.
	flag := func(v string) string {
		return eval(fmt.Sprintf(`(() => { const f = document.getElementById('c-stop-at'); f.value = %q; f.dispatchEvent(new Event('input')); return f.style.outline ? 'bad' : 'ok'; })()`, v))
	}
	for v, want := range map[string]string{"nope": "bad", "12.5": "ok", "0:14.8": "ok", "1:02:03": "ok", "1:": "bad", "Error Toast": "ok", "": "ok"} {
		if got := flag(v); got != want {
			t.Errorf("stop at %q: %s, want %s", v, got, want)
		}
	}
	if shots != "" {
		eval(`(() => { const f = document.getElementById('c-stop-at'); f.value = 'nope'; f.dispatchEvent(new Event('input'));
			document.getElementById('c-poster').scrollIntoView({block: 'center'}); return true; })()`)
		time.Sleep(300 * time.Millisecond)
		if png, err := b.screenshot(ctx, sessionID, "png", 0); err == nil {
			_ = os.WriteFile(filepath.Join(shots, "take-5-markers.png"), png, 0o644)
		}
	}
}

// TestTakeVerifyCast plays asciinema recordings: assets/v2.cast (asciicast
// v2, absolute times) and assets/v3.cast (v3, relative times, a "deploy"
// marker added with gotake marker -at 10). Each gets a slide with the marker (v3) or 10s (v2) as
// start point; the viewer must load it at the header's size and play.
func TestTakeVerifyCast(t *testing.T) {
	base, shots := environment.Getenv("VERIFY_URL"), environment.Getenv("VERIFY_SHOTS")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	for _, f := range []string{"v2.cast", "v3.cast"} {
		resp, err := http.Get(base + "/api/take/poster?src=" + f + "&poster=30")
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s poster: %v %v", f, err, resp)
		}
		_ = resp.Body.Close()
	}
	info := apiJSON(t, "GET", base+"/api/take/info?src=v3.cast", nil)
	// gotake marker -at 10 snaps to the event boundary before 10s
	if fmt.Sprint(info["markers"]) != "[map[label:deploy t:9.484007]]" {
		t.Errorf("v3 markers: %v", info["markers"])
	}

	ids := map[string]string{}
	// v2 uses minutes:seconds for both times, v3 a marker and plain seconds.
	for f, tm := range map[string][2]string{"v2.cast": {"0:10", "0:30"}, "v3.cast": {"deploy", "30"}} {
		sl := apiJSON(t, "POST", base+"/api/slide", map[string]any{
			"title": f,
			"elements": []map[string]any{{
				"id": "cast", "type": "take",
				"position":  map[string]int{"x": 60, "y": 60},
				"size":      map[string]int{"w": 1800, "h": 960},
				"transform": map[string]any{"scale": map[string]int{"x": 1, "y": 1}, "rotate": 0, "skew": map[string]int{"x": 0, "y": 0}},
				"align":     map[string]string{"h": "left", "v": "top"},
				"z":         1,
				"content":   map[string]any{"src": f, "startAt": tm[0], "poster": tm[1]},
			}},
		})
		ids[f] = sl["id"].(string)
	}

	b, err := launchBrowser(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for f, id := range ids {
		idx := slideNumber(t, base, func(sid, _ string) bool { return sid == id })
		targetID, sessionID, err := b.newPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = b.cdp.call(ctx, sessionID, "Page.enable", nil)
		_, _ = b.cdp.call(ctx, sessionID, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": 1280, "height": 720, "deviceScaleFactor": 1, "mobile": false,
		})
		if _, err := b.cdp.call(ctx, sessionID, "Page.navigate", map[string]any{"url": fmt.Sprintf("%s/#%d", base, idx)}); err != nil {
			t.Fatal(err)
		}
		const player = `document.querySelector('.scaler-active .el-take-player').__take`
		check := func(desc, expr string) {
			t.Helper()
			deadline := time.Now().Add(20 * time.Second)
			for {
				if v, err := cdpEval(ctx, b, sessionID, expr); err == nil && v == "true" {
					return
				}
				if time.Now().After(deadline) {
					v, _ := cdpEval(ctx, b, sessionID, `(() => { const h = document.querySelector('.scaler-active .el-take-player');
						return h ? h.innerText.slice(0, 200) + ' ready=' + !!document.querySelector('.take-ready') : 'no host'; })()`)
					t.Fatalf("%s: timeout waiting for %s (%s)", f, desc, v)
				}
				time.Sleep(150 * time.Millisecond)
			}
		}
		check("player ready", `!!document.querySelector('.scaler-active .el-take.take-ready')`)
		check("terminal size from header", player+`.term.cols === 229 && `+player+`.term.rows === 61`)
		check("poster frame shown", player+`.time === 30`)
		v, _ := cdpEval(ctx, b, sessionID, `(document.querySelector('.scaler-active .gotake-overlay').click(), true)`)
		_ = v
		// play() from the poster continues at 30s; seek to the start point first
		// the way the run key does, then check it plays from there.
		_, _ = cdpEval(ctx, b, sessionID, `(() => { const p = `+player+`; p.pause(); p.seek(p.startTime()); p.play(); return true; })()`)
		check("plays from the start point", player+`.playing && `+player+`.time >= `+player+`.startTime() && `+player+`.time < `+player+`.startTime() + 5`)
		time.Sleep(1500 * time.Millisecond)
		got, _ := cdpEval(ctx, b, sessionID, `JSON.stringify({t: `+player+`.time, dur: `+player+`.duration, start: `+player+`.startTime()})`)
		t.Logf("%s: %s", f, got)
		if shots != "" {
			if png, err := b.screenshot(ctx, sessionID, "png", 0); err == nil {
				_ = os.WriteFile(filepath.Join(shots, "take-cast-"+strings.TrimSuffix(f, ".cast")+".png"), png, 0o644)
			}
		}
		b.closePage(targetID)
	}
}

// TestTakeVerifyFit clicks "Fit height to recording" in the editor for two
// recordings (one with the control bar, one without), lets the editor
// autosave, then checks in the viewer that each terminal fills its player
// both ways: no empty bands left or right, above or below.
func TestTakeVerifyFit(t *testing.T) {
	base, shots := environment.Getenv("VERIFY_URL"), environment.Getenv("VERIFY_SHOTS")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	takeEl := func(id string, x, y, w, h int, content map[string]any) map[string]any {
		return map[string]any{
			"id": id, "type": "take",
			"position":  map[string]int{"x": x, "y": y},
			"size":      map[string]int{"w": w, "h": h},
			"transform": map[string]any{"scale": map[string]int{"x": 1, "y": 1}, "rotate": 0, "skew": map[string]int{"x": 0, "y": 0}},
			"align":     map[string]string{"h": "left", "v": "top"},
			"z":         1,
			"content":   content,
		}
	}
	sl := apiJSON(t, "POST", base+"/api/slide", map[string]any{
		"title": "fit",
		"elements": []map[string]any{
			takeEl("fitA", 40, 40, 1100, 1000, map[string]any{"src": "markers.take", "poster": "contexts"}),
			takeEl("fitB", 1180, 40, 700, 300, map[string]any{"src": "v2.cast", "poster": "0:30", "hideControls": true}),
		},
	})
	slideID := sl["id"].(string)

	b, err := launchBrowser(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	open := func(url string) string {
		_, sessionID, err := b.newPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = b.cdp.call(ctx, sessionID, "Page.enable", nil)
		_, _ = b.cdp.call(ctx, sessionID, "Emulation.setDeviceMetricsOverride", map[string]any{
			"width": 1600, "height": 900, "deviceScaleFactor": 1, "mobile": false,
		})
		_, _ = b.cdp.call(ctx, sessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
			"source": `try { localStorage.setItem('slides.email', 'verify@example.com'); } catch {}`,
		})
		if _, err := b.cdp.call(ctx, sessionID, "Page.navigate", map[string]any{"url": url}); err != nil {
			t.Fatal(err)
		}
		return sessionID
	}
	waitFor := func(sessionID, desc, expr string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			v, err := cdpEval(ctx, b, sessionID, expr)
			if err == nil && v == "true" {
				return
			}
			if time.Now().After(deadline) {
				msg, _ := cdpEval(ctx, b, sessionID, `(document.getElementById('c-take-fit-msg') || {}).textContent || ''`)
				t.Fatalf("timeout waiting for %s (last %q, err %v, msg %q)", desc, v, err, msg)
			}
			time.Sleep(150 * time.Millisecond)
		}
	}

	ed := open(base + "/editor")
	waitFor(ed, "editor boot", `(() => { try { return !!state.currentSlide; } catch { return false; } })()`)
	if _, err := cdpEval(ctx, b, ed, fmt.Sprintf(`(document.querySelector('#rail-list .thumb[data-id="%s"]').click(), true)`, slideID)); err != nil {
		t.Fatal(err)
	}
	waitFor(ed, "slide open", fmt.Sprintf(`state.currentSlide && state.currentSlide.id === %q`, slideID))
	sizes := map[string][2]any{}
	for _, id := range []string{"fitA", "fitB"} {
		before, _ := cdpEval(ctx, b, ed, fmt.Sprintf(`JSON.stringify(state.currentSlide.elements.find(e => e.id === %q).size)`, id))
		if _, err := cdpEval(ctx, b, ed, fmt.Sprintf(`(selectOnly(%q), renderInspector(), document.getElementById('c-take-fit').click(), true)`, id)); err != nil {
			t.Fatal(err)
		}
		waitFor(ed, id+" fitted", fmt.Sprintf(`(() => { const e = state.currentSlide.elements.find(e => e.id === %q); return e.lockRatio === true && JSON.stringify(e.size) !== %q; })()`, id, before))
		after, _ := cdpEval(ctx, b, ed, fmt.Sprintf(`JSON.stringify(state.currentSlide.elements.find(e => e.id === %q).size)`, id))
		t.Logf("%s: %s -> %s", id, before, after)
		sizes[id] = [2]any{before, after}
		if before[:strings.Index(before, ",")] != after[:strings.Index(after, ",")] {
			t.Errorf("%s: width changed: %s -> %s", id, before, after)
		}
	}
	waitFor(ed, "autosave", `state.dirty === false`)

	vw := open(fmt.Sprintf("%s/#%d", base, len(apiJSON(t, "GET", base+"/api/deck", nil)["slides"].([]any))))
	waitFor(vw, "players ready", `document.querySelectorAll('.scaler-active .el-take.take-ready').length === 2`)
	time.Sleep(300 * time.Millisecond)
	for _, id := range []string{"fitA", "fitB"} {
		v, err := cdpEval(ctx, b, vw, fmt.Sprintf(`(() => {
			const host = document.querySelector('.scaler-active .el-take[data-el-id=%q] .el-take-player');
			const v = host.querySelector('.gotake-viewport').getBoundingClientRect();
			const s = host.querySelector('.xterm-screen').getBoundingClientRect();
			const cs = getComputedStyle(host.querySelector('.gotake-viewport'));
			// slide px -> screen px for the viewport padding
			const k = v.width / host.querySelector('.gotake-viewport').offsetWidth;
			const padX = (parseFloat(cs.paddingLeft) + parseFloat(cs.paddingRight)) * k;
			const padY = (parseFloat(cs.paddingTop) + parseFloat(cs.paddingBottom)) * k;
			return JSON.stringify({ gapX: +(v.width - padX - s.width).toFixed(1), gapY: +(v.height - padY - s.height).toFixed(1) });
		})()`, id))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s viewer gaps: %s", id, v)
		var gaps struct{ GapX, GapY float64 }
		_ = json.Unmarshal([]byte(v), &gaps)
		if gaps.GapX > 2 || gaps.GapY > 2 {
			t.Errorf("%s: terminal does not fill the player: %s", id, v)
		}
	}
	if shots != "" {
		if png, err := b.screenshot(ctx, vw, "png", 0); err == nil {
			_ = os.WriteFile(filepath.Join(shots, "take-fit.png"), png, 0o644)
		}
	}
}

// slideNumber returns the 1-based position (as the viewer's and editor's #N
// use it) of the first slide in the deck for which match returns true.
func slideNumber(t *testing.T, base string, match func(id, title string) bool) int {
	t.Helper()
	resp, err := http.Get(base + "/api/slides")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var slides []struct{ ID, Title string }
	if err := json.NewDecoder(resp.Body).Decode(&slides); err != nil {
		t.Fatal(err)
	}
	for i, sl := range slides {
		if match(sl.ID, sl.Title) {
			return i + 1
		}
	}
	t.Fatal("slide not found in the deck")
	return 0
}
