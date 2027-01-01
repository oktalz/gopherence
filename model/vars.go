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
			if v := deckValue(m[1], vars); v != "" {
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

// startVars are the values given at server start (--var). They win over
// Deck.Vars of the same name and are never written to the deck.
var startVars map[string]string

// SetStartVars sets the start values; call it once, before serving.
func SetStartVars(vars map[string]string) { startVars = vars }

// deckValue returns the value of one deck variable: start value first.
func deckValue(name string, vars map[string]string) string {
	if v, ok := startVars[name]; ok {
		return v
	}
	return vars[name]
}

// Excluded reports whether the slide's OnlyIf condition fails for the deck
// values vars. The forms are "name=value" and "name!=value"; a bare "name"
// asks for any non-empty value. An excluded slide is left out of the viewer,
// the presenter, print and exports; the editor still shows it.
func (s *Slide) Excluded(vars map[string]string) bool {
	return !condHolds(s.OnlyIf, vars)
}

// condHolds evaluates an OnlyIf condition; an empty one always holds.
func condHolds(cond string, vars map[string]string) bool {
	cond = strings.TrimSpace(cond)
	if cond == "" {
		return true
	}
	if name, want, ok := strings.Cut(cond, "!="); ok {
		return deckValue(strings.TrimSpace(name), vars) != strings.TrimSpace(want)
	}
	if name, want, ok := strings.Cut(cond, "="); ok {
		return deckValue(strings.TrimSpace(name), vars) == strings.TrimSpace(want)
	}
	return deckValue(cond, vars) != ""
}

// Resolve returns the action in force for the deck values vars: the first
// one along the Else chain whose OnlyIf holds, or nil when none does.
func (c *ClickAction) Resolve(vars map[string]string) *ClickAction {
	// The bound stops a chain that a hand-edited file made too long.
	for range 16 {
		if c == nil || condHolds(c.OnlyIf, vars) {
			return c
		}
		c = c.Else
	}
	return nil
}
