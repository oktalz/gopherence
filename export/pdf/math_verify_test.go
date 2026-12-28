package pdf

// Manual verification of the vendored KaTeX bundle: every math element and
// inline $…$ span in the deck must render on the print page (what the
// PDF/PNG export captures) — KaTeX markup present, no .katex-error, no
// "Math error" fallback, no page errors, and every KaTeX web font in use
// actually loaded. Run against a private server, e.g.:
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestMathVerify -v
//
// GOPHERENCE_VERIFY_SHOTS=<dir> also saves math-<n>.png per slide, for
// comparing a library bump against the previous version. Math elements are
// reported with the KaTeX version they were written for (content.engineVersion);
// inline $…$ in text isn't stamped.
//
// Skipped unless GOPHERENCE_VERIFY_URL is set. Not meant for CI.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
	"github.com/oktalz/gopherence/model"
)

const mathProbeJS = `(() => {
  const hosts = [...document.querySelectorAll('.el-math .el-math-render, .el-math-inline')];
  const fonts = [];
  document.fonts.forEach(f => { if (/KaTeX/.test(f.family) && f.status !== 'unloaded') fonts.push(f.family + ':' + f.status); });
  return JSON.stringify({
    version: (window.katex && katex.version) || '',
    errs: window.__errs || [],
    fonts,
    els: hosts.map(h => ({
      v: h.classList.contains('el-math-inline') ? 'inline' : (h.closest('.el-math').dataset.engineVersion || ''),
      katex: !!h.querySelector('.katex, [class*="katex"]'),
      error: !!h.querySelector('.katex-error, [class*="katex-error"]') || /^Math error/.test(h.textContent),
      w: h.getBoundingClientRect().width,
      text: h.textContent.slice(0, 40),
    })),
  });
})()`

func TestMathVerify(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	shots := environment.Getenv("VERIFY_SHOTS")
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	resp, err := http.Get(base + "/api/slides")
	if err != nil {
		t.Fatal(err)
	}
	var slides []struct{ ID string }
	err = json.NewDecoder(resp.Body).Decode(&slides)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if len(slides) == 0 {
		t.Fatal("deck has no slides")
	}

	b, err := launchBrowser(ctx, "")
	if err != nil {
		t.Fatalf("launch chrome: %v", err)
	}
	defer b.Close()

	for i := 1; i <= len(slides); i++ {
		targetID, sessionID, err := b.newPage(ctx)
		if err != nil {
			t.Fatalf("newPage: %v", err)
		}
		_, err = b.cdp.call(ctx, sessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
			"source": `window.__errs = [];
				document.addEventListener('securitypolicyviolation', e => __errs.push('csp: ' + e.violatedDirective + ' ' + e.blockedURI));
				window.addEventListener('error', e => __errs.push('error: ' + e.message));`,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.navigateAndWait(ctx, sessionID, fmt.Sprintf("%s/print?for=png&range=%d", base, i), 1920, 1080); err != nil {
			t.Fatalf("slide %d: %v", i, err)
		}
		raw, err := cdpEval(ctx, b, sessionID, mathProbeJS)
		if err != nil {
			t.Fatalf("slide %d probe: %v", i, err)
		}
		var p struct {
			Version string   `json:"version"`
			Errs    []string `json:"errs"`
			Fonts   []string `json:"fonts"`
			Els     []struct {
				V     string  `json:"v"`
				Katex bool    `json:"katex"`
				Error bool    `json:"error"`
				W     float64 `json:"w"`
				Text  string  `json:"text"`
			} `json:"els"`
		}
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatalf("slide %d: decode %q: %v", i, raw, err)
		}
		t.Logf("slide %d: katex %s, fonts %v", i, p.Version, p.Fonts)
		if p.Version != "" && p.Version != model.Engines["math"].Version {
			t.Errorf("page runs KaTeX %s, model.Engines says %s", p.Version, model.Engines["math"].Version)
		}
		for _, e := range p.Errs {
			t.Errorf("slide %d: page error: %s", i, e)
		}
		for _, f := range p.Fonts {
			if len(f) > 7 && f[len(f)-7:] == ":error" {
				t.Errorf("slide %d: font failed to load: %s", i, f)
			}
		}
		for j, e := range p.Els {
			at := fmt.Sprintf("slide %d el %d (written for KaTeX %s, bundled %s)", i, j, engineLabel(e.V), model.Engines["math"].Version)
			t.Logf("%s: w=%.0f %q", at, e.W, e.Text)
			switch {
			case e.Error:
				t.Errorf("%s: render error: %q", at, e.Text)
			case !e.Katex:
				t.Errorf("%s: no KaTeX output", at)
			case e.W <= 0:
				t.Errorf("%s: zero width", at)
			}
		}
		if shots != "" {
			png, err := b.screenshot(ctx, sessionID, "png", 0)
			if err != nil {
				t.Fatalf("screenshot: %v", err)
			}
			_ = os.WriteFile(filepath.Join(shots, fmt.Sprintf("math-%02d.png", i)), png, 0o644)
		}
		b.closePage(targetID)
	}
}
