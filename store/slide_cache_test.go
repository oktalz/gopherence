package store

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/oktalz/gopherence/model"
)

// TestSlideCache_BasicLRU exercises the LRU container directly: get/put
// returns the stored value, MRU promotion keeps the most-recently-used
// entry alive across eviction, and invalidate removes the slot.
func TestSlideCache_BasicLRU(t *testing.T) {
	c := newSlideCache(3)

	put := func(id string) {
		c.put(id, model.Slide{ID: id})
	}
	put("a")
	put("b")
	put("c")

	for _, id := range []string{"a", "b", "c"} {
		if sl, ok := c.get(id); !ok || sl.ID != id {
			t.Errorf("get(%q): ok=%v sl=%+v", id, ok, sl)
		}
	}

	// Touch "a" so inserting "d" evicts "b" (now LRU).
	c.get("a")
	put("d")
	if _, ok := c.get("b"); ok {
		t.Errorf("expected b to be evicted")
	}
	for _, id := range []string{"a", "c", "d"} {
		if _, ok := c.get(id); !ok {
			t.Errorf("expected %q to survive eviction", id)
		}
	}

	// invalidate removes a specific slot.
	c.invalidate("c")
	if _, ok := c.get("c"); ok {
		t.Errorf("expected c to be invalidated")
	}
}

// TestReadSlide_CacheHitServesAfterDiskRemoval writes a slide, primes
// the cache with a Read, then deletes the file out from under the store
// (bypassing DeleteSlide so the cache is NOT invalidated). The next
// Read must still succeed and return the cached slide — proof that the
// second Read came from cache, not disk.
func TestReadSlide_CacheHitServesAfterDiskRemoval(t *testing.T) {
	st := newTestStore(t)
	sl := mkSlide("01HCACHEXYZ"+"0123456789012345", "hello")
	if _, err := st.WriteSlide(sl); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReadSlide(sl.ID); err != nil {
		t.Fatal(err)
	}
	// Bypass DeleteSlide so its cache invalidation doesn't fire.
	if err := st.slidesRoot.Remove(sl.ID + ".json"); err != nil {
		t.Fatal(err)
	}
	cached, err := st.ReadSlide(sl.ID)
	if err != nil {
		t.Fatalf("expected cache hit after disk removal, got error: %v", err)
	}
	if cached.Title != "hello" {
		t.Errorf("cached slide title mismatch: got %q want %q", cached.Title, "hello")
	}
}

// TestReadSlide_DefensiveCopy: callers must be able to mutate Elements
// (including indexed writes and appends) without corrupting the cache.
func TestReadSlide_DefensiveCopy(t *testing.T) {
	st := newTestStore(t)
	id := "01HCACHEXYZ" + "0000000000000003"
	if _, err := st.WriteSlide(mkSlide(id, "orig")); err != nil {
		t.Fatal(err)
	}
	first, err := st.ReadSlide(id)
	if err != nil {
		t.Fatal(err)
	}
	// Mutate via indexed write and append (patterns from merge tests).
	first.Elements[0].Content = []byte(`"mutated"`)
	first.Elements = append(first.Elements, model.Element{ID: "x", Type: "text"})

	second, err := st.ReadSlide(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Elements) != 1 {
		t.Errorf("cache was contaminated by append: got len=%d want 1", len(second.Elements))
	}
	var got map[string]string
	if err := json.Unmarshal(second.Elements[0].Content, &got); err != nil {
		t.Fatalf("decode Content: %v", err)
	}
	if got["markdown"] != "orig" {
		t.Errorf("cache was contaminated by indexed write: Content.markdown=%q want %q",
			got["markdown"], "orig")
	}
}

// TestWriteSlide_InvalidatesCache: after a write, the next read must
// see the new content.
func TestWriteSlide_InvalidatesCache(t *testing.T) {
	st := newTestStore(t)
	id := "01HCACHEXYZ" + "0000000000000001"
	if _, err := st.WriteSlide(mkSlide(id, "v1")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReadSlide(id); err != nil {
		t.Fatal(err)
	}
	if _, err := st.WriteSlide(mkSlide(id, "v2")); err != nil {
		t.Fatal(err)
	}
	second, err := st.ReadSlide(id)
	if err != nil {
		t.Fatal(err)
	}
	if second.Title != "v2" {
		t.Errorf("expected title v2 after rewrite, got %q", second.Title)
	}
}

// TestDeleteSlide_InvalidatesCache: after delete, the next read must
// return ErrNotFound rather than the cached pre-delete value.
func TestDeleteSlide_InvalidatesCache(t *testing.T) {
	st := newTestStore(t)
	id := "01HCACHEXYZ" + "0000000000000002"
	if _, err := st.WriteSlide(mkSlide(id, "doomed")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReadSlide(id); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteSlide(id); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReadSlide(id); err != ErrNotFound {
		t.Errorf("expected ErrNotFound after delete, got %v", err)
	}
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func mkSlide(id, title string) model.Slide {
	return model.Slide{
		ID:    id,
		Title: title,
		Elements: []model.Element{{
			ID:      "el",
			Type:    "text",
			Content: json.RawMessage(fmt.Sprintf(`{"markdown":%q}`, title)),
		}},
	}
}

