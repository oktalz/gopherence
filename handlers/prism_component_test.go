package handlers

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oktalz/gopherence/store"
)

// A grammar dropped into the deck's assets folder is served at the Prism
// autoloader's component URL; other components still come from the binary.
func TestServePrismComponent_DeckGrammar(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	const grammar = "Prism.languages.mylang = {};"
	if err := os.WriteFile(filepath.Join(dir, "assets", "prism-mylang.js"), []byte(grammar), 0o644); err != nil {
		t.Fatalf("write grammar: %v", err)
	}
	// A deck grammar shadows a built-in one of the same name.
	if err := os.WriteFile(filepath.Join(dir, "assets", "prism-go.js"), []byte("deck go"), 0o644); err != nil {
		t.Fatalf("write grammar: %v", err)
	}
	d := &deps{st: st}

	get := func(p string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		d.servePrismComponent(rec, httptest.NewRequest(http.MethodGet, p, nil))
		return rec
	}

	rec := get("/static/prism/components/prism-mylang.min.js")
	if rec.Code != http.StatusOK || rec.Body.String() != grammar {
		t.Fatalf("deck grammar: status %d body %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/javascript") {
		t.Errorf("Content-Type = %q, want text/javascript", ct)
	}

	if rec := get("/static/prism/components/prism-go.min.js"); rec.Body.String() != "deck go" {
		t.Errorf("deck override of go not served: %q", rec.Body.String())
	}

	rec = get("/static/prism/components/prism-yaml.min.js")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "languages.yaml") {
		t.Errorf("built-in yaml: status %d", rec.Code)
	}

	if rec := get("/static/prism/components/prism-nope.min.js"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown grammar: status %d, want 404", rec.Code)
	}
}
