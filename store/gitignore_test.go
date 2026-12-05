package store

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestEnsureGitignore(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".gitignore")
	count := func(pattern string) int {
		b, _ := os.ReadFile(path)
		n := 0
		for _, l := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(l) == pattern {
				n++
			}
		}
		return n
	}

	// Concurrent first calls add the pattern exactly once.
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if err := st.ensureGitignore(".pattern-a"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := count(".pattern-a"); n != 1 {
		t.Fatalf("pattern-a lines = %d, want 1", n)
	}
	// Repeat calls are no-ops.
	for range 3 {
		if err := st.ensureGitignore(".pattern-a"); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(".pattern-a"); n != 1 {
		t.Fatalf("after repeats: %d lines", n)
	}

	// A hand edit that drops the line is noticed (new stamp) and repaired.
	b, _ := os.ReadFile(path)
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(b), ".pattern-a\n", "# edited by hand\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.ensureGitignore(".pattern-a"); err != nil {
		t.Fatal(err)
	}
	if n := count(".pattern-a"); n != 1 {
		t.Fatalf("after hand edit: %d lines, want 1", n)
	}
	if !strings.Contains(mustRead(t, path), "# edited by hand") {
		t.Fatal("hand edit lost")
	}

	// A pattern already present with a leading slash is accepted as-is.
	if err := os.WriteFile(path, []byte("/.pattern-b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.ensureGitignore(".pattern-b"); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, path); got != "/.pattern-b\n" {
		t.Fatalf("got %q", got)
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
