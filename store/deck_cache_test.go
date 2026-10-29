package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oktalz/gopherence/model"
)

// TestReadDeckCached checks the stamp-keyed deck cache: repeated reads are
// coherent, callers get independent copies, a store write invalidates, and
// even a direct file rewrite (server stopped / external tool) is picked up
// because the cache key is the file's mtime+size, not a counter.
func TestReadDeckCached(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := st.WriteDeck(model.Deck{Title: "one", Slides: []string{"a", "b"}}); err != nil {
		t.Fatalf("WriteDeck: %v", err)
	}

	d1, err := st.ReadDeck()
	if err != nil {
		t.Fatalf("ReadDeck: %v", err)
	}
	d2, err := st.ReadDeck() // cache hit
	if err != nil {
		t.Fatalf("ReadDeck (cached): %v", err)
	}
	if d2.Title != "one" || len(d2.Slides) != 2 || d2.Root != dir {
		t.Fatalf("cached read mismatch: %+v", d2)
	}

	// Mutating one caller's copy must not leak into the next read.
	d1.Slides[0] = "mutated"
	d3, _ := st.ReadDeck()
	if d3.Slides[0] != "a" {
		t.Fatalf("cache aliased caller slice: got %q", d3.Slides[0])
	}

	// A store write invalidates the cache.
	if _, err := st.WriteDeck(model.Deck{Title: "two", Slides: []string{"a"}}); err != nil {
		t.Fatalf("WriteDeck 2: %v", err)
	}
	d4, _ := st.ReadDeck()
	if d4.Title != "two" || len(d4.Slides) != 1 {
		t.Fatalf("read after write: %+v", d4)
	}

	// A direct file rewrite changes the stamp, so the cache misses.
	raw := `{"version":99,"title":"hand-edited","canvas":{"width":1920,"height":1080},"slides":[]}`
	if err := os.WriteFile(filepath.Join(dir, deckFile), []byte(raw), deckPerm); err != nil {
		t.Fatalf("rewrite deck.json: %v", err)
	}
	d5, err := st.ReadDeck()
	if err != nil {
		t.Fatalf("ReadDeck after rewrite: %v", err)
	}
	if d5.Title != "hand-edited" || d5.Version != 99 {
		t.Fatalf("stale cache served after direct file rewrite: %+v", d5)
	}
}

// TestReadAdminUsersCached mirrors the deck-cache test for .admin-users.json,
// the file consulted on every presence heartbeat.
func TestReadAdminUsersCached(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Missing file → empty list, no error (and nothing cached to go stale).
	u, err := st.ReadAdminUsers()
	if err != nil || len(u.Users) != 0 {
		t.Fatalf("missing file: users=%v err=%v", u.Users, err)
	}

	if err := st.WriteAdminUsers(AdminUsers{Users: []AdminUser{{Username: "a@x", Name: "A"}}}); err != nil {
		t.Fatalf("WriteAdminUsers: %v", err)
	}
	u1, err := st.ReadAdminUsers()
	if err != nil || len(u1.Users) != 1 || u1.Users[0].Username != "a@x" {
		t.Fatalf("read: users=%v err=%v", u1.Users, err)
	}
	// Cached read returns an independent slice.
	u1.Users[0].Name = "mutated"
	u2, _ := st.ReadAdminUsers()
	if u2.Users[0].Name != "A" {
		t.Fatalf("cache aliased caller slice: got %q", u2.Users[0].Name)
	}

	// Write invalidates.
	if err := st.WriteAdminUsers(AdminUsers{Users: []AdminUser{{Username: "a@x"}, {Username: "b@x"}}}); err != nil {
		t.Fatalf("WriteAdminUsers 2: %v", err)
	}
	u3, _ := st.ReadAdminUsers()
	if len(u3.Users) != 2 {
		t.Fatalf("read after write: %v", u3.Users)
	}
}
