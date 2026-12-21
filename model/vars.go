package model

import (
	"regexp"
	"strings"
)

// Deck placeholders
//
// Text, code and terminal elements that opted into placeholders may carry
// {{deck.<name>}} tokens, optionally with a fallback: {{deck.event|my talk}}.
// The values are Deck.Vars, set by the author and the same for every viewer,
// so they are filled on the server: render, print and export all show them.
// Names are case-sensitive. A missing or empty value takes the fallback.
// A value may itself carry {{user.*}} / {{header.*}} tokens: those are filled
// afterwards, per viewer, like any other session placeholder. It may also
// carry other {{deck.*}} tokens.

var deckVarRe = regexp.MustCompile(`\{\{\s*deck\.([A-Za-z0-9_.-]+)\s*(?:\|([^{}]*))?\}\}`)

// ExpandDeckVars replaces every {{deck.<name>}} token in s. A value may use
// other deck variables; the pass limit stops variables that refer in a circle.
func ExpandDeckVars(s string, vars map[string]string) string {
	for range 5 {
		if !strings.Contains(s, "{{") {
			return s
		}
		next := deckVarRe.ReplaceAllStringFunc(s, func(tok string) string {
			m := deckVarRe.FindStringSubmatch(tok)
			if v := vars[m[1]]; v != "" {
				return v
			}
			return strings.TrimSpace(m[2])
		})
		if next == s {
			return s
		}
		s = next
	}
	// Leftover circular tokens are dropped, not shown raw.
	return deckVarRe.ReplaceAllString(s, "")
}
