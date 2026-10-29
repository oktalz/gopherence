package handlers

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oktalz/go-take/cast"
	"github.com/oktalz/go-take/web"

	"github.com/oktalz/gopherence/model"
	"github.com/oktalz/gopherence/store"
	"github.com/oktalz/gopherence/ui"
)

// demoTake has a 10s pause (capped to 1s by the header's idle limit)
// between "first" and the "second" marker.
const demoTake = `gotake 1
term 40x5 xterm-256color
idle 1
out 0.5 "$ echo first\r\nfirst\r\n"
wait 10
marker 0 "second"
out 0.5 "$ echo second\r\nsecond\r\n"
`

func newTakeDeps(t *testing.T) *deps {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "demo.take"), []byte(demoTake), 0o644); err != nil {
		t.Fatal(err)
	}
	return &deps{st: st}
}

func TestTakeRecordingTime(t *testing.T) {
	c, err := cast.Read(strings.NewReader(demoTake))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		at   string
		idle float64
		want float64
	}{
		{"", 0, -1},
		{"no-such-marker", 0, -1},
		{"second", 0, 10.5},
		{"SECOND", 0, 10.5},
		{"0.25", 0, 0.25},
		{"0:00.25", 0, 0.25},
		{"0:01.6", 0, 10.6},
		// 1.2 capped = 0.2s into the capped 10s pause after the first output
		{"1.2", 0, 1.2},
		{"1.6", 0, 10.6},
		// element limit overrides the header's
		{"3", 3, 3},
		{"4", 3, 10.5 + 0.5},
		{"99", 0, 11},
	} {
		if got := takeRecordingTime(c, tc.at, tc.idle); got < tc.want-1e-9 || got > tc.want+1e-9 {
			t.Errorf("takeRecordingTime(%q, %g) = %g, want %g", tc.at, tc.idle, got, tc.want)
		}
	}
}

func TestTakePoster(t *testing.T) {
	d := newTakeDeps(t)
	end, ok := d.takePoster(model.TakeContent{Src: "demo.take"})
	if !ok || !bytes.HasPrefix(end, []byte("<svg")) {
		t.Fatalf("poster: ok=%v %.60q", ok, end)
	}
	if !bytes.Contains(end, []byte("second")) {
		t.Error("end poster should show the second command")
	}
	first, ok := d.takePoster(model.TakeContent{Src: "demo.take", StopAt: "0:01"})
	if !ok || bytes.Contains(first, []byte("second")) || !bytes.Contains(first, []byte("first")) {
		t.Errorf("poster at the stop point should show only the first command: %s", first)
	}

	for _, src := range []string{"", "missing.take", "../demo.take", "/etc/passwd", "https://example.com/x.take"} {
		if _, ok := d.takePoster(model.TakeContent{Src: src}); ok {
			t.Errorf("src %q: expected no poster", src)
		}
	}
	if err := os.WriteFile(filepath.Join(d.st.Root(), "assets", "bad.take"), []byte("not a recording"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.takePoster(model.TakeContent{Src: "bad.take"}); ok {
		t.Error("unparsable recording: expected no poster")
	}
}

func TestGetTakePoster(t *testing.T) {
	d := newTakeDeps(t)
	rec := httptest.NewRecorder()
	d.getTakePoster(rec, httptest.NewRequest(http.MethodGet, "/api/take/poster?src=demo.take&poster=second", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/svg+xml" {
		t.Errorf("Content-Type = %q", ct)
	}
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Error("SVG must be served with a locked-down CSP")
	}
	etag := rec.Header().Get("ETag")

	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/take/poster?src=demo.take&poster=second", nil)
	req.Header.Set("If-None-Match", etag)
	d.getTakePoster(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Errorf("revalidation: status %d, want 304", rec.Code)
	}

	rec = httptest.NewRecorder()
	d.getTakePoster(rec, httptest.NewRequest(http.MethodGet, "/api/take/poster?src=nope.take", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing recording: status %d, want 404", rec.Code)
	}
}

func TestGetTakeInfo(t *testing.T) {
	d := newTakeDeps(t)
	for _, tc := range []struct{ query, want string }{
		// header idle limit (1s) caps the 10s pause before the marker
		{"src=demo.take", `{"markers":[{"label":"second","t":1.5}],"duration":2}`},
		{"src=demo.take&idle=100", `{"markers":[{"label":"second","t":10.5}],"duration":11}`},
	} {
		rec := httptest.NewRecorder()
		d.getTakeInfo(rec, httptest.NewRequest(http.MethodGet, "/api/take/info?"+tc.query, nil))
		var got bytes.Buffer
		_ = json.Compact(&got, rec.Body.Bytes())
		if rec.Code != http.StatusOK || got.String() != tc.want {
			t.Errorf("%s: %d %s, want %s", tc.query, rec.Code, got.String(), tc.want)
		}
	}
	for _, q := range []string{"src=missing.take", "src=../x.take", "src=https://example.com/a.take", ""} {
		rec := httptest.NewRecorder()
		d.getTakeInfo(rec, httptest.NewRequest(http.MethodGet, "/api/take/info?"+q, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%q: status %d, want 404", q, rec.Code)
		}
	}
}

// The vendored player must be the one from the go-take version in go.mod,
// so the server-rendered posters and the player agree. After bumping
// go-take: cp "$(go list -m -f '{{.Dir}}' github.com/oktalz/go-take)/web/static/gotake-player.js" ui/static/gotake/
func TestVendoredGotakePlayerMatchesModule(t *testing.T) {
	sfs, err := ui.StaticFS()
	if err != nil {
		t.Fatal(err)
	}
	got, err := fs.ReadFile(sfs, "gotake/gotake-player.js")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, web.PlayerJS()) {
		t.Fatal("ui/static/gotake/gotake-player.js differs from the go-take module's; re-copy it (see test comment)")
	}
}
