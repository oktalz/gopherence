package source

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/oktalz/gopherence/export/archive"
)

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, c := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func unpack(t *testing.T, ref, deckPath string) (*Source, error) {
	t.Helper()
	src, err := Archive(context.Background(), ArchiveOptions{Ref: ref, Path: deckPath})
	if src != nil {
		t.Cleanup(src.Cleanup)
	}
	return src, err
}

// listTree returns every path under dir (slash-separated, sorted), with a
// trailing "/" on directories.
func listTree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			rel += "/"
		}
		out = append(out, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// TestArchiveRoundTrip exports a deck with the raw writer and serves it back:
// only deck files travel, secrets/history/stray files/symlinks stay behind,
// the exec bit survives, and the single top-level folder is auto-picked.
func TestArchiveRoundTrip(t *testing.T) {
	deck := t.TempDir()
	writeFiles(t, deck, map[string]string{
		"deck.json":            `{"title":"Go"}`,
		".gitignore":           ".passcode.json\n",
		"slides/a.json":        `{"id":"a"}`,
		"assets/img/x.png":     "png",
		"assets/run.sh":        "#!/bin/sh\n",
		".passcode.json":       `{"hash":"x"}`,
		".auth-tokens.json":    `{}`,
		".history/deck/1.json": `{}`,
		"unrelated/notes.txt":  "not part of the deck",
	})
	if err := os.Chmod(filepath.Join(deck, "assets/run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(deck, "assets/leak")); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := archive.Write(&buf, deck, "go-talk"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "go-talk.tar.gz")
	if err := os.WriteFile(file, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	src, err := unpack(t, file, "")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(src.Dir) != "go-talk" {
		t.Fatalf("Dir = %s, want …/go-talk", src.Dir)
	}
	want := []string{
		".gitignore", "assets/", "assets/img/", "assets/img/x.png", "assets/run.sh",
		"deck.json", "slides/", "slides/a.json",
	}
	if got := listTree(t, src.Dir); !slices.Equal(got, want) {
		t.Fatalf("unpacked tree:\n got %v\nwant %v", got, want)
	}
	if b, _ := os.ReadFile(filepath.Join(src.Dir, "slides/a.json")); string(b) != `{"id":"a"}` {
		t.Fatalf("slide content = %q", b)
	}
	fi, err := os.Stat(filepath.Join(src.Dir, "assets/run.sh"))
	if err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("exec bit lost: %v %v", fi.Mode(), err)
	}

	src.Cleanup()
	if _, err := os.Stat(src.Root); !os.IsNotExist(err) {
		t.Fatalf("Cleanup left %s: %v", src.Root, err)
	}
}

type entry struct {
	name     string
	typ      byte
	body     string
	linkname string
}

func makeTar(t *testing.T, gz bool, entries ...entry) string {
	t.Helper()
	var buf bytes.Buffer
	var tw *tar.Writer
	var zw *gzip.Writer
	if gz {
		zw = gzip.NewWriter(&buf)
		tw = tar.NewWriter(zw)
	} else {
		tw = tar.NewWriter(&buf)
	}
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o644, Linkname: e.linkname}
		if e.typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if e.typ == tar.TypeDir {
			h.Mode = 0o755
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.body != "" {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if zw != nil {
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(t.TempDir(), "a.tar")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestArchiveRejectsUnsafeNames(t *testing.T) {
	for _, name := range []string{"../evil", "a/../../evil", "/abs/evil"} {
		p := makeTar(t, true,
			entry{name: "d/deck.json", typ: tar.TypeReg, body: "{}"},
			entry{name: name, typ: tar.TypeReg, body: "x"},
		)
		if _, err := unpack(t, p, ""); err == nil || !strings.Contains(err.Error(), "unsafe entry") {
			t.Errorf("%q: want unsafe-entry error, got %v", name, err)
		}
	}
}

// Links are never materialised, so a later entry can't write through one —
// and a deck can't be "found" via a symlinked directory.
func TestArchiveSkipsLinks(t *testing.T) {
	outside := t.TempDir()
	p := makeTar(t, true,
		entry{name: "d/deck.json", typ: tar.TypeReg, body: "{}"},
		entry{name: "d/assets/out", typ: tar.TypeSymlink, linkname: outside},
		entry{name: "d/assets/out/pwned", typ: tar.TypeReg, body: "x"},
		entry{name: "d/assets/hard", typ: tar.TypeLink, linkname: "/etc/passwd"},
	)
	src, err := unpack(t, p, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(outside, "pwned")); !os.IsNotExist(err) {
		t.Fatal("write escaped through a symlink entry")
	}
	fi, err := os.Lstat(filepath.Join(src.Dir, "assets/out"))
	if err != nil || !fi.IsDir() {
		t.Fatalf("assets/out should be a plain dir, got %v %v", fi, err)
	}
	if _, err := os.Lstat(filepath.Join(src.Dir, "assets/hard")); !os.IsNotExist(err) {
		t.Fatal("hard link entry was created")
	}
}

func TestArchiveLimits(t *testing.T) {
	oldBytes, oldEntries := maxArchiveBytes, maxArchiveEntries
	t.Cleanup(func() { maxArchiveBytes, maxArchiveEntries = oldBytes, oldEntries })

	maxArchiveBytes = 10
	p := makeTar(t, true, entry{name: "deck.json", typ: tar.TypeReg, body: strings.Repeat("x", 11)})
	if _, err := unpack(t, p, ""); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("size limit: got %v", err)
	}

	maxArchiveBytes, maxArchiveEntries = oldBytes, 2
	p = makeTar(t, true,
		entry{name: "a/", typ: tar.TypeDir},
		entry{name: "b/", typ: tar.TypeDir},
		entry{name: "c/", typ: tar.TypeDir},
	)
	if _, err := unpack(t, p, ""); err == nil || !strings.Contains(err.Error(), "entries") {
		t.Fatalf("entry limit: got %v", err)
	}
}

func TestArchivePlainTarAndDeckPath(t *testing.T) {
	p := makeTar(t, false,
		entry{name: "./one/deck.json", typ: tar.TypeReg, body: "{}"},
		entry{name: "./two/deck.json", typ: tar.TypeReg, body: "{}"},
		entry{name: "./two/.passcode.json", typ: tar.TypeReg, body: `{"hash":"x"}`},
	)
	if _, err := unpack(t, p, ""); err == nil || !strings.Contains(err.Error(), "one, two") {
		t.Fatalf("ambiguity: got %v", err)
	}
	src, err := unpack(t, p, "two")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(src.Dir) != "two" {
		t.Fatalf("Dir = %s", src.Dir)
	}
	if _, err := os.Stat(filepath.Join(src.Dir, ".passcode.json")); !os.IsNotExist(err) {
		t.Fatal("bundled .passcode.json not stripped")
	}
}

func TestArchiveFromURL(t *testing.T) {
	p := makeTar(t, true, entry{name: "talk/deck.json", typ: tar.TypeReg, body: "{}"})
	body, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/talk.tar.gz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	src, err := unpack(t, srv.URL+"/talk.tar.gz", "")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(src.Dir) != "talk" {
		t.Fatalf("Dir = %s", src.Dir)
	}
	if _, err := unpack(t, srv.URL+"/missing.tar.gz", ""); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("404: got %v", err)
	}
}

func TestArchiveCorruptLeavesNothing(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bad.tar.gz")
	if err := os.WriteFile(p, []byte{0x1f, 0x8b, 0, 1, 2, 3}, 0o644); err != nil {
		t.Fatal(err)
	}
	before, _ := filepath.Glob(filepath.Join(os.TempDir(), "gopherence-archive-*"))
	if _, err := unpack(t, p, ""); err == nil {
		t.Fatal("corrupt archive accepted")
	}
	after, _ := filepath.Glob(filepath.Join(os.TempDir(), "gopherence-archive-*"))
	if len(after) != len(before) {
		t.Fatalf("temp dir left behind: %v", after)
	}
}
