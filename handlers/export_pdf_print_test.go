package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oktalz/gopherence/model"
	"github.com/oktalz/gopherence/store"
)

// TestServePrint_PDFMode checks the for=pdf branch injects a fixed-ratio @page
// size and the readiness sentinel, and that the default (printer) mode does
// not — so a human visiting /print still gets the paper-agnostic behaviour.
func TestServePrint_PDFMode(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	d := &deps{st: st}

	// for=pdf → fixed @page size + sentinel, toolbar suppressed.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/print?for=pdf", nil)
	d.servePrint(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(body, "@page{size:") || !strings.Contains(body, "in;margin:0}") {
		t.Errorf("for=pdf output missing fixed @page size; got head:\n%s", head(body))
	}
	if !strings.Contains(body, "window.__printReady") {
		t.Error("for=pdf output missing readiness sentinel")
	}
	if !strings.Contains(body, ".toolbar{display:none") {
		t.Error("for=pdf output should suppress the toolbar")
	}

	// Default mode → none of the PDF-only injections.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/print", nil)
	d.servePrint(rec2, req2)
	body2 := rec2.Body.String()
	if strings.Contains(body2, "window.__printReady") {
		t.Error("default /print must not include the PDF readiness sentinel")
	}
	if strings.Contains(body2, "@page{size:") {
		t.Error("default /print must keep @page { size: auto }, not a fixed size")
	}
}

// TestServePrint_RangeAndHidden checks that /print?range=N selects the right
// slide, that page numbers stay anchored to the slide's position in the full
// *visible* deck (hidden slides excluded), and that only the selected slide is
// rendered. This guards the range-aware render path that avoids re-rendering
// the whole deck once per slide during PNG export.
func TestServePrint_RangeAndHidden(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	// Visible A, hidden B, visible C, visible D. Visible order: A(1) C(2) D(3).
	mk := func(id, marker string, hidden bool) {
		sl := model.Slide{
			ID:     id,
			Hidden: hidden,
			Elements: []model.Element{{
				ID:      "e-" + id,
				Type:    "text",
				Content: []byte(`{"markdown":"` + marker + `"}`),
			}},
		}
		if _, err := st.WriteSlide(sl); err != nil {
			t.Fatalf("WriteSlide %s: %v", id, err)
		}
	}
	mk("sa", "MARKER_A", false)
	mk("sb", "MARKER_B", true)
	mk("sc", "MARKER_C", false)
	mk("sd", "MARKER_D", false)

	deck, err := st.ReadDeck()
	if err != nil {
		t.Fatalf("ReadDeck: %v", err)
	}
	deck.Slides = []string{"sa", "sb", "sc", "sd"}
	deck.ShowSlideNumbers = true
	if _, err := st.WriteDeck(deck); err != nil {
		t.Fatalf("WriteDeck: %v", err)
	}

	d := &deps{st: st}

	// range=2 must select the 2nd *visible* slide (C, skipping hidden B) and
	// number it "2 / 3".
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/print?range=2", nil)
	d.servePrint(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "MARKER_C") {
		t.Errorf("range=2 should render visible slide C; body had none of it")
	}
	for _, m := range []string{"MARKER_A", "MARKER_B", "MARKER_D"} {
		if strings.Contains(body, m) {
			t.Errorf("range=2 should not render %s (only the selected slide)", m)
		}
	}
	if !strings.Contains(body, "2 / 3") {
		t.Errorf("range=2 page number should read \"2 / 3\" (anchored to the visible deck of 3)")
	}

	// No range → all visible slides, hidden one excluded, total of 3.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/print", nil)
	d.servePrint(rec2, req2)
	body2 := rec2.Body.String()
	if strings.Contains(body2, "MARKER_B") {
		t.Error("hidden slide B must not appear in /print")
	}
	for _, m := range []string{"MARKER_A", "MARKER_C", "MARKER_D"} {
		if !strings.Contains(body2, m) {
			t.Errorf("/print should render visible slide %s", m)
		}
	}
	if !strings.Contains(body2, "3 / 3") {
		t.Errorf("last visible slide should be numbered \"3 / 3\"")
	}
}

// TestSlideVisibilityModes checks the partial-visibility flags: a hideInPrint
// (view-only) slide is left out of /print but listed as such for the viewer,
// and a hideInView (print-only) slide is printed and listed for the viewer to
// skip.
func TestSlideVisibilityModes(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	slides := []model.Slide{
		{ID: "sa"},
		{ID: "sv", HideInPrint: true},
		{ID: "sp", HideInView: true},
		{ID: "sh", Hidden: true},
	}
	for _, sl := range slides {
		sl.Elements = []model.Element{{
			ID: "e-" + sl.ID, Type: "text",
			Content: []byte(`{"markdown":"MARKER_` + sl.ID + `"}`),
		}}
		if _, err := st.WriteSlide(sl); err != nil {
			t.Fatalf("WriteSlide %s: %v", sl.ID, err)
		}
	}
	deck, err := st.ReadDeck()
	if err != nil {
		t.Fatalf("ReadDeck: %v", err)
	}
	deck.Slides = []string{"sa", "sv", "sp", "sh"}
	if _, err := st.WriteDeck(deck); err != nil {
		t.Fatalf("WriteDeck: %v", err)
	}
	d := &deps{st: st}

	rec := httptest.NewRecorder()
	d.servePrint(rec, httptest.NewRequest(http.MethodGet, "/print", nil))
	body := rec.Body.String()
	for _, m := range []string{"MARKER_sa", "MARKER_sp"} {
		if !strings.Contains(body, m) {
			t.Errorf("/print should render %s", m)
		}
	}
	for _, m := range []string{"MARKER_sv", "MARKER_sh"} {
		if strings.Contains(body, m) {
			t.Errorf("/print must not render %s", m)
		}
	}

	rec2 := httptest.NewRecorder()
	d.listSlides(rec2, httptest.NewRequest(http.MethodGet, "/api/slides", nil))
	list := rec2.Body.String()
	for _, want := range []string{`"id":"sv","hideInPrint":true`, `"id":"sp","hideInView":true`, `"id":"sh","hidden":true`} {
		if !strings.Contains(list, want) {
			t.Errorf("/api/slides missing %s; got %s", want, list)
		}
	}
}

func head(s string) string {
	if len(s) > 1200 {
		return s[:1200]
	}
	return s
}
