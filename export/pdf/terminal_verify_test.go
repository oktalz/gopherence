package pdf

// Manual verification: a viewer tab watching a terminal that another client
// runs receives the batched "lines" broadcast and shows every line in order.
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestTerminalBroadcastVerify -v

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestTerminalBroadcastVerify(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	id := apiJSON(t, "POST", base+"/api/slide", map[string]any{
		"title": "verify-term",
		"elements": []map[string]any{{
			"id": "term1", "type": "terminal",
			"position":  map[string]int{"x": 50, "y": 50},
			"size":      map[string]int{"w": 1000, "h": 600},
			"transform": map[string]any{"scale": map[string]int{"x": 1, "y": 1}, "rotate": 0, "skew": map[string]int{"x": 0, "y": 0}},
			"align":     map[string]string{"h": "left", "v": "top"},
			"z":         1,
			"content":   map[string]any{"command": "echo hi"},
		}},
	})["id"].(string)
	order := apiJSON(t, "GET", base+"/api/deck", nil)["slides"].([]any)
	idx := 0
	for i, s := range order {
		if s == id {
			idx = i + 1
		}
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
	if _, err := b.cdp.call(ctx, sid, "Page.navigate", map[string]any{"url": fmt.Sprintf("%s/#%d", base, idx)}); err != nil {
		t.Fatal(err)
	}
	waitFor := func(desc, expr string) string {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			v, err := cdpEval(ctx, b, sid, expr)
			if err == nil && v == "true" {
				return v
			}
			if time.Now().After(deadline) {
				t.Fatalf("timeout waiting for %s (last=%q err=%v)", desc, v, err)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	waitFor("terminal box", fmt.Sprintf(`!!document.querySelector('.slide-canvas[data-slide-id=%q] .el-terminal-box[data-el-id="term1"] .el-terminal-out')`, id))
	time.Sleep(1500 * time.Millisecond) // SSE subscription settles

	// Count DOM mutations to the output div while the run streams.
	_, err = cdpEval(ctx, b, sid, fmt.Sprintf(`(() => {
		const out = document.querySelector('.slide-canvas[data-slide-id=%q] .el-terminal-box[data-el-id="term1"] .el-terminal-out');
		window.__muts = 0;
		new MutationObserver(r => { window.__muts += r.length; }).observe(out, { childList: true });
		window.__out = out;
		window.__batches = 0; window.__batchedLines = 0;
		const orig = appendTerminalLines;
		appendTerminalLines = function (box, lines) { window.__batches++; window.__batchedLines += lines.length; return orig(box, lines); };
		return true;
	})()`, id))
	if err != nil {
		t.Fatal(err)
	}

	const n = 2000
	body, _ := json.Marshal(map[string]any{
		"command": fmt.Sprintf(`i=0; while [ $i -lt %d ]; do echo "line $i"; i=$((i+1)); done`, n),
		"slideId": id, "elId": "term1",
	})
	resp, err := http.Post(base+"/api/terminal/run", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	waitFor("all lines shown", fmt.Sprintf(`(() => { const k = window.__out.children; return k.length >= %d && k[0].textContent === 'line 0' && k[%d].textContent === 'line %d'; })()`, n, n-1, n-1))
	v, _ := cdpEval(ctx, b, sid, `JSON.stringify({ children: window.__out.children.length, mutations: window.__muts, batches: window.__batches, batchedLines: window.__batchedLines })`)
	t.Logf("viewer terminal: %s", v)
	var r struct{ Batches, BatchedLines int }
	_ = json.Unmarshal([]byte(v), &r)
	if r.Batches == 0 || r.BatchedLines != n || r.Batches > n/10 {
		t.Fatalf("expected the lines broadcast to arrive batched (all %d lines, few batches): %s", n, v)
	}
}
