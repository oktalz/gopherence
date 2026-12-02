package ui

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestServeStatic_ETagRevalidation(t *testing.T) {
	get := func(hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/static/editor.js", nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		ServeStatic(rec, req)
		return rec
	}

	first := get(map[string]string{"Accept-Encoding": "gzip"})
	if first.Code != http.StatusOK {
		t.Fatalf("status = %d", first.Code)
	}
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag")
	}
	if first.Header().Get("Content-Encoding") != "gzip" || first.Body.Len() == 0 {
		t.Fatal("expected a gzipped body")
	}
	if cc := first.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("Cache-Control = %q", cc)
	}

	for _, inm := range []string{etag, "W/" + etag, `"x", ` + etag, "*"} {
		rec := get(map[string]string{"If-None-Match": inm, "Accept-Encoding": "gzip"})
		if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
			t.Fatalf("If-None-Match %q: status %d, body %d bytes", inm, rec.Code, rec.Body.Len())
		}
	}

	if rec := get(map[string]string{"If-None-Match": `"stale"`}); rec.Code != http.StatusOK ||
		rec.Header().Get("Content-Encoding") != "" || rec.Header().Get("ETag") != etag {
		t.Fatalf("stale tag: status %d, encoding %q", rec.Code, rec.Header().Get("Content-Encoding"))
	}

	if rec := get(nil); rec.Code != http.StatusOK {
		t.Fatalf("identity: status %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/static/../ui.go", nil)
	rec := httptest.NewRecorder()
	ServeStatic(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("traversal: status %d", rec.Code)
	}
}
