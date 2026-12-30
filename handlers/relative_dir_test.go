package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/oktalz/gopherence/store"
)

// TestRunTerminalRelativeDeckDir runs a script in a deck opened by a relative
// path (--dir ./my-deck): redirections and external commands must work, with
// and without the sandbox.
func TestRunTerminalRelativeDeckDir(t *testing.T) {
	for _, mode := range []string{"off", "isolate"} {
		t.Run(mode, func(t *testing.T) {
			if _, err := exec.LookPath("bwrap"); err != nil && mode != "off" {
				t.Skip("bwrap not installed")
			}
			d := newTakeDeps(t)
			t.Chdir(t.TempDir())
			st, err := store.Open("./my-deck")
			if err != nil {
				t.Fatal(err)
			}
			d.st = st
			d.bwrap = mode
			d.shutdownCtx = context.Background()
			d.subscribers = map[chan []byte]struct{}{}
			d.runs = map[string]TerminalRun{}

			body, _ := json.Marshal(map[string]any{"command": "echo hello > f.txt; cat f.txt"})
			rec := httptest.NewRecorder()
			d.runTerminal(rec, httptest.NewRequest(http.MethodPost, "/api/terminal/run", bytes.NewReader(body)))
			if out := rec.Body.String(); !strings.Contains(out, `"line":"hello"`) || !strings.Contains(out, `{"code":0}`) {
				t.Fatalf("output = %s", out)
			}
		})
	}
}
