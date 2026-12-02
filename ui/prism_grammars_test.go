package ui

import (
	"testing"
	"testing/fstest"
)

func TestDeckGrammar(t *testing.T) {
	assets := fstest.MapFS{
		"prism-haproxy.js":        {Data: []byte("root")},
		"prism/prism-haproxy.js":  {Data: []byte("sub")},
		"prism-nginx.min.js":      {Data: []byte("nginx")},
		"prism/prism-go-x.min.js": {Data: []byte("gox")},
		"prism/prism-gox.js":      {Data: []byte("plain")},
		"prism/prism-gox.min.js":  {Data: []byte("min")},
		"img/prism-hidden.js":     {Data: []byte("not searched")},
		"prism-bad name.js":       {Data: []byte("bad")},
	}
	cases := []struct {
		lang, want string
		ok         bool
	}{
		{"haproxy", "prism/prism-haproxy.js", true}, // prism/ beats root
		{"nginx", "prism-nginx.min.js", true},
		{"go-x", "prism/prism-go-x.min.js", true},
		{"gox", "prism/prism-gox.js", true}, // .js beats .min.js
		{"hidden", "", false},
		{"../prism-haproxy", "", false},
		{"bad name", "", false},
		{"missing", "", false},
	}
	for _, c := range cases {
		got, ok := DeckGrammar(assets, c.lang)
		if got != c.want || ok != c.ok {
			t.Errorf("DeckGrammar(%q) = %q, %v; want %q, %v", c.lang, got, ok, c.want, c.ok)
		}
	}

	all := DeckGrammars(assets)
	want := map[string]string{
		"haproxy": "prism/prism-haproxy.js",
		"nginx":   "prism-nginx.min.js",
		"go-x":    "prism/prism-go-x.min.js",
		"gox":     "prism/prism-gox.js",
	}
	if len(all) != len(want) {
		t.Fatalf("DeckGrammars = %v, want %v", all, want)
	}
	for k, v := range want {
		if all[k] != v {
			t.Errorf("DeckGrammars[%q] = %q, want %q", k, all[k], v)
		}
	}
	if DeckGrammars(nil) != nil {
		t.Error("DeckGrammars(nil) should be nil")
	}
}

func TestGrammarComponentLang(t *testing.T) {
	for name, want := range map[string]string{
		"prism-haproxy.min.js":   "haproxy",
		"prism-go-module.min.js": "go-module",
		"prism-haproxy.js":       "",
		"prism-.min.js":          "",
		"foo.min.js":             "",
		"prism-a/b.min.js":       "",
	} {
		got, ok := GrammarComponentLang(name)
		if got != want && ok || (want != "") != ok {
			t.Errorf("GrammarComponentLang(%q) = %q, %v; want %q", name, got, ok, want)
		}
	}
}
