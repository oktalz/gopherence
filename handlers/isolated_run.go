package handlers

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/oktalz/gopherence/store"
)

// isolatedSplice is the code a terminal run splices before it starts, sent
// with the run itself (see runTerminal's Splice field) instead of through
// /api/code/splice + /api/code/restore.
type isolatedSplice struct {
	Path      string `json:"path"`
	Content   string `json:"content"`
	StartLine int    `json:"startLine"`
	Lines     int    `json:"lines"`
	// Placeholders: the code element opted into session placeholders.
	Placeholders bool `json:"placeholders"`
}

// Caps on what an isolated run copies, so a cwd of "." in a media-heavy
// deck fails loudly instead of duplicating gigabytes per click.
const (
	isolatedMaxBytes = 64 << 20
	isolatedMaxFiles = 10000
)

// isolatedRunDir prepares a throwaway copy for one run: the smallest assets
// folder containing both cwd and sp.Path is copied to a fresh temp dir, the
// spliced code is written into the copy, and the copy is opened as the run's
// root. Returns the root and cwd relative to it. The caller removes the dir.
func (d *deps) isolatedRunDir(cwd string, sp *isolatedSplice) (*os.Root, string, error) {
	target, err := resolveAssetPath(sp.Path)
	if err != nil {
		return nil, "", fmt.Errorf("target file: %w", err)
	}
	target = filepath.ToSlash(target)
	cleanCwd := "."
	if cwd != "" {
		c, err := resolveAssetPath(cwd)
		if err != nil {
			return nil, "", errors.New("invalid cwd")
		}
		cleanCwd = filepath.ToSlash(c)
	}
	base := commonDir(cleanCwd, path.Dir(target))

	src := d.st.AssetsRoot().FS()
	if base != "." {
		if src, err = fs.Sub(src, base); err != nil {
			return nil, "", err
		}
	}
	tmp := filepath.Join(os.TempDir(), "slides-iso-"+store.NewID())
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return nil, "", err
	}
	dst, err := os.OpenRoot(tmp)
	if err != nil {
		_ = os.RemoveAll(tmp)
		return nil, "", err
	}
	fail := func(err error) (*os.Root, string, error) {
		_ = dst.Close()
		_ = os.RemoveAll(tmp)
		return nil, "", err
	}
	if err := copyTreeCapped(src, dst, isolatedMaxFiles, isolatedMaxBytes, nil); err != nil {
		return fail(fmt.Errorf("copy %s: %w (set the terminal's cwd to the code's own folder)", base, err))
	}

	rel := relTo(target, base)
	original, readErr := dst.ReadFile(rel)
	exists := readErr == nil
	if readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
		return fail(readErr)
	}
	if dir := path.Dir(rel); dir != "." {
		if err := dst.MkdirAll(dir, 0o755); err != nil {
			return fail(err)
		}
	}
	if err := dst.WriteFile(rel, splicedBytes(original, exists, sp.Content, sp.StartLine, sp.Lines), 0o644); err != nil {
		return fail(err)
	}
	return dst, relTo(cleanCwd, base), nil
}

// copyTreeCapped copies regular files and directories from src into dst,
// skipping symlinks and other special files, failing past maxFiles/maxBytes.
// onCopy, if set, is called after each file is written, with its bytes.
func copyTreeCapped(src fs.FS, dst *os.Root, maxFiles int, maxBytes int64, onCopy func(p string, info fs.FileInfo, data []byte)) error {
	var bytes int64
	files := 0
	return fs.WalkDir(src, ".", func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			if p == "." && errors.Is(err, fs.ErrNotExist) {
				return nil // base folder not created yet: start empty
			}
			return err
		}
		if p == "." {
			return nil
		}
		switch {
		case de.IsDir():
			return dst.Mkdir(p, 0o755)
		case !de.Type().IsRegular():
			return nil
		}
		info, err := de.Info()
		if err != nil {
			return err
		}
		files++
		bytes += info.Size()
		if files > maxFiles || bytes > maxBytes {
			return fmt.Errorf("folder too large to copy (max %d files, %d MiB)", maxFiles, maxBytes>>20)
		}
		data, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		if err := dst.WriteFile(p, data, info.Mode().Perm()|0o200); err != nil {
			return err
		}
		if onCopy != nil {
			onCopy(p, info, data)
		}
		return nil
	})
}

// commonDir returns the deepest slash-separated directory containing both
// a and b ("." when they only share the root).
func commonDir(a, b string) string {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	var out []string
	for i := 0; i < len(as) && i < len(bs) && as[i] == bs[i] && as[i] != "."; i++ {
		out = append(out, as[i])
	}
	if len(out) == 0 {
		return "."
	}
	return strings.Join(out, "/")
}

// relTo returns p relative to base (both slash-separated, p inside base).
func relTo(p, base string) string {
	if base == "." {
		return p
	}
	if p == base {
		return "."
	}
	return strings.TrimPrefix(p, base+"/")
}
