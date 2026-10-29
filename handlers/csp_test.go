package handlers

import (
	"strings"
	"testing"

	"github.com/oktalz/gopherence/ui"
)

// TestCSPHasNoUnsafeInlineScripts pins the hardening: script-src must be
// hash-based, never 'unsafe-inline' (which would re-enable injected inline
// scripts, inline on*= handlers, and javascript: navigation).
func TestCSPHasNoUnsafeInlineScripts(t *testing.T) {
	scriptSrc := ""
	for _, dir := range strings.Split(cspPolicy, ";") {
		if d := strings.TrimSpace(dir); strings.HasPrefix(d, "script-src ") {
			scriptSrc = d
		}
	}
	if scriptSrc == "" {
		t.Fatalf("no script-src directive in policy: %s", cspPolicy)
	}
	if strings.Contains(scriptSrc, "'unsafe-inline'") {
		t.Fatalf("script-src must not carry 'unsafe-inline': %s", scriptSrc)
	}
	if !strings.Contains(scriptSrc, "'sha256-") {
		t.Fatalf("script-src carries no inline-script hashes: %s", scriptSrc)
	}
	// style-src intentionally keeps 'unsafe-inline' (per-element style= attrs).
	if !strings.Contains(cspPolicy, "style-src 'self' 'unsafe-inline'") {
		t.Fatalf("style-src changed unexpectedly: %s", cspPolicy)
	}
}

// TestCSPCoversEveryServedInlineScript re-derives the hash set from every
// page the server can emit and asserts each hash is allowlisted. If someone
// adds an inline <script> to a page but forgets to feed that page into
// buildCSPPolicy, this fails instead of the page silently breaking in the
// browser.
func TestCSPCoversEveryServedInlineScript(t *testing.T) {
	pages := map[string][]byte{
		"viewer":           ui.ViewerHTML(),
		"editor":           ui.Editor,
		"presenter":        ui.Presenter,
		"print":            ui.Print,
		"login":            ui.Login,
		"admin":            adminHTML,
		"printReadyScript": []byte(printReadyScript),
	}
	for name, page := range pages {
		for _, h := range inlineScriptHashes(page) {
			if !strings.Contains(cspPolicy, "'"+h+"'") {
				t.Errorf("page %s has inline script %s not allowlisted in CSP", name, h)
			}
		}
	}
	// Sanity: the extraction itself found scripts (a regex regression that
	// matches nothing would make the test above pass vacuously).
	if n := len(inlineScriptHashes(ui.Editor, ui.Print, adminHTML)); n < 3 {
		t.Fatalf("inline script extraction found only %d blocks — regex regression?", n)
	}
	// No page may use inline event-handler attributes: hash-based script-src
	// does not execute them. (Word-boundary-ish check keeps false positives
	// like "on=..." in text out; the common handlers all match on<alpha>=".)
	for name, page := range pages {
		low := strings.ToLower(string(page))
		for _, attr := range []string{"onclick=\"", "onload=\"", "onerror=\"", "onsubmit=\"", "oninput=\"", "onchange=\""} {
			if strings.Contains(low, " "+attr) {
				t.Errorf("page %s uses inline handler %s — dead under hash-based CSP", name, attr)
			}
		}
	}
}
