package ui

import (
	"io/fs"
	"regexp"
	"slices"
	"strings"
)

// A deck can ship Prism grammars for languages the app does not bundle (or
// its own variant of one it does) by dropping prism-<lang>.js into its
// assets folder. The server and the HTML bundle both serve such a file at
// the autoloader's usual /static/prism/components/prism-<lang>.min.js URL,
// so a code element with "language": "<lang>" picks it up with no other
// configuration. A deck grammar wins over the built-in one of the same name.
//
// Searched in order: assets/prism/ then assets/, and in each directory
// prism-<lang>.js before prism-<lang>.min.js.
var deckGrammarDirs = []string{"prism/", ""}

// grammarLangRe is the shape of a Prism language id ("go", "go-module",
// "markup-templating"); anything else is never looked up, which also keeps
// path separators and ".." out of the asset path.
var grammarLangRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_+-]*$`)

var grammarFileRe = regexp.MustCompile(`^prism-([a-z0-9][a-z0-9_+-]*?)(?:\.min)?\.js$`)

// DeckGrammar returns the assets-relative path of the grammar the deck
// provides for lang, if any.
func DeckGrammar(assets fs.FS, lang string) (string, bool) {
	if assets == nil || !grammarLangRe.MatchString(lang) {
		return "", false
	}
	for _, dir := range deckGrammarDirs {
		for _, ext := range []string{".js", ".min.js"} {
			p := dir + "prism-" + lang + ext
			if st, err := fs.Stat(assets, p); err == nil && st.Mode().IsRegular() {
				return p, true
			}
		}
	}
	return "", false
}

// DeckGrammars lists every grammar the deck provides as lang → assets path,
// resolved with the same precedence as DeckGrammar.
func DeckGrammars(assets fs.FS) map[string]string {
	if assets == nil {
		return nil
	}
	langs := map[string]bool{}
	for _, dir := range deckGrammarDirs {
		name := strings.TrimSuffix(dir, "/")
		if name == "" {
			name = "."
		}
		entries, err := fs.ReadDir(assets, name)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if m := grammarFileRe.FindStringSubmatch(e.Name()); m != nil {
				langs[m[1]] = true
			}
		}
	}
	out := make(map[string]string, len(langs))
	names := make([]string, 0, len(langs))
	for l := range langs {
		names = append(names, l)
	}
	slices.Sort(names)
	for _, l := range names {
		if p, ok := DeckGrammar(assets, l); ok {
			out[l] = p
		}
	}
	return out
}

// GrammarComponentLang extracts <lang> from an autoloader component file name
// ("prism-<lang>.min.js"). ok is false for anything else.
func GrammarComponentLang(name string) (string, bool) {
	if !strings.HasPrefix(name, "prism-") || !strings.HasSuffix(name, ".min.js") {
		return "", false
	}
	lang := strings.TrimSuffix(strings.TrimPrefix(name, "prism-"), ".min.js")
	return lang, grammarLangRe.MatchString(lang)
}
