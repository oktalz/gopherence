package pdf

// Manual verification: presence keepalives that change nothing must not
// rebuild the avatar strip or the rail dots; a real change must.
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestPresenceVerify -v

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestPresenceVerify(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	ids := apiJSON(t, "GET", base+"/api/deck", nil)["slides"].([]any)
	if len(ids) < 2 {
		apiJSON(t, "POST", base+"/api/slide", map[string]any{"title": "presence-2", "elements": []any{}})
		ids = apiJSON(t, "GET", base+"/api/deck", nil)["slides"].([]any)
	}
	slideA, slideB := ids[0].(string), ids[1].(string)

	beat := func(slide, color string) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"sessionId": "peer-1", "color": color, "slideId": slide, "selection": []string{}})
		req, _ := http.NewRequest("POST", base+"/api/presence/heartbeat", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Slides-Username", "peer@example.com")
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode/100 != 2 {
			t.Fatalf("heartbeat: %v %v", err, resp)
		}
		resp.Body.Close()
	}

	// A previous run's peer may still be registered (120s TTL).
	if resp, err := http.Post(base+"/api/presence/leave", "application/json", bytes.NewReader([]byte(`{"sessionId":"peer-1"}`))); err == nil {
		resp.Body.Close()
	}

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
	if _, err := b.cdp.call(ctx, sid, "Page.enable", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := b.cdp.call(ctx, sid, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": `try { localStorage.setItem('slides.email', 'verify@example.com'); } catch {}`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.cdp.call(ctx, sid, "Page.navigate", map[string]any{"url": base + "/editor"}); err != nil {
		t.Fatal(err)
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
				t.Fatalf("timeout waiting for %s (last=%q err=%v)", desc, v, err)
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
	eval := func(expr string) string {
		t.Helper()
		v, err := cdpEval(ctx, b, sid, expr)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	waitFor("editor + presence boot", `(() => { try { return !!presence.me && !!state.currentSlide && document.querySelectorAll('#presence-strip .presence-avatar').length >= 1; } catch { return false; } })()`)

	beat(slideB, "#ff0000")
	waitFor("peer avatar + dot", fmt.Sprintf(`!!document.querySelector('#presence-strip .presence-avatar[data-sid="peer-1"]') && !!document.querySelector('.thumb[data-id=%q] .thumb-presence')`, slideB))

	// Mark nodes, count presence renders, then send identical keepalives.
	eval(fmt.Sprintf(`(() => {
		[...document.querySelectorAll('#presence-strip .presence-avatar')].forEach(n => n._mark = 1);
		document.querySelector('.thumb[data-id=%q] .thumb-presence')._mark = 1;
		window.__renders = 0;
		const orig = renderPresence;
		renderPresence = function () { window.__renders++; return orig.apply(this, arguments); };
		return true;
	})()`, slideB))
	for i := 0; i < 3; i++ {
		beat(slideB, "#ff0000")
	}
	waitFor("keepalives delivered", `window.__renders >= 3`)
	v := eval(fmt.Sprintf(`JSON.stringify({
		avatarsKept: [...document.querySelectorAll('#presence-strip .presence-avatar')].every(n => n._mark === 1),
		dotKept: document.querySelector('.thumb[data-id=%q] .thumb-presence')._mark === 1,
	})`, slideB))
	t.Logf("after identical keepalives: %s", v)
	if v != `{"avatarsKept":true,"dotKept":true}` {
		t.Fatalf("keepalive rebuilt presence nodes: %s", v)
	}

	// Peer moves to slide A (the one we're on) with a new colour.
	beat(slideA, "#00ff00")
	waitFor("dot moved", fmt.Sprintf(`!document.querySelector('.thumb[data-id=%q] .thumb-presence') && !!document.querySelector('.thumb[data-id=%q] .thumb-presence')`, slideB, slideA))
	v = eval(`(() => {
		const peer = document.querySelector('#presence-strip .presence-avatar[data-sid="peer-1"]');
		return JSON.stringify({ rebuilt: peer._mark !== 1, color: peer.style.background, other: peer.classList.contains('on-other-slide'), title: peer.title,
			selfFirst: document.querySelector('#presence-strip').firstElementChild.classList.contains('self') });
	})()`)
	t.Logf("after peer change: %s", v)
	if v != `{"rebuilt":true,"color":"rgb(0, 255, 0)","other":false,"title":"peer@example.com (this slide)","selfFirst":true}` {
		t.Fatalf("unexpected strip after change: %s", v)
	}
}
