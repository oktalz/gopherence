package pdf

// Manual verification for {{user.*}} / {{header.*}} slide placeholders.
// Needs a --no-admin server started with GOPHERENCE_EXPOSED_HEADERS=X-Remote-User
// on a deck whose slide "s1" holds: text "t" with
// "Hi {{user.name|guest}} / {{header.X-Remote-User|none}} / {{user.nope|fb}}",
// code "c" with fmt.Println("Hello, {{user.name}}"), terminal "r1" that splices
// "c" into hello.txt and cats it, and terminal "r2" running
// echo "cmd {{user.name}}" — all of those with content.placeholders=true —
// plus a non-opted text "lit" with "tpl {{user.name}} {{.Name}}". Run with:
//
//	GOPHERENCE_VERIFY_URL=http://127.0.0.1:8099 go test ./export/pdf -run TestPlaceholdersVerify -v
//
// Skipped unless GOPHERENCE_VERIFY_URL is set. Not meant for CI.

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/oktalz/gopherence/environment"
)

func TestPlaceholdersVerify(t *testing.T) {
	base := environment.Getenv("VERIFY_URL")
	if base == "" {
		t.Skip("GOPHERENCE_VERIFY_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	b, err := launchBrowser(ctx, "")
	if err != nil {
		t.Fatalf("launch chrome: %v", err)
	}
	defer b.Close()

	open := func(path string) string {
		targetID, sid, err := b.newPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { b.closePage(targetID) })
		for _, c := range []struct {
			m string
			p map[string]any
		}{
			{"Page.enable", nil},
			{"Network.enable", nil},
			{"Network.setExtraHTTPHeaders", map[string]any{"headers": map[string]string{"X-Remote-User": "zb"}}},
			{"Emulation.setDeviceMetricsOverride", map[string]any{"width": 1400, "height": 900, "deviceScaleFactor": 1, "mobile": false}},
			{"Page.navigate", map[string]any{"url": base + path}},
		} {
			if _, err := b.cdp.call(ctx, sid, c.m, c.p); err != nil {
				t.Fatalf("%s: %v", c.m, err)
			}
		}
		return sid
	}
	waitFor := func(sid, what, expr string) string {
		deadline := time.Now().Add(20 * time.Second)
		for {
			v, err := cdpEval(ctx, b, sid, expr)
			if err == nil && v != "" && v != "null" && v != "false" {
				return v
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s (last %q, err %v)", what, v, err)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}

	// Viewer: prose, code (highlighted after fill), personal flag.
	sid := open("/view")
	text := waitFor(sid, "text element", `document.querySelector('.el-text[data-el-id="t"]')?.textContent.trim()`)
	if text != "Hi anonymous / zb / fb" {
		t.Errorf("viewer text = %q", text)
	}
	if lit, _ := cdpEval(ctx, b, sid, `document.querySelector('.el-text[data-el-id="lit"]')?.textContent.trim()`); lit != "tpl {{user.name}} {{.Name}}" {
		t.Errorf("non-opted text changed: %q", lit)
	}
	code := waitFor(sid, "code", `(() => { const c = document.querySelector('.el-code[data-el-id="c"] code'); return c && c.querySelector('.token') ? c.textContent : ''; })()`)
	if !strings.Contains(code, `"Hello, anonymous"`) {
		t.Errorf("viewer code = %q", code)
	}
	if v, _ := cdpEval(ctx, b, sid, `document.querySelector('.el-code[data-el-id="c"]').dataset.personal || ''`); v != "1" {
		t.Errorf("code not marked personal: %q", v)
	}

	// Runs: spliced code and a command token, both with this session's value.
	for _, tc := range []struct{ el, want string }{{"r1", `fmt.Println("Hello, anonymous")`}, {"r2", "cmd anonymous"}} {
		if _, err := cdpEval(ctx, b, sid, `document.querySelector('.el-terminal-box[data-el-id="`+tc.el+`"]').parentElement.querySelector('button').click()`); err != nil {
			t.Fatalf("%s click run: %v", tc.el, err)
		}
		out := waitFor(sid, tc.el+" output", `(() => { const o = document.querySelector('.el-terminal-box[data-el-id="`+tc.el+`"] .el-terminal-out'); return o && o.textContent.includes(`+"`"+tc.want+"`"+`) ? o.textContent : ''; })()`)
		t.Logf("%s output: %q", tc.el, out)
		// Private: nothing persisted server-side.
		resp, err := http.Get(base + "/api/terminal/output?slide=s1&el=" + tc.el)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if strings.Contains(string(body), "anonymous") {
			t.Errorf("%s run persisted: %d %s", tc.el, resp.StatusCode, body)
		}
	}

	// Print/export: fallbacks only, no session values.
	psid := open("/print")
	ptext := waitFor(psid, "print text", `document.querySelector('.el-text[data-el-id="t"]')?.textContent.trim()`)
	if ptext != "Hi guest / none / fb" {
		t.Errorf("print text = %q", ptext)
	}
	pcode := waitFor(psid, "print code", `document.querySelector('.el-code[data-el-id="c"] code')?.textContent`)
	if !strings.Contains(pcode, `"Hello, "`) {
		t.Errorf("print code = %q", pcode)
	}
}
