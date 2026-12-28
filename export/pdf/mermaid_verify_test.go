package pdf

// Manual verification of the vendored mermaid bundle across diagram types:
// every mermaid element in the deck must render to a real SVG on the print
// page (what the PDF/PNG export captures) — no error diagram, no empty host,
// no page errors. Run against a private server whose deck has one mermaid
// element per slide, e.g.:
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestMermaidVerify -v
//
// GOPHERENCE_VERIFY_SHOTS=<dir> also saves mermaid-<n>-<type>.png per slide,
// for comparing a library bump against the previous version. Each element is
// reported with the mermaid version it was written for (content.engineVersion,
// "pre-tracking" when unstamped), so after a major bump a failure says which
// version's syntax broke.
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

const mermaidProbeJS = `(() => {
  const hosts = [...document.querySelectorAll('.el-mermaid')];
  return JSON.stringify({
    errs: window.__errs || [],
    els: hosts.map(h => {
      const svg = h.querySelector('svg');
      const vb = svg ? (svg.getAttribute('viewBox') || '').split(/[\s,]+/).map(Number) : [];
      return {
        v: h.dataset.engineVersion || '',
        type: svg ? (svg.getAttribute('aria-roledescription') || '') : '',
        w: vb[2] || 0, h: vb[3] || 0,
        text: svg ? svg.querySelectorAll('text, foreignObject').length : 0,
      };
    }),
  });
})()`

func TestMermaidVerify(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	shots := environment.Getenv("VERIFY_SHOTS")
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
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
	count := len(slides)
	if count == 0 {
		t.Fatal("deck has no slides")
	}

	b, err := launchBrowser(ctx, "")
	if err != nil {
		t.Fatalf("launch chrome: %v", err)
	}
	defer b.Close()

	for i := 1; i <= count; i++ {
		targetID, sessionID, err := b.newPage(ctx)
		if err != nil {
			t.Fatalf("newPage: %v", err)
		}
		_, err = b.cdp.call(ctx, sessionID, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
			"source": `window.__errs = [];
				document.addEventListener('securitypolicyviolation', e => __errs.push('csp: ' + e.violatedDirective + ' ' + e.blockedURI));
				window.addEventListener('error', e => __errs.push('error: ' + e.message));
				window.addEventListener('unhandledrejection', e => __errs.push('rejection: ' + (e.reason && e.reason.message || e.reason)));`,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.navigateAndWait(ctx, sessionID, fmt.Sprintf("%s/print?for=png&range=%d", base, i), 1920, 1080); err != nil {
			t.Fatalf("slide %d: %v", i, err)
		}
		raw, err := cdpEval(ctx, b, sessionID, mermaidProbeJS)
		if err != nil {
			t.Fatalf("slide %d probe: %v", i, err)
		}
		var p struct {
			Errs []string `json:"errs"`
			Els  []struct {
				V    string  `json:"v"`
				Type string  `json:"type"`
				W    float64 `json:"w"`
				H    float64 `json:"h"`
				Text int     `json:"text"`
			} `json:"els"`
		}
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatalf("slide %d: decode %q: %v", i, raw, err)
		}
		for _, e := range p.Errs {
			t.Errorf("slide %d: page error: %s", i, e)
		}
		typ := "none"
		for j, e := range p.Els {
			typ = e.Type
			at := fmt.Sprintf("slide %d el %d (written for mermaid %s, bundled %s)", i, j, engineLabel(e.V), model.Engines["mermaid"].Version)
			t.Logf("%s: type=%q viewBox=%.0fx%.0f labels=%d", at, e.Type, e.W, e.H, e.Text)
			switch {
			case e.Type == "":
				t.Errorf("%s: no SVG rendered", at)
			case e.Type == "error":
				t.Errorf("%s: mermaid error diagram", at)
			case e.W <= 0 || e.H <= 0:
				t.Errorf("%s: empty viewBox", at)
			}
		}
		if shots != "" {
			png, err := b.screenshot(ctx, sessionID, "png", 0)
			if err != nil {
				t.Fatalf("screenshot: %v", err)
			}
			_ = os.WriteFile(filepath.Join(shots, fmt.Sprintf("mermaid-%02d-%s.png", i, typ)), png, 0o644)
		}
		b.closePage(targetID)
	}
}

// engineLabel renders a stamped engine version for test output.
func engineLabel(v string) string {
	if v == "" {
		return "pre-tracking"
	}
	return v
}
