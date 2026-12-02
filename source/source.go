// Package source materialises a deck from somewhere other than a local
// directory — a git repository or a .tar.gz archive — into a temporary
// directory the server can run from. A source may hold several decks (any
// directory with a deck.json); the caller names one, or one is picked
// automatically / interactively.
package source

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/oktalz/gopherence/store"
	"golang.org/x/term"
)

const deckFile = "deck.json"

// Source is a fetched deck. Cleanup removes the whole temporary tree and is
// safe to call more than once.
type Source struct {
	Dir     string // absolute deck directory, ready for store.Open
	Root    string // absolute root of the fetched tree (clone / unpacked archive)
	Cleanup func()
}

// tempTree creates a fresh temp dir for a fetch and returns it with a
// cleanup func that removes it. Callers run cleanup themselves when the
// fetch fails, and hand it to the returned Source when it succeeds.
func tempTree(kind string) (dir string, cleanup func(), err error) {
	dir, err = os.MkdirTemp("", "gopherence-"+kind+"-")
	if err != nil {
		return "", nil, fmt.Errorf("%s: create temp dir: %w", kind, err)
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

// finish resolves the deck inside tree (the fetched content root), strips
// committed credentials and builds the Source. kind prefixes error messages.
func finish(kind, tree, want string, cleanup func()) (*Source, error) {
	// Resolve symlinks in the root (e.g. /tmp → /private/tmp on macOS) so the
	// containment check below compares like with like.
	tree, err := filepath.EvalSymlinks(tree)
	if err != nil {
		return nil, fmt.Errorf("%s: resolve dir: %w", kind, err)
	}
	rel, err := pickDeck(tree, want)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", kind, err)
	}
	dir, err := resolveInside(tree, rel)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", kind, err)
	}
	stripSecrets(dir)
	return &Source{Dir: dir, Root: tree, Cleanup: cleanup}, nil
}

// FindDecks returns the root-relative (slash-separated) directories under
// root that contain a deck.json, sorted. "." means root itself. Hidden
// directories (.git, .history, …) and node_modules are skipped.
func FindDecks(root string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if p != root {
			name := d.Name()
			if strings.HasPrefix(name, ".") || name == "node_modules" {
				return filepath.SkipDir
			}
		}
		fi, err := os.Lstat(filepath.Join(p, deckFile))
		if err != nil || !fi.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(out)
	return out, err
}

// pickDeck chooses the deck directory: the requested path when given (it must
// hold a deck.json — store.Open would otherwise silently create an empty
// deck), the only candidate when there is one, or an interactive choice.
func pickDeck(root, want string) (string, error) {
	decks, err := FindDecks(root)
	if err != nil {
		return "", fmt.Errorf("scan: %w", err)
	}

	if want != "" {
		rel := filepath.ToSlash(filepath.Clean(strings.Trim(want, "/")))
		if rel == "" {
			rel = "."
		}
		for _, d := range decks {
			if d == rel {
				return rel, nil
			}
		}
		return "", fmt.Errorf("%q has no deck.json%s", want, candidates(decks))
	}

	switch len(decks) {
	case 0:
		return "", errors.New("no deck.json found anywhere in it")
	case 1:
		log.Printf("gopherence: using deck %q", decks[0])
		return decks[0], nil
	}
	if !isTerminal(os.Stdin) {
		return "", fmt.Errorf("found %d decks, choose one with --deck-path%s", len(decks), candidates(decks))
	}
	return prompt(os.Stdin, os.Stderr, decks)
}

func candidates(decks []string) string {
	if len(decks) == 0 {
		return " (no decks found)"
	}
	return "; available: " + strings.Join(decks, ", ")
}

// prompt asks the operator to pick one of decks by number or by path.
func prompt(in io.Reader, out io.Writer, decks []string) (string, error) {
	fmt.Fprintln(out, "Found several decks:")
	for i, d := range decks {
		fmt.Fprintf(out, "  %d) %s\n", i+1, d)
	}
	sc := bufio.NewScanner(in)
	for range 3 {
		fmt.Fprintf(out, "Pick a deck [1-%d]: ", len(decks))
		if !sc.Scan() {
			break
		}
		ans := strings.TrimSpace(sc.Text())
		if n, err := strconv.Atoi(ans); err == nil && n >= 1 && n <= len(decks) {
			return decks[n-1], nil
		}
		for _, d := range decks {
			if d == strings.Trim(ans, "/") {
				return d, nil
			}
		}
		fmt.Fprintln(out, "  not a valid choice")
	}
	return "", errors.New("no deck selected")
}

// resolveInside joins rel onto root and verifies the result — after symlink
// resolution — is still inside root, so a symlink in the source can't point
// the server at an arbitrary directory on the host.
func resolveInside(root, rel string) (string, error) {
	if rel != "." && !filepath.IsLocal(filepath.FromSlash(rel)) {
		return "", fmt.Errorf("path %q escapes the source", rel)
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return "", fmt.Errorf("resolve %q: %w", rel, err)
	}
	if r, err := filepath.Rel(root, dir); err != nil || (r != "." && !filepath.IsLocal(r)) {
		return "", fmt.Errorf("path %q escapes the source", rel)
	}
	return dir, nil
}

// stripSecrets removes credential sidecars that came with the source. A
// committed .passcode.json or .auth-tokens.json would let whoever produced
// the source edit the deck and run terminal commands on this host; a fresh
// passcode is generated at startup instead.
func stripSecrets(dir string) {
	for _, name := range store.SecretFiles() {
		p := filepath.Join(dir, name)
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		if err := os.Remove(p); err != nil {
			log.Printf("gopherence: WARNING could not remove bundled %s: %v", name, err)
			continue
		}
		log.Printf("gopherence: removed bundled %s from the deck (credentials are never taken from the source)", name)
	}
}

// isTerminal is a real isatty check: /dev/null (systemd, nohup, go test)
// is also a character device, so a mode check would wrongly prompt there.
func isTerminal(f *os.File) bool {
	return term.IsTerminal(int(f.Fd()))
}
