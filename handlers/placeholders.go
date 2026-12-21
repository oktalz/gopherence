package handlers

import (
	"net/http"
	"net/textproto"
	"regexp"
	"strings"

	"github.com/oktalz/gopherence/model"
)

// Session placeholders
//
// Slide text and code may carry {{user.<key>}} and {{header.<Name>}} tokens,
// optionally with a fallback after a pipe: {{user.name|guest}}.
//
//   - user.username, user.name, user.role, user.image: from the session
//     (admin display name / avatar come from the admin users file; name falls
//     back to username).
//   - user.handle, user.slug: DNS-safe short names derived from username
//     (lowercase a-z0-9 and '-', usable in Kubernetes / kind names). For
//     "zlatko.bratkovic@gmail.com": handle "zlatko" (local part up to the
//     first '.' or '+'), slug "zlatko-bratkovic" (whole local part).
//   - user.field.<key>: a viewer-login extra field captured for this session.
//   - header.<Name>: a request header, only if listed in the server's
//     GOPHERENCE_EXPOSED_HEADERS allowlist (and never a credential header).
//   - session.<name>: a value the viewer set in their own browser (an "ask"
//     click action, or a terminal's captured result). The server never
//     stores it: the browser sends its values with each run request.
//
// Display: the browser fetches the values from /api/me and fills tokens in
// the rendered DOM (ui/static/placeholders.js) — rendered slide HTML stays
// identical for everyone, so render/ETag/offline caches are unaffected.
//
// Opt-in: only elements with content.placeholders=true are touched (render
// marks them data-placeholders="1"); everywhere else braces stay literal, so
// Go templates and the like display as written.
//
// Execution: /api/code/splice and /api/terminal/run (admin-only) expand the
// tokens server-side from the caller's own session, when the request says
// the element opted in (placeholders: true), so what runs is the
// admin's values, not whatever the browser claims. session.* is the one
// exception: those values are the caller's own input by design, and only
// reach a run that the same caller is allowed to start. A run whose command or
// spliced code was personalised is private: not broadcast to other tabs and
// not persisted, because its output belongs to one session.
//
// The token grammar is mirrored in placeholders.js — keep the two in sync.

var placeholderRe = regexp.MustCompile(`\{\{\s*((?:user|header|session)\.[A-Za-z0-9_.-]+)\s*(?:\|([^{}]*))?\}\}`)

// deniedHeaders can never be exposed, even when an operator lists them:
// they carry credentials or CSRF material.
var deniedHeaders = map[string]bool{
	"Cookie":              true,
	"Set-Cookie":          true,
	"Authorization":       true,
	"Proxy-Authorization": true,
	"Proxy-Authenticate":  true,
	"X-Csrf-Token":        true,
}

// normalizeExposedHeaders canonicalises the operator allowlist, dropping
// blanks and denied names.
func normalizeExposedHeaders(names []string) []string {
	out := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, n := range names {
		c := textproto.CanonicalMIMEHeaderKey(strings.TrimSpace(n))
		if c == "" || deniedHeaders[c] || strings.HasPrefix(c, "Proxy-") || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	return out
}

// placeholderVars collects the token values for the caller's session. Keys
// are lowercase ("user.name", "user.field.phone", "header.x-remote-user").
// Unauthenticated callers get only the exposed headers.
func (d *deps) placeholderVars(r *http.Request) map[string]string {
	vars := map[string]string{}
	if username, role, ok := d.identityFromRequest(r); ok {
		vars["user.username"] = username
		vars["user.role"] = role
		name, image := d.adminIdentity(username)
		if name == "" {
			name = username
		}
		vars["user.name"] = name
		vars["user.handle"], vars["user.slug"] = userHandles(username)
		if image != "" {
			vars["user.image"] = image
		}
		for k, v := range d.fieldsFromRequest(r) {
			vars["user.field."+strings.ToLower(k)] = v
		}
	}
	for _, h := range d.exposedHeaders {
		if v := r.Header.Get(h); v != "" {
			vars["header."+strings.ToLower(h)] = v
		}
	}
	return vars
}

// expandDeckVars fills {{deck.*}} in text about to run. The viewer sends
// rendered (already filled) text; the editor sends the raw element.
func (d *deps) expandDeckVars(s string) string {
	if !strings.Contains(s, "{{") {
		return s
	}
	deck, err := d.st.ReadDeck()
	if err != nil {
		return s
	}
	return model.ExpandDeckVars(s, deck.Vars)
}

// Caps on browser-supplied session values; anything outside is ignored.
const (
	sessionVarsMax     = 64
	sessionVarValueMax = 4096
)

var sessionVarNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// runVars is placeholderVars plus the session.* values sent with a run.
func (d *deps) runVars(r *http.Request, session map[string]string) map[string]string {
	vars := d.placeholderVars(r)
	if len(session) > sessionVarsMax {
		return vars
	}
	// Names are case-insensitive; the browser already sends them lowercased,
	// so when two differ only in case the exact lowercase one wins.
	for k, v := range session {
		if !sessionVarNameRe.MatchString(k) || len(v) > sessionVarValueMax {
			continue
		}
		lk := strings.ToLower(k)
		if _, taken := session[lk]; taken && lk != k {
			continue
		}
		vars["session."+lk] = v
	}
	return vars
}

// userHandles derives DNS-1123-safe short names from a username or email:
// handle = local part up to the first '.' or '+', slug = whole local part
// (before any '+' tag). Runs of other characters become one '-'; capped at
// 30 chars so "demo-<handle>" stays well inside name limits.
func userHandles(username string) (handle, slug string) {
	local, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(username)), "@")
	local, _, _ = strings.Cut(local, "+")
	first, _, _ := strings.Cut(local, ".")
	return dnsLabel(first), dnsLabel(local)
}

func dnsLabel(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
		} else if b.Len() > 0 && !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.TrimRight(b.String(), "-")
	if len(out) > 30 {
		out = strings.TrimRight(out[:30], "-")
	}
	return out
}

// expandPlaceholders replaces every token in s. A token with no value takes
// its fallback, or the empty string. found reports whether s held any token,
// so callers can tell a personalised payload from a plain one.
func expandPlaceholders(s string, vars map[string]string) (out string, found bool) {
	if !strings.Contains(s, "{{") {
		return s, false
	}
	out = placeholderRe.ReplaceAllStringFunc(s, func(tok string) string {
		found = true
		m := placeholderRe.FindStringSubmatch(tok)
		if v, ok := vars[strings.ToLower(m[1])]; ok && v != "" {
			return v
		}
		return strings.TrimSpace(m[2])
	})
	return out, found
}
