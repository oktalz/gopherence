package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oktalz/slides/store"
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

func head(s string) string {
	if len(s) > 1200 {
		return s[:1200]
	}
	return s
}
