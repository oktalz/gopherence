package handlers

import (
	"os"
	"path/filepath"
	"testing"
)

func TestListRootFiles(t *testing.T) {
	dir := t.TempDir()
	// Lay out: main.go, sub/, sub/nested.txt, sub/pic.png
	mustWrite(t, filepath.Join(dir, "main.go"), "package main")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, "sub", "nested.txt"), "hi")
	mustWrite(t, filepath.Join(dir, "sub", "pic.png"), "\x89PNG")

	got, err := listRootFiles(dir)
	if err != nil {
		t.Fatalf("listRootFiles: %v", err)
	}

	// Names are relative + slash-separated, dirs suffixed "/", sorted asc.
	want := []string{"main.go", "sub/", "sub/nested.txt", "sub/pic.png"}
	if len(got) != len(want) {
		t.Fatalf("got %d entries %v, want %d %v", len(got), names(got), len(want), want)
	}
	for i, n := range want {
		if got[i].Name != n {
			t.Errorf("entry %d = %q, want %q", i, got[i].Name, n)
		}
	}

	// isImage flag is derived from the extension.
	byName := map[string]dynamicFile{}
	for _, f := range got {
		byName[f.Name] = f
	}
	if !byName["sub/pic.png"].IsImage {
		t.Error("sub/pic.png should be flagged isImage")
	}
	if byName["main.go"].IsImage {
		t.Error("main.go should not be flagged isImage")
	}
}

func TestListRootFilesMissingDirIsEmpty(t *testing.T) {
	got, err := listRootFiles(filepath.Join(t.TempDir(), "does-not-exist"))
	if err != nil {
		t.Fatalf("missing dir should not error, got %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("missing dir should list empty, got %v", names(got))
	}
}

func TestListRootFilesCap(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < maxDynamicFiles+50; i++ {
		mustWrite(t, filepath.Join(dir, "f"+pad(i)), "x")
	}
	got, err := listRootFiles(dir)
	if err != nil {
		t.Fatalf("listRootFiles: %v", err)
	}
	if len(got) > maxDynamicFiles {
		t.Fatalf("listing exceeded cap: got %d, cap %d", len(got), maxDynamicFiles)
	}
}

// A huge, early-sorting subtree (e.g. ".git") must not starve the cap and hide
// the author's sibling top-level entries — that produced the "root shows no
// dirs" bug. Breadth-first traversal guarantees every shallow entry is listed.
func TestListRootFilesCapKeepsRootSiblings(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, ".git")
	if err := os.MkdirAll(big, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxDynamicFiles+200; i++ {
		mustWrite(t, filepath.Join(big, "obj"+pad(i)), "x")
	}
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(dir, "src", "main.go"), "x")
	mustWrite(t, filepath.Join(dir, "README.md"), "x")

	got, err := listRootFiles(dir)
	if err != nil {
		t.Fatalf("listRootFiles: %v", err)
	}
	have := map[string]bool{}
	for _, f := range got {
		have[f.Name] = true
	}
	for _, want := range []string{".git/", "src/", "README.md"} {
		if !have[want] {
			t.Errorf("root sibling %q missing — cap starved it (have %d entries)", want, len(got))
		}
	}
	if len(got) > maxDynamicFiles {
		t.Fatalf("listing exceeded cap: got %d", len(got))
	}
}

func mustWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func names(fs []dynamicFile) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Name
	}
	return out
}

// pad zero-pads i to 6 digits so lexical order matches numeric order, keeping
// the cap test deterministic regardless of how the walk orders raw entries.
func pad(i int) string {
	s := []byte("000000")
	for j := len(s) - 1; i > 0 && j >= 0; j-- {
		s[j] = byte('0' + i%10)
		i /= 10
	}
	return string(s)
}
