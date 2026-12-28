package htmlbundle

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"testing/fstest"
)

const fakeViewer = `<!doctype html>
<html><head>
<meta charset="utf-8">
<title>slides</title>
<link rel="icon" href="/favicon.svg">
<link rel="stylesheet" href="/static/viewer.css">
<script src="/static/prism/loader.js"></script>
<script>const t = '/static/prism/'; fetch('/api/deck');</script>
</head><body><div id="stage"></div></body></html>`

func buildTestZip(t *testing.T) map[string][]byte {
	t.Helper()
	staticFS := fstest.MapFS{
		"viewer.css":      {Data: []byte("body{}")},
		"prism/loader.js": {Data: []byte("Prism.autoloader.languages_path='/static/prism/components/';")},
		"chart.js":        {Data: []byte("/* chart, no static refs */")},
	}
	assetsFS := fstest.MapFS{
		"logo.png": {Data: []byte("\x89PNG-data")},
	}

	in := Input{
		IndexHTML:  []byte(fakeViewer),
		DeckJSON:   json.RawMessage(`{"title":"T","canvas":{"width":1920,"height":1080}}`),
		SlidesJSON: json.RawMessage(`[{"id":"s1"}]`),
		Slides: []Slide{{
			ID:       "s1",
			DataJSON: json.RawMessage(`{"id":"s1","title":"One"}`),
			HTML:     `<div class="slide-canvas"><img src="/assets/logo.png"><div style="background:url('/assets/bg.jpg')"></div></div><script>alert('</script>')</script>`,
		}},
		Terminal: map[string]json.RawMessage{"s1:e1": json.RawMessage(`{"lines":[{"text":"hi"}]}`)},
		StaticFS: staticFS,
		AssetsFS: assetsFS,
	}

	var buf bytes.Buffer
	if err := Build(&buf, in); err != nil {
		t.Fatalf("Build: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		out[f.Name] = b
	}
	return out
}

func TestBuild_ZipLayout(t *testing.T) {
	files := buildTestZip(t)
	for _, want := range []string{
		"index.html", "deck-data.js", "bundle-runtime.js",
		"static/viewer.css", "static/prism/loader.js", "static/chart.js",
		"assets/logo.png",
	} {
		if _, ok := files[want]; !ok {
			t.Errorf("bundle missing %q (have: %v)", want, keys(files))
		}
	}
}

func TestBuild_IndexRewriteAndInject(t *testing.T) {
	idx := string(buildTestZip(t)["index.html"])

	if strings.Contains(idx, `"/static/`) {
		t.Error("index.html still has absolute /static refs")
	}
	if !strings.Contains(idx, `"static/viewer.css"`) {
		t.Error("index.html should reference relative static/viewer.css")
	}
	if strings.Contains(idx, `"/favicon.svg"`) {
		t.Error("favicon ref should be relative")
	}
	// JS literal '/static/prism/' rewritten too.
	if strings.Contains(idx, `'/static/prism/'`) {
		t.Error("JS '/static/prism/' literal should be relative")
	}
	// Injected shim scripts present and ordered before the viewer's first script.
	di := strings.Index(idx, "deck-data.js")
	bi := strings.Index(idx, "bundle-runtime.js")
	vi := strings.Index(idx, "loader.js")
	if di < 0 || bi < 0 {
		t.Fatal("shim scripts not injected")
	}
	if !(di < bi && bi < vi) {
		t.Errorf("script order wrong: deck-data=%d bundle-runtime=%d loader=%d", di, bi, vi)
	}
	// /api stays absolute so the shim's matcher catches it.
	if !strings.Contains(idx, "'/api/deck'") {
		t.Error("/api/ refs must stay absolute for the shim to intercept")
	}
}

func TestBuild_DeckDataBaking(t *testing.T) {
	js := string(buildTestZip(t)["deck-data.js"])

	if !strings.HasPrefix(js, "window.__SLIDES_BUNDLE = ") || !strings.HasSuffix(js, ";") {
		t.Fatalf("deck-data.js wrapper wrong: %.40s…", js)
	}
	var payload struct {
		Deck     map[string]any            `json:"deck"`
		Slides   []map[string]any          `json:"slides"`
		Slide    map[string]map[string]any `json:"slide"`
		Render   map[string]string         `json:"render"`
		Terminal map[string]any            `json:"terminal"`
	}
	body := strings.TrimSuffix(strings.TrimPrefix(js, "window.__SLIDES_BUNDLE = "), ";")
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("deck-data.js is not valid JSON payload: %v", err)
	}
	if payload.Deck["title"] != "T" {
		t.Errorf("deck not baked: %v", payload.Deck)
	}
	if payload.Slide["s1"]["title"] != "One" {
		t.Errorf("slide data not baked: %v", payload.Slide)
	}
	html := payload.Render["s1"]
	if strings.Contains(html, `"/assets/`) || strings.Contains(html, `('/assets/`) {
		t.Errorf("render HTML still has absolute /assets refs: %s", html)
	}
	if !strings.Contains(html, `src="assets/logo.png"`) {
		t.Errorf("expected relative asset URL, got: %s", html)
	}
	// deck-data.js is an external script, so embedded HTML containing a literal
	// </script> must be preserved verbatim (not corrupted) — it round-trips
	// through JSON and back into the baked render string.
	if !strings.Contains(html, "</script>") {
		t.Errorf("embedded </script> in render HTML should be preserved, got: %s", html)
	}
}

func TestBuild_StaticRewrite(t *testing.T) {
	loader := string(buildTestZip(t)["static/prism/loader.js"])
	if strings.Contains(loader, "/static/prism/components/") {
		t.Errorf("loader.js absolute /static path not rewritten: %s", loader)
	}
	if !strings.Contains(loader, "'static/prism/components/'") {
		t.Errorf("loader.js should use relative path: %s", loader)
	}
	// A file not in the rewrite set is copied verbatim.
	if got := string(buildTestZip(t)["static/chart.js"]); got != "/* chart, no static refs */" {
		t.Errorf("chart.js should be copied verbatim, got: %s", got)
	}
}

func keys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// A deck grammar in assets/ lands where the autoloader looks for it and
// replaces (not duplicates) a built-in component of the same name.
func TestBuild_DeckPrismGrammars(t *testing.T) {
	in := Input{
		IndexHTML: []byte(fakeViewer),
		StaticFS: fstest.MapFS{
			"prism/components/prism-go.min.js":   {Data: []byte("builtin go")},
			"prism/components/prism-yaml.min.js": {Data: []byte("builtin yaml")},
		},
		AssetsFS: fstest.MapFS{
			"prism-haproxy.js":  {Data: []byte("deck haproxy")},
			"prism/prism-go.js": {Data: []byte("deck go")},
			"img/prism-skip.js": {Data: []byte("not a grammar dir")},
		},
	}
	var buf bytes.Buffer
	if err := Build(&buf, in); err != nil {
		t.Fatalf("Build: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	got := map[string][]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		got[f.Name] = append(got[f.Name], string(b))
	}
	for name, want := range map[string]string{
		"static/prism/components/prism-haproxy.min.js": "deck haproxy",
		"static/prism/components/prism-go.min.js":      "deck go",
		"static/prism/components/prism-yaml.min.js":    "builtin yaml",
	} {
		if len(got[name]) != 1 || got[name][0] != want {
			t.Errorf("%s = %q, want exactly one %q", name, got[name], want)
		}
	}
	if _, ok := got["static/prism/components/prism-skip.min.js"]; ok {
		t.Error("grammar outside assets/ and assets/prism/ was bundled")
	}
}
