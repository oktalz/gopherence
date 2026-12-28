package pdf

// Temporary manual verification harness for the editor-side perf work
// (PLAN-optim #6/#7/#8). Drives a live editor tab in headless Chrome over the
// package's own CDP client and asserts that rail thumbs are reused (not
// rebuilt) on remote single-slide edits, and that inspector geometry input
// patches the element node in place. Run with:
//
//	GOPHERENCE_VERIFY_URL=http://localhost:8099 go test ./export/pdf -run TestEditorPerfVerify -v
//
// Skipped unless GOPHERENCE_VERIFY_URL is set. Not meant for CI; delete freely.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func cdpEval(ctx context.Context, b *browser, sessionID, expr string) (string, error) {
	res, err := b.cdp.call(ctx, sessionID, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
		"awaitPromise":  true,
	})
	if err != nil {
		return "", err
	}
	var out struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", err
	}
	if out.ExceptionDetails != nil {
		desc := out.ExceptionDetails.Text
		if out.ExceptionDetails.Exception != nil {
			desc += ": " + out.ExceptionDetails.Exception.Description
		}
		return "", fmt.Errorf("js exception: %s", desc)
	}
	v := string(out.Result.Value)
	// JS string results come back as JSON-encoded strings; unwrap them so
	// callers can match on the raw content.
	if len(v) >= 2 && v[0] == '"' {
		if uq, err := strconv.Unquote(v); err == nil {
			v = uq
		}
	}
	return v, nil
}

func apiJSON(t *testing.T, method, url string, body any) map[string]any {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, url, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// Distinct origin so the editor tab does NOT suppress the SSE echo.
	req.Header.Set("X-Slides-Origin", "go-verify")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%s %s: status %d: %s", method, url, resp.StatusCode, b)
	}
	var m map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatalf("%s %s decode: %v", method, url, err)
	}
	return m
}

