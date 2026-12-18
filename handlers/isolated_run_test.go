package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCommonDirRelTo(t *testing.T) {
	for _, tc := range []struct{ a, b, want string }{
		{"code/s002", "code/s002", "code/s002"},
		{"code/s002", "code/s002/sub", "code/s002"},
		{"code/s002", "code/s003", "code"},
		{".", "code/s002", "."},
		{"x", ".", "."},
	} {
		if got := commonDir(tc.a, tc.b); got != tc.want {
			t.Errorf("commonDir(%q,%q)=%q want %q", tc.a, tc.b, got, tc.want)
		}
	}
	if relTo("code/s002/main.go", "code/s002") != "main.go" || relTo("code/s002", "code/s002") != "." || relTo("a/b", ".") != "a/b" {
		t.Error("relTo")
	}
}

// Two admins run the same placeholder code at the same time: each gets its
// own name, the shared assets file is never modified, nothing is persisted,
// and the throwaway dirs are removed.
func TestRunTerminal_IsolatedSpliceConcurrent(t *testing.T) {
	d, _ := placeholderDeps(t)
	d.tokens["tok2"] = authToken{username: "ana", role: roleEditor, expires: time.Now().Add(time.Hour)}
	assets := d.st.AssetsRoot().Name()
	dir := filepath.Join(assets, "code", "s002")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw := "#!/bin/sh\nline1\n{{user.name}}\nline3\n"
	if err := os.WriteFile(filepath.Join(dir, "greet.txt"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "extra.txt"), []byte("copied too\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, _ := filepath.Glob(filepath.Join(os.TempDir(), "slides-iso-*"))

	run := func(tok string) string {
		body, _ := json.Marshal(map[string]any{
			// sleep widens the window in which a shared file would be clobbered
			"command": "sleep 0.2; cat greet.txt extra.txt",
			"cwd":     "code/s002",
			"slideId": "s1", "elId": "t1",
			"splice": map[string]any{
				"path": "code/s002/greet.txt", "content": "Hello, {{user.name}}",
				"startLine": 3, "lines": 1, "placeholders": true,
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/api/terminal/run", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		d.runTerminal(rec, req)
		return rec.Body.String()
	}
	var wg sync.WaitGroup
	outs := make([]string, 2)
	for i, tok := range []string{"tok", "tok2"} {
		wg.Add(1)
		go func() { defer wg.Done(); outs[i] = run(tok) }()
	}
	wg.Wait()

	for i, want := range []string{"Hello, zlatko", "Hello, ana"} {
		if !strings.Contains(outs[i], want) || !strings.Contains(outs[i], "line3") || !strings.Contains(outs[i], "copied too") {
			t.Errorf("run %d missing %q / window / extra file:\n%s", i, want, outs[i])
		}
	}
	if strings.Contains(outs[0], "ana") || strings.Contains(outs[1], "zlatko") {
		t.Errorf("runs saw each other's code:\n%s\n---\n%s", outs[0], outs[1])
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "greet.txt")); string(got) != raw {
		t.Errorf("shared assets file modified: %q", got)
	}
	if len(d.runs) != 0 {
		t.Errorf("isolated runs persisted: %v", d.runs)
	}
	after, _ := filepath.Glob(filepath.Join(os.TempDir(), "slides-iso-*"))
	if len(after) > len(before) {
		t.Errorf("throwaway dirs left behind: %v", after)
	}
}
