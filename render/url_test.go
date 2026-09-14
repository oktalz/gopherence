package render

import (
	"strings"
	"testing"
)

func TestSafeLinkURL(t *testing.T) {
	allowed := []string{
		"https://example.com/x?y=1#z",
		"http://example.com",
		"HTTPS://EXAMPLE.COM", // scheme match is case-insensitive
		"mailto:a@b.c",
		"tel:+123",
		"assets/pic.png",
		"/view?slide=2",
		"#anchor",
		"?q=1",
		"//example.com/protocol-relative",
		"",
	}
	for _, u := range allowed {
		if got := safeLinkURL(u); got != u {
			t.Errorf("safeLinkURL(%q) = %q, want unchanged", u, got)
		}
	}
	blocked := []string{
		"javascript:alert(1)",
		"JaVaScRiPt:alert(1)",
		"jav\tascript:alert(1)", // browsers strip tabs when parsing the scheme
		"jav\nascript:alert(1)",
		" javascript:alert(1)",
		"java script:alert(1)", // over-blocked on purpose: nonsense path, zero cost
		"vbscript:x",
		"data:text/html,<script>alert(1)</script>",
		"file:///etc/passwd",
	}
	for _, u := range blocked {
		if got := safeLinkURL(u); got != "#" {
			t.Errorf("safeLinkURL(%q) = %q, want #", u, got)
		}
	}
}

func TestSafeImageURL(t *testing.T) {
	if got := safeImageURL("data:image/png;base64,AAAA"); got == "" {
		t.Error("data:image/* should be allowed for images")
	}
	if got := safeImageURL("DATA:IMAGE/PNG;base64,AAAA"); got == "" {
		t.Error("data:image/* scheme+type match should be case-insensitive")
	}
	for _, u := range []string{"data:text/html,x", "javascript:alert(1)", "blob:xyz"} {
		if got := safeImageURL(u); got != "" {
			t.Errorf("safeImageURL(%q) = %q, want empty", u, got)
		}
	}
	if got := safeImageURL("assets/a.png"); got != "assets/a.png" {
		t.Errorf("relative image URL mangled: %q", got)
	}
}

func TestSafeFrameURL(t *testing.T) {
	for _, u := range []string{"https://youtube.com/embed/x", "/local", "page.html"} {
		if got := safeFrameURL(u); got != u {
			t.Errorf("safeFrameURL(%q) = %q, want unchanged", u, got)
		}
	}
	for _, u := range []string{"javascript:alert(1)", "data:text/html,x", "data:image/png;base64,x", "blob:xyz"} {
		if got := safeFrameURL(u); got != "" {
			t.Errorf("safeFrameURL(%q) = %q, want empty", u, got)
		}
	}
}

// TestMarkdownLinkSchemeFilter exercises the full inline-markdown path: a
// javascript: link must come out inert while normal links are untouched.
func TestMarkdownLinkSchemeFilter(t *testing.T) {
	out := renderInlineMarkdown(`[click](javascript:alert(1))`)
	if want := `href="#"`; !contains(out, want) {
		t.Errorf("javascript: link not neutralized: %s", out)
	}
	out = renderInlineMarkdown(`[ok](https://example.com/a)`)
	if want := `href="https://example.com/a"`; !contains(out, want) {
		t.Errorf("https link mangled: %s", out)
	}
	out = renderInlineMarkdown(`![x](javascript:alert(1))`)
	if want := `src=""`; !contains(out, want) {
		t.Errorf("javascript: image not neutralized: %s", out)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
