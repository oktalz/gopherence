package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExpandPlaceholders(t *testing.T) {
	vars := map[string]string{
		"user.name":            "Zlatko",
		"user.field.phone":     "123",
		"header.x-remote-user": "zb",
	}
	for _, tc := range []struct {
		in, want string
		found    bool
	}{
		{`fmt.Println("Hello, {{user.name}}")`, `fmt.Println("Hello, Zlatko")`, true},
		{`{{ user.name }}`, `Zlatko`, true},
		{`{{user.NAME}}`, `Zlatko`, true},
		{`{{user.field.phone}}`, `123`, true},
		{`{{header.X-Remote-User}}`, `zb`, true},
		{`{{user.missing|guest}}`, `guest`, true},
		{`{{user.missing| a friend }}`, `a friend`, true},
		{`{{user.missing}}!`, `!`, true},
		{`map[string]int{} {{not.a.token}}`, `map[string]int{} {{not.a.token}}`, false},
		{`plain`, `plain`, false},
	} {
		got, found := expandPlaceholders(tc.in, vars)
		if got != tc.want || found != tc.found {
			t.Errorf("expand(%q) = %q,%v want %q,%v", tc.in, got, found, tc.want, tc.found)
		}
	}
}

func TestNormalizeExposedHeaders(t *testing.T) {
	got := normalizeExposedHeaders([]string{" x-remote-user ", "", "Cookie", "authorization", "Proxy-Foo", "X-CSRF-Token", "X-Remote-User", "x-team"})
	want := []string{"X-Remote-User", "X-Team"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v want %v", got, want)
	}
}

func placeholderDeps(t *testing.T) (*deps, string) {
	t.Helper()
	d := newTakeDeps(t)
	d.shutdownCtx = context.Background()
	d.subscribers = map[chan []byte]struct{}{}
	d.runs = map[string]TerminalRun{}
	d.snapshots = map[string][]byte{}
	d.exposedHeaders = normalizeExposedHeaders([]string{"X-Remote-User"})
	d.tokens = map[string]authToken{
		"tok": {username: "zlatko", role: roleEditor, expires: time.Now().Add(time.Hour)},
	}
	return d, "tok"
}

