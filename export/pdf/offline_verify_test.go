package pdf

// Manual verification of offline-ready mode (ui/static/offline-cache.js):
// viewer opened with ?preload caches the deck, the presenter picks the mode up
// from the viewer, and with the network cut both windows keep navigating
// (presenter drives, viewer follows over BroadcastChannel and vice versa),
// cached /assets/ images still render, and once the network is back the
// server receives the latest position.
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestOfflineModeVerify -v
//
// Use a deck with at least one /assets/ image (e.g. a copy of examples/all).

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestOfflineModeVerify(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	b, err := launchBrowser(ctx, "")
	if err != nil {
		t.Fatalf("launch chrome: %v", err)
	}
	defer b.Close()

	open := func(path string) string {
		targetID, sid, err := b.newPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { b.closePage(targetID) })
		for _, c := range []struct {
			m string
			p map[string]any
		}{
			{"Page.enable", nil},
			{"Network.enable", nil},
			{"Emulation.setDeviceMetricsOverride", map[string]any{"width": 1400, "height": 900, "deviceScaleFactor": 1, "mobile": false}},
			{"Page.navigate", map[string]any{"url": base + path}},
		} {
			if _, err := b.cdp.call(ctx, sid, c.m, c.p); err != nil {
				t.Fatalf("%s: %v", c.m, err)
			}
		}
		return sid
	}
	eval := func(sid, expr string) string {
		v, err := cdpEval(ctx, b, sid, expr)
		if err != nil {
			t.Fatalf("eval %q: %v", expr, err)
		}
		return v
	}
	waitFor := func(sid, what, expr string) {
		deadline := time.Now().Add(30 * time.Second)
		for {
			v, _ := cdpEval(ctx, b, sid, expr)
			if v == "true" {
				return
			}
			if time.Now().After(deadline) {
				badge, _ := cdpEval(ctx, b, sid, `(document.querySelector('.offline-badge')||{}).textContent||''`)
				t.Fatalf("timeout waiting for %s (badge %s)", what, badge)
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	setOffline := func(sid string, off bool) {
		_, err := b.cdp.call(ctx, sid, "Network.emulateNetworkConditions", map[string]any{
			"offline": off, "latency": 0, "downloadThroughput": -1, "uploadThroughput": -1,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	serverSlide := func() int {
		r, err := http.Get(base + "/api/slide/current")
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var st struct {
			Slide int `json:"slide"`
			Step  int `json:"step"`
		}
		_ = json.NewDecoder(r.Body).Decode(&st)
		return st.Slide
	}
	shot := func(sid, name string) {
		dir := environment.Getenv("VERIFY_SHOTS")
		if dir == "" {
			return
		}
		res, err := b.cdp.call(ctx, sid, "Page.captureScreenshot", map[string]any{"format": "png"})
		if err != nil {
			t.Logf("screenshot %s: %v", name, err)
			return
		}
		var out struct {
			Data []byte `json:"data"`
		}
		_ = json.Unmarshal(res, &out)
		_ = os.WriteFile(filepath.Join(dir, name), out.Data, 0o644)
	}
	const ready = `(() => { try { return SlidesOffline.active() && /^✓ offline-ready/.test(document.querySelector('.offline-badge').textContent); } catch { return false; } })()`

	viewer := open("/view?preload")
	waitFor(viewer, "viewer offline-ready", ready)
	t.Logf("viewer badge: %s", eval(viewer, `document.querySelector('.offline-badge').textContent`))

	// The presenter is opened without ?preload: it must pick the mode up
	// from the viewer tab.
	presenter := open("/presenter")
	waitFor(presenter, "presenter boot", `(() => { try { return !!deck && !!document.querySelector('#scaler .slide-canvas'); } catch { return false; } })()`)
	waitFor(presenter, "presenter offline-ready", ready)

	// A slide whose cached HTML carries a blob: asset.
	k := eval(viewer, `(async () => {
		for (let i = 0; i < slideIDs.length; i++) {
			const b = await SlidesOffline.getSlide(slideIDs[i]);
			if (/<img[^>]+src="blob:/.test(b.html)) return i;
		}
		return -1;
	})()`)
	idx, _ := strconv.Atoi(k)
	if idx < 0 {
		t.Fatal("no slide with a cached /assets/ image; use a deck that has one")
	}
	start := serverSlide()
	if start == idx {
		idx2 := (idx + 1) % 2
		eval(presenter, `broadcastGoto(`+strconv.Itoa(idx2)+`, 0, false)`)
		time.Sleep(time.Second)
		start = serverSlide()
	}
	t.Logf("image slide %d, server at %d", idx, start)

	setOffline(viewer, true)
	setOffline(presenter, true)

	// Presenter drives while offline.
	eval(presenter, `broadcastGoto(`+strconv.Itoa(idx)+`, 0, false)`)
	waitFor(presenter, "presenter moved offline", `cur === `+strconv.Itoa(idx)+` && !!document.querySelector('#scaler .slide-canvas')`)
	waitFor(viewer, "viewer followed offline", `cur === `+strconv.Itoa(idx)+` && !rendering`)
	imgs := eval(viewer, `(async () => {
		await new Promise(r => setTimeout(r, 500));
		const imgs = [...activeScaler.querySelectorAll('img')].filter(i => i.src.startsWith('blob:'));
		return JSON.stringify({ n: imgs.length, ok: imgs.every(i => i.complete && i.naturalWidth > 0), online: navigator.onLine });
	})()`)
	t.Logf("viewer images offline: %s", imgs)
	if !strings.Contains(imgs, `"ok":true`) || strings.Contains(imgs, `"n":0`) {
		t.Fatalf("cached images not rendered offline: %s", imgs)
	}
	shot(viewer, "offline-viewer.png")
	shot(presenter, "offline-presenter.png")

	// Viewer drives while offline: presenter follows.
	eval(viewer, `window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Home' }))`)
	waitFor(viewer, "viewer Home", `cur === 0 && !rendering`)
	eval(viewer, `(async () => { for (let i = 0; i < 40 && cur < 2; i++) { go(1); await new Promise(r => setTimeout(r, 150)); } })()`)
	want := eval(viewer, `cur`)
	waitFor(presenter, "presenter followed viewer", `cur === `+want)
	t.Logf("viewer drove offline to %s; presenter followed", want)

	// Presenter steps a few more slides offline.
	eval(presenter, `(async () => { for (let i = 0; i < 3; i++) { navNext(); await new Promise(r => setTimeout(r, 200)); } })()`)
	final := eval(presenter, `cur`)
	waitFor(viewer, "viewer followed presenter again", `cur === `+final)
	if got := serverSlide(); strconv.Itoa(got) == final {
		t.Fatalf("server already at %d while the browser was offline", got)
	}
	shot(presenter, "offline-presenter-badge.png")
	t.Logf("presenter badge offline: %s", eval(presenter, `document.querySelector('.offline-badge').textContent`))

	// Reconnect: the latest position reaches the server.
	setOffline(viewer, false)
	setOffline(presenter, false)
	deadline := time.Now().Add(15 * time.Second)
	for strconv.Itoa(serverSlide()) != final {
		if time.Now().After(deadline) {
			t.Fatalf("server never caught up: at %d, want %s", serverSlide(), final)
		}
		time.Sleep(250 * time.Millisecond)
	}
	time.Sleep(1500 * time.Millisecond)
	// The echo must not move either window.
	if v := eval(presenter, `cur`); v != final {
		t.Fatalf("presenter moved on reconnect: %s, want %s", v, final)
	}
	if v := eval(viewer, `cur`); v != final {
		t.Fatalf("viewer moved on reconnect: %s, want %s", v, final)
	}
	t.Logf("server caught up at %s; presenter badge: %s", final, eval(presenter, `document.querySelector('.offline-badge').textContent`))

	// O toggles the mode off in both tabs.
	eval(viewer, `window.dispatchEvent(new KeyboardEvent('keydown', { key: 'o' }))`)
	waitFor(presenter, "mode off synced", `!SlidesOffline.active()`)
	waitFor(viewer, "mode off", `!SlidesOffline.active() && sessionStorage.getItem('slides:offline') === null`)

	// Rebinding (editor Keys panel → localStorage, shared by both windows):
	// k now toggles, in the presenter too, and o no longer does.
	eval(viewer, `(() => { const b = SlidesKeybindings.load(); b.offline = ['k']; SlidesKeybindings.save(b); })()`)
	eval(presenter, `window.dispatchEvent(new KeyboardEvent('keydown', { key: 'o' }))`)
	time.Sleep(300 * time.Millisecond)
	if v := eval(viewer, `SlidesOffline.active()`); v != "false" {
		t.Fatal("o still toggles after rebinding to k")
	}
	eval(presenter, `window.dispatchEvent(new KeyboardEvent('keydown', { key: 'k' }))`)
	waitFor(viewer, "k toggled on from presenter", `SlidesOffline.active()`)
	eval(viewer, `window.dispatchEvent(new KeyboardEvent('keydown', { key: 'k' }))`)
	waitFor(presenter, "k toggled off from viewer", `!SlidesOffline.active()`)
	eval(viewer, `localStorage.removeItem('slides.keybindings')`)
}

// TestOfflineTerminalVerify: offline-ready mode caches terminal output. A run
// that finishes after the deck was cached refreshes both the cached output
// and the slide's baked HTML; offline, the terminal slide still shows it.
// Needs a deck with a terminal element (examples/all: slide terminal-code,
// element e-run) and a --no-admin server.
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestOfflineTerminalVerify -v
func TestOfflineTerminalVerify(t *testing.T) {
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
		{"Network.enable", nil},
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": 1400, "height": 900, "deviceScaleFactor": 1, "mobile": false}},
		{"Page.navigate", map[string]any{"url": base + "/view?preload"}},
	} {
		if _, err := b.cdp.call(ctx, sid, c.m, c.p); err != nil {
			t.Fatalf("%s: %v", c.m, err)
		}
	}
	eval := func(expr string) string {
		v, err := cdpEval(ctx, b, sid, expr)
		if err != nil {
			t.Fatalf("eval %q: %v", expr, err)
		}
		return v
	}
	waitFor := func(what, expr string) {
		deadline := time.Now().Add(30 * time.Second)
		for {
			if v, _ := cdpEval(ctx, b, sid, expr); v == "true" {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timeout waiting for %s", what)
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	waitFor("offline-ready", `(() => { try { return SlidesOffline.active() && /^✓ offline-ready/.test(document.querySelector('.offline-badge').textContent); } catch { return false; } })()`)
	if v := eval(`SlidesOffline.terminal('terminal-code', 'e-run') !== undefined`); v != "true" {
		t.Fatal("terminal output not fetched during preload")
	}
	idx := eval(`slideIDs.indexOf('terminal-code')`)
	if idx == "-1" {
		t.Fatal("deck has no terminal-code slide")
	}
	// Make sure we are not sitting on the terminal slide, so only the cache
	// (not the on-screen replay) can pick the run up.
	eval(`(() => { cur = slideIDs.indexOf('terminal-code') === 0 ? 1 : 0; return showCurrent({ instant: true }); })()`)

	marker := "offline-check-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	// Run from another client, the way an editor tab would.
	body := `{"command":"echo ` + marker + `","slideId":"terminal-code","elId":"e-run"}`
	req, _ := http.NewRequest(http.MethodPost, base+"/api/terminal/run", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", base)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("terminal run: HTTP %d", resp.StatusCode)
	}

	waitFor("cached output refreshed", `(() => { const r = SlidesOffline.terminal('terminal-code', 'e-run'); return !!r && JSON.stringify(r).includes('`+marker+`'); })()`)
	waitFor("cached slide HTML refreshed", `SlidesOffline.getSlide('terminal-code').then(b => b.html.includes('`+marker+`'))`)
	eval(`localStorage.removeItem('terminal:terminal-code:e-run')`)

	_, err = b.cdp.call(ctx, sid, "Network.emulateNetworkConditions", map[string]any{
		"offline": true, "latency": 0, "downloadThroughput": -1, "uploadThroughput": -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	eval(`(() => { cur = ` + idx + `; return showCurrent({ instant: true }); })()`)
	waitFor("terminal output shown offline", `(() => { const o = activeScaler.querySelector('.el-terminal-box[data-el-id="e-run"] .el-terminal-out'); return !!o && o.textContent.includes('`+marker+`'); })()`)
	t.Logf("offline terminal output: %s", eval(`activeScaler.querySelector('.el-terminal-box[data-el-id="e-run"] .el-terminal-out').textContent`))
}
