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

// readyHTML is a minimal page that sets the window.__printReady sentinel the
// CDP exporter polls for, so the headless render completes deterministically.
const readyHTML = `<!doctype html><html><head>
<style>@page{size:13.333in 7.5in;margin:0}</style>
<script>window.__printReady=true;</script></head>
<body><h1>%s</h1></body></html>`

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
		_, _ = w.Write([]byte(strings.Replace(readyHTML, "%s", "hello pdf", 1)))
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	data, err := Generate(ctx, Options{URL: srv.URL})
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

// TestCaptureBatch_RendersPNGs drives the one-browser/multi-target PNG path
// end-to-end across a few pages. Skips without Chrome.
func TestCaptureBatch_RendersPNGs(t *testing.T) {
	if _, err := Find(); err != nil {
		t.Skipf("no chrome available: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(strings.Replace(readyHTML, "%s", "shot", 1)))
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	jobs := []ScreenshotJob{
		{URL: srv.URL, Width: 400, Height: 300},
		{URL: srv.URL, Width: 400, Height: 300},
		{URL: srv.URL, Width: 400, Height: 300},
	}
	shots, err := CaptureBatch(ctx, "", jobs, 2)
	if err != nil {
		t.Fatalf("CaptureBatch: %v", err)
	}
	if len(shots) != len(jobs) {
		t.Fatalf("got %d shots, want %d", len(shots), len(jobs))
	}
	for i, s := range shots {
		if !strings.HasPrefix(string(s), "\x89PNG\r\n\x1a\n") {
			t.Errorf("shot %d missing PNG magic", i)
		}
	}
}

func first(b []byte, n int) string {
	if len(b) < n {
		n = len(b)
	}
	return string(b[:n])
}
