package model

import "testing"

func TestExpandDeckVars(t *testing.T) {
	vars := map[string]string{"event": "HUG day", "empty": "", "product": "HUG", "title": "{{deck.product}} day", "a": "x{{deck.b}}", "b": "y{{deck.a}}", "foot": "cluster `burrow-{{user.handle|you}}`"}
	for in, want := range map[string]string{
		"at {{deck.event}}":            "at HUG day",
		"at {{ deck.event | other }}":  "at HUG day",
		"{{deck.missing|fallback}}":    "fallback",
		"{{deck.empty|fallback}}":      "fallback",
		"{{deck.title}} / {{deck.a}}|": "HUG day / xyxyx|",
		"{{deck.missing}}":             "",
		// A value may carry session tokens; they are filled later, per viewer.
		"{{deck.foot}}":               "cluster `burrow-{{user.handle|you}}`",
		"{{deck.Event|case}}":         "case",
		"{{user.name|you}} {{ .Go }}": "{{user.name|you}} {{ .Go }}",
	} {
		if got := ExpandDeckVars(in, vars); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