func TestEditorPerfVerify(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	// Ensure at least two slides exist before the editor boots.
	mkSlide := func(title string) string {
		m := apiJSON(t, "POST", base+"/api/slide", map[string]any{
			"title": title,
			"elements": []map[string]any{{
				"id": "e1", "type": "text",
				"position":  map[string]int{"x": 100, "y": 100},
				"size":      map[string]int{"w": 400, "h": 100},
				"transform": map[string]any{"scale": map[string]int{"x": 1, "y": 1}, "rotate": 0, "skew": map[string]int{"x": 0, "y": 0}},
				"align":     map[string]string{"h": "left", "v": "top"},
				"z":         1,
				"content":   map[string]string{"markdown": "hello " + title},
			}},
		})
		return m["id"].(string)
	}
	idA := mkSlide("verify-A")
	idB := mkSlide("verify-B")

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
		t.Fatalf("Page.enable: %v", err)
	}
	// In --no-admin mode boot blocks on an email prompt unless one is stored.
	_, err = b.cdp.call(ctx, sessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
		"source": `try { localStorage.setItem('slides.email', 'verify@example.com'); } catch {}`,
	})
	if err != nil {
		t.Fatalf("seed localStorage: %v", err)
	}
	if _, err := b.cdp.call(ctx, sessionID, "Page.navigate", map[string]any{"url": base + "/editor"}); err != nil {
		t.Fatalf("navigate: %v", err)
	}

	// Wait for boot: rail painted and a slide loaded.
	waitFor := func(desc, expr string) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			v, err := cdpEval(ctx, b, sessionID, expr)
			if err == nil && v == "true" {
				return
			}
			if time.Now().After(deadline) {
				diag, derr := cdpEval(ctx, b, sessionID, `(() => { try {
					return JSON.stringify({
						ready: document.readyState,
						href: location.href,
						thumbs: document.querySelectorAll('#rail-list .thumb').length,
						hasState: (() => { try { return typeof state; } catch (e) { return 'err:' + e.message; } })(),
						current: (() => { try { return state.currentID; } catch { return null; } })(),
						bodyHead: (document.body && document.body.innerText || '').slice(0, 200),
					});
				} catch (e) { return 'diag fail: ' + e.message; } })()`)
				t.Fatalf("timeout waiting for %s (last=%q err=%v)\ndiag: %s (err %v)", desc, v, err, diag, derr)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	// state is a top-level const (global lexical scope, not a window prop).
	waitFor("editor boot", `(() => { try { return !!(state.currentSlide && document.querySelectorAll('#rail-list .thumb').length >= 2); } catch { return false; } })()`)

	// --- #6/#8: mark slide A's thumb + frame, remotely edit slide B, then
	// check A's nodes were reused (not rebuilt) and B's label updated.
	_, err = cdpEval(ctx, b, sessionID, fmt.Sprintf(`(() => {
		const t = document.querySelector('#rail-list .thumb[data-id="%s"]');
		t._verifyMark = 1;
		t.querySelector('.thumb-frame')._verifyMark = 1;
		return true;
	})()`, idA))
	if err != nil {
		t.Fatalf("mark thumb A: %v", err)
	}

	slB := apiJSON(t, "GET", base+"/api/slide?id="+idB, nil)
	slB["title"] = "verify-B-renamed"
	req, _ := http.NewRequest("PUT", base+"/api/slide?id="+idB, func() io.Reader { b, _ := json.Marshal(slB); return bytes.NewReader(b) }())
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Slides-Origin", "go-verify")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PUT slide B: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT slide B: %v", resp.Status)
	}

	waitFor("remote edit applied to rail", fmt.Sprintf(
		`(() => { const l = document.querySelector('#rail-list .thumb[data-id="%s"] .thumb-label'); return !!l && l.textContent === 'verify-B-renamed'; })()`, idB))

	v, err := cdpEval(ctx, b, sessionID, fmt.Sprintf(`(() => {
		const t = document.querySelector('#rail-list .thumb[data-id="%s"]');
		return JSON.stringify({
			thumbReused: t._verifyMark === 1,
			frameReused: t.querySelector('.thumb-frame')._verifyMark === 1,
			thumbCount: document.querySelectorAll('#rail-list .thumb').length,
		});
	})()`, idA))
	if err != nil {
		t.Fatalf("check thumb A reuse: %v", err)
	}
	t.Logf("#6/#8 rail reuse after remote edit of B: %s", v)
	if !strings.Contains(v, `"thumbReused":true`) || !strings.Contains(v, `"frameReused":true`) {
		t.Errorf("slide A's thumb was rebuilt on a remote edit of slide B: %s", v)
	}

	// --- #8: delegated click — select slide B by clicking its thumb.
	_, err = cdpEval(ctx, b, sessionID, fmt.Sprintf(
		`document.querySelector('#rail-list .thumb[data-id="%s"] .thumb-frame').click(); true`, idB))
	if err != nil {
		t.Fatalf("click thumb B: %v", err)
	}
	waitFor("thumb B becomes active via delegated click", fmt.Sprintf(
		`(() => { const t = document.querySelector('#rail-list .thumb[data-id="%s"]'); return !!t && t.classList.contains('active') && state.currentID === '%s'; })()`, idB, idB))

	// --- #7: inspector keystroke patches the node in place.
	v, err = cdpEval(ctx, b, sessionID, `(async () => {
		const el = state.currentSlide.elements[0];
		state.selectedIDs = new Set([el.id]);
		state.selectedElID = el.id;
		renderCanvas();
		renderInspector();
		const node = document.querySelector('#canvas-scaler .el[data-id="' + el.id + '"]');
		node._verifyMark = 7;
		const x = document.getElementById('i-x');
		x.value = '333';
		x.dispatchEvent(new Event('input', { bubbles: true }));
		const node2 = document.querySelector('#canvas-scaler .el[data-id="' + el.id + '"]');
		const handles = document.querySelector('#canvas-scaler [data-handles]');
		return JSON.stringify({
			left: node2.style.left,
			nodeReused: node2._verifyMark === 7,
			modelX: el.position.x,
			handlesPresent: !!handles,
			handlesLeft: handles ? handles.style.left : '',
			dirty: state.dirty,
		});
	})()`)
	if err != nil {
		t.Fatalf("#7 inspector patch: %v", err)
	}
	t.Logf("#7 inspector keystroke result: %s", v)
	for _, want := range []string{`"left":"333px"`, `"nodeReused":true`, `"modelX":333`, `"handlesPresent":true`, `"handlesLeft":"333px"`} {
		if !strings.Contains(v, want) {
			t.Errorf("#7: missing %s in %s", want, v)
		}
	}

	// change/blur does the full rebuild (node replaced, geometry kept).
	v, err = cdpEval(ctx, b, sessionID, `(() => {
		const x = document.getElementById('i-x');
		x.dispatchEvent(new Event('change', { bubbles: true }));
		const el = state.currentSlide.elements[0];
		const node = document.querySelector('#canvas-scaler .el[data-id="' + el.id + '"]');
		return JSON.stringify({ left: node.style.left, rebuilt: node._verifyMark !== 7 });
	})()`)
	if err != nil {
		t.Fatalf("#7 change rebuild: %v", err)
	}
	t.Logf("#7 change/blur full rebuild: %s", v)
	for _, want := range []string{`"left":"333px"`, `"rebuilt":true`} {
		if !strings.Contains(v, want) {
			t.Errorf("#7 change: missing %s in %s", want, v)
		}
	}
}
