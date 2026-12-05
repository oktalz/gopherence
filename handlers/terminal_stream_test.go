package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// countingRecorder counts Flush calls on top of httptest's recorder.
type countingRecorder struct {
	*httptest.ResponseRecorder
	flushes atomic.Int64
}

func (c *countingRecorder) Flush() { c.flushes.Add(1); c.ResponseRecorder.Flush() }

// A burst of output must reach the runner line-for-line, in order, but with
// far fewer flushes than lines; other tabs get the same lines batched into a
// handful of "lines" events followed by "run".
func TestRunTerminal_BatchesBursts(t *testing.T) {
	d := newTakeDeps(t)
	d.shutdownCtx = context.Background()
	d.subscribers = map[chan []byte]struct{}{}
	d.runs = map[string]TerminalRun{}
	sub := make(chan []byte, 4096)
	d.subscribers[sub] = struct{}{}

	const n = 3000
	body, _ := json.Marshal(map[string]any{
		"command": fmt.Sprintf(`i=0; while [ $i -lt %d ]; do echo "line $i"; i=$((i+1)); done; echo oops >&2`, n),
		"slideId": "s1", "elId": "t1",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/terminal/run", bytes.NewReader(body))
	rec := &countingRecorder{ResponseRecorder: httptest.NewRecorder()}
	d.runTerminal(rec, req)

	// Runner stream: every line as its own stdout event, in order, then done.
	var got []string
	for _, frame := range strings.Split(rec.Body.String(), "\n\n") {
		var ev, data string
		for _, l := range strings.Split(frame, "\n") {
			if v, ok := strings.CutPrefix(l, "event: "); ok {
				ev = v
			} else if v, ok := strings.CutPrefix(l, "data: "); ok {
				data = v
			}
		}
		switch ev {
		case "stdout", "stderr":
			var p struct{ Line string }
			if err := json.Unmarshal([]byte(data), &p); err != nil {
				t.Fatalf("bad frame %q: %v", frame, err)
			}
			got = append(got, ev+":"+p.Line)
		case "done":
			got = append(got, "done:"+data)
		}
	}
	if len(got) != n+2 || got[0] != "stdout:line 0" || got[n-1] != fmt.Sprintf("stdout:line %d", n-1) ||
		got[n] != "stderr:oops" || got[n+1] != `done:{"code":0}` {
		t.Fatalf("runner stream: %d events, first %q, tail %q", len(got), got[0], got[max(0, len(got)-3):])
	}
	if f := rec.flushes.Load(); f > n/10 {
		t.Fatalf("%d flushes for %d lines: not batched", f, n)
	}

	// Broadcast: begin, batched lines, run — all lines present in order.
	close(sub)
	var lines []string
	var kinds []string
	for frame := range sub {
		s := string(frame)
		kind := strings.TrimPrefix(strings.SplitN(s, "\n", 2)[0], "event: ")
		if len(kinds) == 0 || kinds[len(kinds)-1] != kind {
			kinds = append(kinds, kind)
		}
		if kind == "lines" {
			var ev TerminalEvent
			if err := json.Unmarshal([]byte(strings.TrimSpace(strings.SplitN(s, "data: ", 2)[1])), &ev); err != nil {
				t.Fatal(err)
			}
			for _, l := range ev.Lines {
				lines = append(lines, l.Stream+":"+l.Text)
			}
		}
	}
	if strings.Join(kinds, ",") != "begin,lines,run" {
		t.Fatalf("broadcast kinds = %v", kinds)
	}
	if len(lines) != n+1 || lines[0] != "stdout:line 0" || lines[n] != "stderr:oops" {
		t.Fatalf("broadcast lines: %d, first %q", len(lines), lines[0])
	}
}
