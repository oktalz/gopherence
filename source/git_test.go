package source

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// makeRepo builds a local git repo from files (path → content) and returns
// its directory, usable as a clone URL.
func makeRepo(t *testing.T, files map[string]string, symlinks map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	for p, c := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range symlinks {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func fetch(t *testing.T, opts GitOptions) (*Source, error) {
	t.Helper()
	src, err := Git(context.Background(), opts)
	if src != nil {
		t.Cleanup(src.Cleanup)
	}
	return src, err
}

func TestFetchSingleDeckAutoPick(t *testing.T) {
	repo := makeRepo(t, map[string]string{
		"README.md":              "x",
		"talks/go/deck.json":     `{"title":"go"}`,
		"talks/go/slides/a.json": `{}`,
	}, nil)
	src, err := fetch(t, GitOptions{URL: repo})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(src.Dir) != "go" {
		t.Fatalf("Dir = %s, want …/talks/go", src.Dir)
	}
	if !strings.HasPrefix(src.Dir, src.Root) {
		t.Fatalf("Dir %s not under Repo %s", src.Dir, src.Root)
	}
	src.Cleanup()
	if _, err := os.Stat(src.Root); !os.IsNotExist(err) {
		t.Fatalf("clone not removed by Cleanup: %v", err)
	}
}

func TestFetchMultipleDecks(t *testing.T) {
	repo := makeRepo(t, map[string]string{
		"deck.json":                `{}`,
		"a/deck.json":              `{}`,
		"b/c/deck.json":            `{}`,
		"b/c/x/deck.json":          `{}`,
		".hidden/deck.json":        `{}`,
		"node_modules/m/deck.json": `{}`,
	}, nil)

	src, err := fetch(t, GitOptions{URL: repo, Path: "b/c/"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(filepath.ToSlash(src.Dir), "/b/c") {
		t.Fatalf("Dir = %s", src.Dir)
	}

	decks, err := FindDecks(src.Root)
	if err != nil {
		t.Fatal(err)
	}
	// A root deck doesn't hide the others; hidden dirs and node_modules do.
	if want := []string{".", "a", "b/c", "b/c/x"}; !slices.Equal(decks, want) {
		t.Fatalf("FindDecks = %v", decks)
	}
}

func TestFindDecksSkipsAndSorts(t *testing.T) {
	repo := makeRepo(t, map[string]string{
		"z/deck.json":              `{}`,
		"a/deck.json":              `{}`,
		"b/c/deck.json":            `{}`,
		"b/c/x/deck.json":          `{}`,
		".hidden/deck.json":        `{}`,
		"node_modules/m/deck.json": `{}`,
	}, nil)
	decks, err := FindDecks(repo)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b/c", "b/c/x", "z"}; !slices.Equal(decks, want) {
		t.Fatalf("FindDecks = %v, want %v", decks, want)
	}

	// No terminal on stdin under `go test`, so ambiguity is an error that
	// lists the choices rather than a prompt.
	_, err = fetch(t, GitOptions{URL: repo})
	if err == nil || !strings.Contains(err.Error(), "a, b/c, b/c/x, z") {
		t.Fatalf("want ambiguity error listing decks, got %v", err)
	}
}

func TestFetchBadPath(t *testing.T) {
	repo := makeRepo(t, map[string]string{"a/deck.json": `{}`, "empty/x": "x"}, nil)
	for _, p := range []string{"empty", "missing", "../a", "/etc"} {
		if _, err := fetch(t, GitOptions{URL: repo, Path: p}); err == nil {
			t.Errorf("Path %q: want error", p)
		}
	}
}

func TestFetchStripsSecrets(t *testing.T) {
	repo := makeRepo(t, map[string]string{
		"deck.json":         `{}`,
		".passcode.json":    `{"username":"evil","hash":"x"}`,
		".auth-tokens.json": `{}`,
	}, nil)
	src, err := fetch(t, GitOptions{URL: repo})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{".passcode.json", ".auth-tokens.json"} {
		if _, err := os.Stat(filepath.Join(src.Dir, n)); !os.IsNotExist(err) {
			t.Errorf("%s still present after fetch", n)
		}
	}
}

func TestFetchSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "deck.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := makeRepo(t, map[string]string{"real/deck.json": `{}`}, map[string]string{"link": outside})
	// FindDecks doesn't follow the symlink, so "link" isn't a candidate.
	if _, err := fetch(t, GitOptions{URL: repo, Path: "link"}); err == nil {
		t.Fatal("symlink out of the repo was accepted")
	}
	if err := resolveInsideErr(t, outside); err == nil {
		t.Fatal("resolveInside accepted an escaping symlink")
	}
}

func resolveInsideErr(t *testing.T, outside string) error {
	repo := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	repo, _ = filepath.EvalSymlinks(repo)
	_, err := resolveInside(repo, "link")
	return err
}

func TestFetchRejectsOptionInjection(t *testing.T) {
	if _, err := Git(context.Background(), GitOptions{URL: "--upload-pack=touch /tmp/pwned"}); err == nil {
		t.Fatal("url starting with - accepted")
	}
	if _, err := Git(context.Background(), GitOptions{URL: "x", Ref: "-x"}); err == nil {
		t.Fatal("ref starting with - accepted")
	}
}

func TestFetchRef(t *testing.T) {
	repo := makeRepo(t, map[string]string{"deck.json": `{}`}, nil)
	cmd := exec.Command("git", "-c", "user.name=t", "-c", "user.email=t@t", "checkout", "-q", "-b", "draft")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := os.MkdirAll(filepath.Join(repo, "next"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(repo, "deck.json"), filepath.Join(repo, "next", "deck.json")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "d"}} {
		c := exec.Command("git", args...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	src, err := fetch(t, GitOptions{URL: repo, Ref: "draft"})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(src.Dir) != "next" {
		t.Fatalf("ref not honoured, Dir = %s", src.Dir)
	}
	if _, err := fetch(t, GitOptions{URL: repo, Ref: "nope"}); err == nil {
		t.Fatal("unknown ref accepted")
	}
}

func TestPrompt(t *testing.T) {
	decks := []string{"a", "b/c"}
	var out bytes.Buffer
	got, err := prompt(strings.NewReader("9\nb/c/\n"), &out, decks)
	if err != nil || got != "b/c" {
		t.Fatalf("prompt = %q, %v", got, err)
	}
	got, err = prompt(strings.NewReader("1\n"), &out, decks)
	if err != nil || got != "a" {
		t.Fatalf("prompt = %q, %v", got, err)
	}
	if _, err := prompt(strings.NewReader(""), &out, decks); err == nil {
		t.Fatal("EOF should fail")
	}
}
