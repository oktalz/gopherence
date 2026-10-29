package handlers

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oktalz/gopherence/store"
)

// TestAuthTokenPersistence verifies a minted session survives a "restart":
// issuing flushes to disk, and a fresh deps sharing the same store restores it.
func TestAuthTokenPersistence(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	d := &deps{st: st, tokens: map[string]authToken{}}
	token, csrf := d.issueRoleToken("alice@example.com", roleEditor)
	if token == "" || csrf == "" {
		t.Fatal("issueRoleToken returned empty token/csrf")
	}

	// Fresh deps against the same store == a server restart.
	d2 := &deps{st: st, tokens: map[string]authToken{}}
	d2.loadTokens()

	r, _ := http.NewRequest(http.MethodGet, "/api/slide", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	name, role, ok := d2.identityFromRequest(r)
	if !ok {
		t.Fatal("restored token did not validate after reload")
	}
	if name != "alice@example.com" || role != roleEditor {
		t.Fatalf("restored identity = %q/%q, want alice@example.com/editor", name, role)
	}

	// The on-disk set carries the same csrf so double-submit still works.
	toks, err := st.ReadAuthTokens()
	if err != nil {
		t.Fatalf("ReadAuthTokens: %v", err)
	}
	if len(toks) != 1 || toks[0].CSRF != csrf {
		t.Fatalf("persisted tokens = %+v, want one entry with csrf %q", toks, csrf)
	}

	// Live tokens are credentials — they must be gitignored, not committable.
	gi, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil || !strings.Contains(string(gi), ".auth-tokens.json") {
		t.Fatalf(".auth-tokens.json not gitignored: err=%v contents=%q", err, gi)
	}
}

// TestAuthTokenPersistenceDropsExpired verifies loadTokens never resurrects a
// session that already expired while the server was down.
func TestAuthTokenPersistenceDropsExpired(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.WriteAuthTokens([]store.AuthToken{{
		Token:    "deadbeefdeadbeef",
		Username: "bob@example.com",
		CSRF:     "csrf",
		Role:     roleEditor,
		Expires:  time.Now().Add(-time.Hour),
	}}); err != nil {
		t.Fatalf("WriteAuthTokens: %v", err)
	}

	d := &deps{st: st, tokens: map[string]authToken{}}
	d.loadTokens()
	if len(d.tokens) != 0 {
		t.Fatalf("expired token should be dropped on load, got %d tokens", len(d.tokens))
	}
}
