package handlers

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oktalz/gopherence/model"
	"github.com/oktalz/gopherence/store"
)

// TestExportArchive streams a real store's deck and checks the tarball holds
// the deck under "<slug>/" with its slides and assets, and none of the
// credential sidecars or history.
func TestExportArchive(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if _, err := st.WriteSlide(model.Slide{ID: "slide-a", Title: "Hello"}); err != nil {
		t.Fatalf("WriteSlide: %v", err)
	}
	deck, err := st.ReadDeck()
	if err != nil {
		t.Fatalf("ReadDeck: %v", err)
	}
	deck.Title = "My Talk"
	deck.Slides = []string{"slide-a"}
	if _, err := st.WriteDeck(deck); err != nil { // also writes .history/
		t.Fatalf("WriteDeck: %v", err)
	}
	if err := st.WritePasscode(store.Passcode{Username: "u", Hash: "h"}); err != nil {
		t.Fatalf("WritePasscode: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "pic.png"), []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}

	d := &deps{st: st}
	rec := httptest.NewRecorder()
	d.exportArchive(rec, httptest.NewRequest(http.MethodGet, "/api/export/archive", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body: %s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/gzip" {
		t.Errorf("Content-Type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "My-Talk.tar.gz") {
		t.Errorf("Content-Disposition = %q, want My-Talk.tar.gz", cd)
	}

	gz, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip: %v", err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar: %v", err)
		}
		names = append(names, h.Name)
	}

	for _, want := range []string{"My-Talk/deck.json", "My-Talk/slides/slide-a.json", "My-Talk/assets/pic.png", "My-Talk/.gitignore"} {
		if !slices.Contains(names, want) {
			t.Errorf("missing %s in %v", want, names)
		}
	}
	for _, n := range names {
		if !strings.HasPrefix(n, "My-Talk/") {
			t.Errorf("entry %q outside the deck folder", n)
		}
		for _, bad := range append(store.SecretFiles(), ".history") {
			if strings.Contains(n, bad) {
				t.Errorf("entry %q must not be exported", n)
			}
		}
	}
}
