package pdf

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGenerate_EmptyURL(t *testing.T) {
	if _, err := Generate(context.Background(), Options{}); err == nil {
		t.Fatal("expected error for empty URL")
	}
}

// TestGenerate_RendersHTML is an end-to-end smoke test: it stands up a tiny
// HTTP server, renders it to PDF, and asserts the %PDF- magic. Skips when no
// browser is installed so the suite stays green on machines without Chrome.
func TestGenerate_RendersHTML(t *testing.T) {
	bin, err := Find()
	if err != nil {
		t.Skipf("no chrome available: %v", err)
	}
	t.Logf("using chrome at %s", bin)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><head>
<style>@page{size:13.333in 7.5in;margin:0}</style></head>
<body><h1>hello pdf</h1></body></html>`))
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	data, err := Generate(ctx, Options{URL: srv.URL, VirtualTimeBudget: 2 * time.Second})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if !strings.HasPrefix(string(data), "%PDF-") {
		t.Fatalf("output missing %%PDF- magic; got %q", first(data, 16))
	}
	if len(data) < 500 {
		t.Fatalf("suspiciously small PDF: %d bytes", len(data))
	}
}

func first(b []byte, n int) string {
	if len(b) < n {
		n = len(b)
	}
	return string(b[:n])
}