func TestMeReturnsPlaceholderVars(t *testing.T) {
	d, tok := placeholderDeps(t)
	req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("X-Remote-User", "zb")
	req.Header.Set("Cookie", "secret=1")
	rec := httptest.NewRecorder()
	d.me(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control %q", cc)
	}
	var me struct {
		Role string
		Vars map[string]string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil {
		t.Fatal(err)
	}
	if me.Role != roleEditor || me.Vars["user.name"] != "zlatko" || me.Vars["user.role"] != roleEditor ||
		me.Vars["header.x-remote-user"] != "zb" {
		t.Fatalf("unexpected me: %+v", me)
	}
	for k := range me.Vars {
		if strings.Contains(k, "cookie") {
			t.Fatalf("cookie leaked: %v", me.Vars)
		}
	}
}

// A command carrying a placeholder runs with the caller's value and stays
// private: no broadcast to other tabs, nothing persisted.
func TestRunTerminal_PlaceholderRunIsPrivate(t *testing.T) {
	d, tok := placeholderDeps(t)
	sub := make(chan []byte, 64)
	d.subscribers[sub] = struct{}{}

	body, _ := json.Marshal(map[string]any{
		"command": `echo "Hello, {{user.name}}"`,
		"slideId": "s1", "elId": "t1", "placeholders": true,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/terminal/run", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	d.runTerminal(rec, req)

	if !strings.Contains(rec.Body.String(), `Hello, zlatko`) {
		t.Fatalf("runner stream missing expanded output:\n%s", rec.Body.String())
	}
	if len(sub) != 0 {
		t.Fatalf("private run broadcast %d event(s)", len(sub))
	}
	if len(d.runs) != 0 {
		t.Fatalf("private run persisted: %v", d.runs)
	}
}

// Spliced code gets the caller's values; restore brings back the raw tokens.
func TestSpliceCode_ExpandsPlaceholders(t *testing.T) {
	d, tok := placeholderDeps(t)
	assets := d.st.AssetsRoot().Name()
	raw := "package main\n"
	if err := os.WriteFile(filepath.Join(assets, "main.go"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{
		"path":         "main.go",
		"content":      `package main; func main() { println("Hello, {{user.name}}") }`,
		"placeholders": true,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/code/splice", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	d.spliceCode(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("splice status %d: %s", rec.Code, rec.Body.String())
	}
	got, _ := os.ReadFile(filepath.Join(assets, "main.go"))
	if !strings.Contains(string(got), `"Hello, zlatko"`) {
		t.Fatalf("spliced file: %s", got)
	}
	if string(d.snapshots["main.go"]) != raw {
		t.Fatalf("snapshot should hold the original: %q", d.snapshots["main.go"])
	}
}

// Without the opt-in, braces are literal: nothing expanded, run is shared.
func TestRunTerminal_NoOptInKeepsBraces(t *testing.T) {
	d, tok := placeholderDeps(t)
	sub := make(chan []byte, 64)
	d.subscribers[sub] = struct{}{}
	body, _ := json.Marshal(map[string]any{
		"command": `echo '{{user.name}} {{.Name}}'`,
		"slideId": "s1", "elId": "t1",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/terminal/run", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	d.runTerminal(rec, req)
	if !strings.Contains(rec.Body.String(), `{{user.name}} {{.Name}}`) {
		t.Fatalf("braces not literal:\n%s", rec.Body.String())
	}
	if len(d.runs) != 1 || len(sub) == 0 {
		t.Fatalf("non-opted run should persist+broadcast: runs=%d events=%d", len(d.runs), len(sub))
	}
}

func TestUserHandles(t *testing.T) {
	for _, tc := range []struct{ in, handle, slug string }{
		{"zlatko.bratkovic@gmail.com", "zlatko", "zlatko-bratkovic"},
		{"Ana+demo@x.io", "ana", "ana"},
		{"john_doe@x.io", "john-doe", "john-doe"},
		{"zlatko", "zlatko", "zlatko"},
		{"Čedo Ćirić", "edo-iri", "edo-iri"},
		{"", "", ""},
	} {
		h, s := userHandles(tc.in)
		if h != tc.handle || s != tc.slug {
			t.Errorf("userHandles(%q) = %q,%q want %q,%q", tc.in, h, s, tc.handle, tc.slug)
		}
	}
}

// Session values come from the caller's own browser with the run request.
func TestRunVars_SessionValues(t *testing.T) {
	d, tok := placeholderDeps(t)
	req := httptest.NewRequest(http.MethodPost, "/api/terminal/run", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	vars := d.runVars(req, map[string]string{
		"City":     "Zagreb",
		"bad name": "x",
		"big":      strings.Repeat("a", sessionVarValueMax+1),
	})
	out, found := expandPlaceholders("{{session.city}} {{session.bad name|a}} {{session.big|b}} {{user.name}}", vars)
	if !found || out != "Zagreb {{session.bad name|a}} b zlatko" {
		t.Fatalf("got %q found=%v", out, found)
	}
	// Names that differ only in case: the lowercase one wins, every time.
	for range 20 {
		v := d.runVars(req, map[string]string{"Pod": "upper", "pod": "lower"})
		if v["session.pod"] != "lower" {
			t.Fatalf("case collision: got %q", v["session.pod"])
		}
	}
	many := map[string]string{}
	for i := range sessionVarsMax + 1 {
		many[fmt.Sprintf("v%d", i)] = "x"
	}
	if _, ok := d.runVars(req, many)["session.v0"]; ok {
		t.Fatal("an oversized set of session values was accepted")
	}
}
