package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oktalz/gopherence/model"
)

// wsDeps: placeholder deps plus a second admin ("ana") and unique sessions on.
func wsDeps(t *testing.T, header string) (*deps, string) {
	t.Helper()
	d, _ := placeholderDeps(t)
	d.workspaces = map[string]*workspace{}
	d.tokens["tok2"] = authToken{username: "ana", role: roleEditor, expires: time.Now().Add(time.Hour)}
	deck, err := d.st.ReadDeck()
	if err != nil {
		t.Fatal(err)
	}
	deck.UniqueSession = &model.UniqueSession{Enabled: true, Header: header}
	if _, err := d.st.WriteDeck(deck); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, ws := range d.workspaces {
			if ws.assets != nil {
				_ = ws.assets.Close()
			}
			_ = os.RemoveAll(ws.dir)
		}
	})
	assets := d.st.AssetsRoot().Name()
	if err := os.MkdirAll(filepath.Join(assets, "code"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "code", "f.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return d, assets
}

func wsRun(t *testing.T, d *deps, tok string, body map[string]any, hdr ...string) string {
	t.Helper()
	if _, ok := body["slideId"]; !ok {
		body["slideId"], body["elId"] = "s1", "t1"
	}
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/terminal/run", bytes.NewReader(b))
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	d.runTerminal(rec, req)
	return rec.Body.String()
}

func TestWorkspace_PerUserIsolationAndPersistence(t *testing.T) {
	d, assets := wsDeps(t, "")
	sub := make(chan []byte, 64)
	d.subscribers[sub] = struct{}{}

	// zlatko writes a file and changes a shared one — in his workspace only.
	wsRun(t, d, "tok", map[string]any{"command": "echo mine > code/made.txt; echo edited > code/f.txt"})
	if out := wsRun(t, d, "tok", map[string]any{"command": "cat code/made.txt code/f.txt"}); !strings.Contains(out, "mine") || !strings.Contains(out, "edited") {
		t.Errorf("workspace state not kept across runs:\n%s", out)
	}
	if out := wsRun(t, d, "tok2", map[string]any{"command": "cat code/f.txt; ls code"}); strings.Contains(out, "made.txt") || !strings.Contains(out, "v1") {
		t.Errorf("ana sees zlatko's workspace:\n%s", out)
	}
	if b, _ := os.ReadFile(filepath.Join(assets, "code", "f.txt")); string(b) != "v1\n" {
		t.Errorf("shared assets modified: %q", b)
	}
	if _, err := os.Stat(filepath.Join(assets, "code", "made.txt")); err == nil {
		t.Error("run wrote into shared assets")
	}
	if len(d.runs) != 0 || len(sub) != 0 {
		t.Errorf("unique-session runs must be private: runs=%d events=%d", len(d.runs), len(sub))
	}
}

func TestWorkspace_SpliceRestoredAndAuthorSync(t *testing.T) {
	d, assets := wsDeps(t, "")
	shared := filepath.Join(assets, "code", "f.txt")

	out := wsRun(t, d, "tok", map[string]any{
		"command": "cat code/f.txt",
		"splice":  map[string]any{"path": "code/f.txt", "content": "Hi {{user.name}}", "placeholders": true},
	})
	if !strings.Contains(out, "Hi zlatko") {
		t.Errorf("splice not applied in workspace:\n%s", out)
	}
	// Restored after the run (workspace copy back to v1), shared never touched.
	if out := wsRun(t, d, "tok", map[string]any{"command": "cat code/f.txt"}); !strings.Contains(out, "v1") {
		t.Errorf("splice not restored:\n%s", out)
	}

	// Author edits the shared file: synced in, since the workspace copy is untouched.
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(shared, []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := wsRun(t, d, "tok", map[string]any{"command": "cat code/f.txt"}); !strings.Contains(out, "v2") {
		t.Errorf("author edit not synced after a splice/restore:\n%s", out)
	}
	// Session edits its copy; a later author edit must not clobber it.
	wsRun(t, d, "tok", map[string]any{"command": "echo session > code/f.txt"})
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(shared, []byte("v3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := wsRun(t, d, "tok", map[string]any{"command": "cat code/f.txt"}); !strings.Contains(out, "session") {
		t.Errorf("session's own change was overwritten:\n%s", out)
	}
	// A new author file appears in existing workspaces.
	if err := os.WriteFile(filepath.Join(assets, "code", "new.txt"), []byte("fresh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := wsRun(t, d, "tok", map[string]any{"command": "cat code/new.txt"}); !strings.Contains(out, "fresh") {
		t.Errorf("new author file not synced:\n%s", out)
	}
}

func TestWorkspace_ContextsAndReadEndpoints(t *testing.T) {
	d, _ := wsDeps(t, "")
	for _, u := range []struct{ tok, name string }{{"tok", "zlatko"}, {"tok2", "ana"}} {
		wsRun(t, d, u.tok, map[string]any{"command": "echo " + u.name + " > out.txt", "useTmp": true, "context": "demo"})
	}
	get := func(tok, url string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, url, nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		switch {
		case strings.HasPrefix(url, "/api/code/context-file"):
			d.getContextFile(rec, req)
		case strings.HasPrefix(url, "/api/code/terminal-file"):
			d.getTerminalFile(rec, req)
		default:
			d.getTerminalOutput(rec, req)
		}
		return rec.Code, rec.Body.String()
	}
	for _, u := range []struct{ tok, name string }{{"tok", "zlatko"}, {"tok2", "ana"}} {
		code, body := get(u.tok, "/api/code/context-file?context=demo&path=out.txt")
		if code != 200 || strings.TrimSpace(body) != u.name {
			t.Errorf("%s context file: %d %q", u.name, code, body)
		}
	}
	// Unauthenticated: no workspace → nothing.
	if code, _ := get("", "/api/code/context-file?context=demo&path=out.txt"); code != http.StatusNotFound {
		t.Errorf("anonymous read of a workspace context: %d", code)
	}
	// Shared replay is off under unique sessions.
	d.runs["s9:t9"] = TerminalRun{SlideID: "s9", ElID: "t9"}
	if _, body := get("tok", "/api/terminal/output?slide=s9&el=t9"); strings.TrimSpace(body) != "null" {
		t.Errorf("shared replay leaked: %s", body)
	}
	// A session gets its own last run back, and nobody else does.
	if _, body := get("tok", "/api/terminal/output?slide=s1&el=t1"); !strings.Contains(body, `"slideId":"s1"`) {
		t.Errorf("own run not replayed: %s", body)
	}
	if _, body := get("", "/api/terminal/output?slide=s1&el=t1"); strings.TrimSpace(body) != "null" {
		t.Errorf("run replayed to an anonymous caller: %s", body)
	}
}

func TestWorkspace_HeaderKeyAndSpliceGuard(t *testing.T) {
	d, _ := wsDeps(t, "X-Remote-User")
	if out := wsRun(t, d, "tok", map[string]any{"command": "echo x"}); strings.Contains(out, "x\"") {
		t.Errorf("run without the identity header should be refused:\n%s", out)
	}
	wsRun(t, d, "tok", map[string]any{"command": "echo a > code/who.txt"}, "X-Remote-User", "team-a")
	if out := wsRun(t, d, "tok", map[string]any{"command": "ls code"}, "X-Remote-User", "team-b"); strings.Contains(out, "who.txt") {
		t.Errorf("different header values share a workspace:\n%s", out)
	}
	if out := wsRun(t, d, "tok2", map[string]any{"command": "cat code/who.txt"}, "X-Remote-User", "team-a"); !strings.Contains(out, "a") {
		t.Errorf("same header value should share a workspace:\n%s", out)
	}
	body, _ := json.Marshal(map[string]any{"path": "code/f.txt", "content": "x"})
	req := httptest.NewRequest(http.MethodPost, "/api/code/splice", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	d.spliceCode(rec, req)
	if rec.Code != http.StatusConflict {
		t.Errorf("shared splice under unique sessions: %d", rec.Code)
	}
}

// Same identity, two concurrent runs of one spliced file: each runs its own
// code (the file lock serialises splice→run→restore).
func TestWorkspace_SameUserConcurrentSplice(t *testing.T) {
	d, _ := wsDeps(t, "")
	outs := make([]string, 2)
	done := make(chan struct{})
	for i, txt := range []string{"first", "second"} {
		go func() {
			outs[i] = wsRun(t, d, "tok", map[string]any{
				"command": "sleep 0.2; cat code/f.txt",
				"splice":  map[string]any{"path": "code/f.txt", "content": txt},
			})
			done <- struct{}{}
		}()
	}
	<-done
	<-done
	if !strings.Contains(outs[0], "first") || strings.Contains(outs[0], "second") ||
		!strings.Contains(outs[1], "second") || strings.Contains(outs[1], "first") {
		t.Fatalf("same-user runs clobbered each other:\n%s\n---\n%s", outs[0], outs[1])
	}
}

func TestWorkspace_RebuiltWhenFolderVanishes(t *testing.T) {
	d, _ := wsDeps(t, "")
	wsRun(t, d, "tok", map[string]any{"command": "echo hi > code/made.txt"})
	for _, ws := range d.workspaces {
		_ = os.RemoveAll(ws.dir)
	}
	if out := wsRun(t, d, "tok", map[string]any{"command": "cat code/f.txt"}); !strings.Contains(out, "v1") {
		t.Fatalf("workspace not rebuilt:\n%s", out)
	}
}

// `>/dev/null` must work inside the root-confined shell.
func TestRunTerminal_DevNullRedirect(t *testing.T) {
	d, _ := placeholderDeps(t)
	out := wsRun(t, d, "tok", map[string]any{"command": "echo hidden >/dev/null 2>&1 && echo shown </dev/null; echo x > /etc/slides-test 2>&1 || echo blocked"})
	if strings.Contains(out, "hidden") || !strings.Contains(out, "shown") || !strings.Contains(out, "blocked") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

// Nameless --no-admin visitors get no workspace: one shared "anonymous"
// workspace would hand each of them the others' files and runs.
func TestWorkspaceKey_NoAnonymousWorkspace(t *testing.T) {
	d := &deps{noAdmin: true}
	r := httptest.NewRequest(http.MethodPost, "/api/terminal/run", nil)
	if key, err := d.workspaceKey(r, model.UniqueSession{}); err == nil {
		t.Fatalf("anonymous visitor got workspace %q", key)
	}
	r.Header.Set("X-Slides-Username", "Bob")
	if key, err := d.workspaceKey(r, model.UniqueSession{}); err != nil || key != "u:bob" {
		t.Fatalf("named visitor: key %q, err %v", key, err)
	}
}

// A workspace keeps at most workspaceMaxRuns runs, dropping the oldest.
func TestWorkspace_SaveRunCap(t *testing.T) {
	ws := &workspace{}
	for i := range workspaceMaxRuns + 10 {
		ws.saveRun("s", fmt.Sprintf("t%d", i), "", nil, 0)
		ws.runs[fmt.Sprintf("s:t%d", i)] = TerminalRun{SlideID: "s", Ts: int64(i)}
	}
	if n := len(ws.runs); n != workspaceMaxRuns {
		t.Fatalf("kept %d runs", n)
	}
	if _, ok := ws.loadRun("s", "t0"); ok {
		t.Error("the oldest run was kept")
	}
	if _, ok := ws.loadRun("s", fmt.Sprintf("t%d", workspaceMaxRuns+9)); !ok {
		t.Error("the newest run was dropped")
	}
}
