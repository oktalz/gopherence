package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/oktalz/gopherence/model"
	"github.com/oktalz/gopherence/store"
)

func TestWriteETagIfMatch(t *testing.T) {
	// Tags are emitted as "<epoch>-<tag>".
	q := func(tag string) string { return `"` + etagEpoch + "-" + tag + `"` }
	tests := []struct {
		name    string
		tag     string
		ifNone  string
		want304 bool
	}{
		{"no header sets etag, returns body", "v42", "", false},
		{"matching strong tag returns 304", "v42", q("v42"), true},
		{"matching weak echo returns 304", "v42", "W/" + q("v42"), true},
		{"non-matching tag does not 304", "v42", q("v41"), false},
		{"star matches anything", "v42", `*`, true},
		{"comma list with match", "v42", q("v40") + ", " + q("v42") + ", " + q("v41"), true},
		{"comma list without match", "v42", q("v40") + ", " + q("v41"), false},
		{"unquoted does not match quoted", "v42", etagEpoch + "-v42", false},
		// Same version, earlier server process: the files may have been
		// rewritten while it was down, so it must not 304.
		{"previous process's tag does not match", "v42", `"v42"`, false},
		{"other epoch does not match", "v42", `"0-v42"`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.ifNone != "" {
				req.Header.Set("If-None-Match", tt.ifNone)
			}
			rec := httptest.NewRecorder()
			got304 := writeETagIfMatch(rec, req, tt.tag)
			if got304 != tt.want304 {
				t.Errorf("304=%v, want %v", got304, tt.want304)
			}
			if want := q(tt.tag); rec.Header().Get("ETag") != want {
				t.Errorf("ETag header = %q, want %q", rec.Header().Get("ETag"), want)
			}
			if tt.want304 && rec.Code != http.StatusNotModified {
				t.Errorf("status = %d, want 304", rec.Code)
			}
		})
	}
}

// get performs a GET against handler with an optional If-None-Match header and
// returns the recorder.
func get(t *testing.T, handler http.HandlerFunc, target, ifNoneMatch string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

// TestGetDeckETag checks GET /api/deck 304s on a matching If-None-Match and
// that a deck write (version bump) invalidates the tag.
func TestGetDeckETag(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	d := &deps{st: st}

	rec := get(t, d.getDeck, "/api/deck", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	tag := rec.Header().Get("ETag")
	if tag == "" {
		t.Fatal("no ETag on GET /api/deck")
	}

	if rec := get(t, d.getDeck, "/api/deck", tag); rec.Code != http.StatusNotModified {
		t.Fatalf("conditional GET = %d, want 304", rec.Code)
	}

	deck, _ := st.ReadDeck()
	deck.Title = "renamed"
	if _, err := st.WriteDeck(deck); err != nil {
		t.Fatalf("WriteDeck: %v", err)
	}
	rec = get(t, d.getDeck, "/api/deck", tag)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET after write = %d, want 200", rec.Code)
	}
	if rec.Header().Get("ETag") == tag {
		t.Fatal("ETag unchanged after deck write")
	}
}

// TestListSlidesETag checks GET /api/slides 304s on a match and that the tag
// changes when a slide's content changes — even though that bumps only the
// slide version, not the deck version.
func TestListSlidesETag(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	sl, err := st.WriteSlide(model.Slide{ID: store.NewID(), Title: "first", Elements: []model.Element{}})
	if err != nil {
		t.Fatalf("WriteSlide: %v", err)
	}
	deck, _ := st.ReadDeck()
	deck.Slides = []string{sl.ID}
	if _, err := st.WriteDeck(deck); err != nil {
		t.Fatalf("WriteDeck: %v", err)
	}
	d := &deps{st: st}

	rec := get(t, d.listSlides, "/api/slides", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	tag := rec.Header().Get("ETag")
	if tag == "" {
		t.Fatal("no ETag on GET /api/slides")
	}

	if rec := get(t, d.listSlides, "/api/slides", tag); rec.Code != http.StatusNotModified {
		t.Fatalf("conditional GET = %d, want 304", rec.Code)
	}

	// Slide-only change: deck.json is untouched, list output (title) changes.
	sl.Title = "renamed"
	if _, err := st.WriteSlide(sl); err != nil {
		t.Fatalf("WriteSlide 2: %v", err)
	}
	rec = get(t, d.listSlides, "/api/slides", tag)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET after slide write = %d, want 200", rec.Code)
	}
	if rec.Header().Get("ETag") == tag {
		t.Fatal("ETag unchanged after slide content change")
	}
}
