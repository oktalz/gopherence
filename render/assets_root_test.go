package render

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestReadDynamicAsset_CachedRoot(t *testing.T) {
	deck := t.TempDir()
	assets := filepath.Join(deck, "assets")
	if err := os.MkdirAll(assets, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "a.txt"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := readDynamicAsset(deck, "a.txt")
	if err != nil || string(b) != "one" {
		t.Fatalf("read: %q %v", b, err)
	}
	r1, _ := assetRoots.Load(deck)

	// A missing file is an error and does not replace the cached root.
	if _, err := readDynamicAsset(deck, "missing.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing: %v", err)
	}
	if r2, _ := assetRoots.Load(deck); r2 != r1 {
		t.Fatal("missing file churned the cached root")
	}
	// Escapes are still rejected.
	for _, bad := range []string{"../deck.json", "/etc/passwd", ".."} {
		if _, err := readDynamicAsset(deck, bad); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}

	// The assets dir is replaced under the cached fd: reads see the new one.
	if err := os.Rename(assets, assets+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(assets, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "b.txt"), []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err = readDynamicAsset(deck, "b.txt")
	if err != nil || string(b) != "two" {
		t.Fatalf("after replace: %q %v", b, err)
	}
	if r3, _ := assetRoots.Load(deck); r3 == r1 {
		t.Fatal("cache still holds the stale root")
	}
	// And a file only in the old dir is now gone.
	if _, err := readDynamicAsset(deck, "a.txt"); err == nil {
		t.Fatal("read a file from the replaced directory")
	}
}
