package render

import "strings"

// Author-supplied URLs land in href/src attributes. writeEsc prevents
// attribute breakout, but escaping does not police the *scheme*: a
// `javascript:` href executes in the viewer's origin when clicked, which
// turns any editor account (or any client at all under --no-admin) into
// stored XSS against every viewer. The scheme — not the escaping — is the
// boundary, so every author URL that reaches an <a href>, <iframe src>,
// <object data> or <embed src> goes through one of the allowlists below.
//
// Scheme sniffing is deliberately stricter than URL parsing: everything at
// or below 0x20 is stripped first (browsers ignore tab/CR/LF anywhere in a
// URL, so "jav\tascript:" is executable), and a '/', '?' or '#' before the
// first ':' means the URL is relative — same-origin, safe. A URL that only
// LOOKS like it has a dangerous scheme after space-stripping is rejected
// too; over-blocking a nonsense path costs nothing.
//
// The client mirror lives in ui/static/markdown.js (Slides.md.safeLinkURL /
// safeImageURL / safeFrameURL) — keep the two in sync.

// urlScheme returns the lowercased scheme of raw ("" for scheme-less /
// relative URLs), ignoring characters <= 0x20 the way browsers do.
func urlScheme(raw string) string {
	buf := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		if c := raw[i]; c > 0x20 {
			buf = append(buf, c)
		}
	}
	for i := 0; i < len(buf); i++ {
		switch buf[i] {
		case ':':
			return strings.ToLower(string(buf[:i]))
		case '/', '?', '#':
			return ""
		}
	}
	return ""
}

// safeLinkURL vets a URL destined for an <a href>. Returns the input when
// the scheme is allowed, "#" (an inert in-page reference) otherwise.
func safeLinkURL(raw string) string {
	switch urlScheme(raw) {
	case "", "http", "https", "mailto", "tel":
		return raw
	}
	return "#"
}

// safeImageURL vets a URL destined for an <img src>. data:image/* is
// allowed — CSP img-src permits it and image decoding can't script.
func safeImageURL(raw string) string {
	switch urlScheme(raw) {
	case "", "http", "https":
		return raw
	case "data":
		lower := strings.ToLower(strings.Map(func(r rune) rune {
			if r <= 0x20 {
				return -1
			}
			return r
		}, raw))
		if strings.HasPrefix(lower, "data:image/") {
			return raw
		}
	}
	return ""
}

// safeFrameURL vets a URL destined for an <iframe src>, <object data> or
// <embed src>. Only network schemes: a data:/blob:/javascript: frame would
// run script, and for iframes a javascript: src executes in the PARENT's
// origin.
func safeFrameURL(raw string) string {
	switch urlScheme(raw) {
	case "", "http", "https":
		return raw
	}
	return ""
}
