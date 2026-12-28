package handlers

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oktalz/gopherence/model"
	"github.com/oktalz/gopherence/store"
)

// TestExportHTML_EndToEnd drives the real handler against a real store with one
// text slide and asserts the streamed zip is well-formed and contains the
// viewer shell, baked data with the slide's rendered HTML, and the static libs.
func TestExportHTML_EndToEnd(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	sl := model.Slide{
		ID:    "slide-a",
		Title: "Hello",
		Elements: []model.Element{{
			ID:      "e1",
			Type:    "text",
			Content: []byte(`{"markdown":"# Hi there"}`),
		}},
	}
	if _, err := st.WriteSlide(sl); err != nil {
		t.Fatalf("WriteSlide: %v", err)
	}
	deck, err := st.ReadDeck()
	if err != nil {
		t.Fatalf("ReadDeck: %v", err)
	}
	deck.Title = "My Talk"
	deck.Slides = []string{"slide-a"}
	if _, err := st.WriteDeck(deck); err != nil {
		t.Fatalf("WriteDeck: %v", err)
	}

	d := &deps{st: st}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/export/html", nil)
	d.exportHTML(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Errorf("Content-Type = %q, want application/zip", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "My-Talk.zip") {
		t.Errorf("Content-Disposition = %q, want filename My-Talk.zip", cd)
	}

	body := rec.Body.Bytes()
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	got := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		got[f.Name] = string(b)
	}

	for _, want := range []string{"index.html", "deck-data.js", "bundle-runtime.js"} {
		if _, ok := got[want]; !ok {
			t.Errorf("zip missing %q", want)
		}
	}
	// At least one static lib must have been copied in.
	hasStatic := false
	for name := range got {
		if strings.HasPrefix(name, "static/") {
			hasStatic = true
			break
		}
	}
	if !hasStatic {
		t.Error("zip contains no static/ files")
	}

	data := got["deck-data.js"]
	if !strings.Contains(data, "window.__SLIDES_BUNDLE = ") {
		t.Error("deck-data.js missing global assignment")
	}
	// The slide's rendered text should be baked into the render map.
	if !strings.Contains(data, "Hi there") {
		t.Error("baked render HTML does not contain the slide's text")
	}
	if !strings.Contains(data, "slide-a") {
		t.Error("baked data does not reference the slide id")
	}

	idx := got["index.html"]
	if strings.Contains(idx, `"/static/`) {
		t.Error("index.html has absolute /static refs (should be relative)")
	}
	if !strings.Contains(idx, "deck-data.js") || !strings.Contains(idx, "bundle-runtime.js") {
		t.Error("index.html missing injected shim scripts")
	}
}
