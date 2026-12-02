// Package archive writes a deck directory as a raw .tar.gz: the on-disk
// deck exactly as the store keeps it, so it can be unpacked and served again
// (`gopherence --archive deck.tar.gz`) or committed elsewhere.
//
// Only the deck's own files go in — deck.json, .gitignore, slides/ and
// assets/. Credential sidecars and .history/ are never included, and
// symlinks and other non-regular files are skipped.
package archive

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"time"
)

// members are the top-level entries of a deck directory that make up the
// deck. Anything else in the directory (secrets, history, unrelated files
// when the deck lives in a repo root) is left out.
var members = []string{"deck.json", ".gitignore", "slides", "assets"}

// Write streams the deck at dir to w as a gzipped tar with every entry
// under prefix/ (e.g. "my-talk/deck.json"), so unpacking never spills files
// into the current directory. prefix must be a single path element.
//
// No lock is taken: every store write is an atomic rename, so each file is
// read whole, and store.Open's reconcile step repairs any deck/slide skew
// from an edit that landed mid-export.
func Write(w io.Writer, dir, prefix string) error {
	if prefix == "" || prefix == "." || path.Base(prefix) != prefix {
		return fmt.Errorf("archive: invalid prefix %q", prefix)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("archive: open deck: %w", err)
	}
	defer root.Close()
	fsys := root.FS()

	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	if err := writeDir(tw, prefix+"/", time.Now()); err != nil {
		return err
	}
	for _, m := range members {
		if err := addTree(tw, fsys, m, prefix); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// addTree adds name (a file or directory) and, for a directory, everything
// below it. A missing member is fine — a fresh deck may have no .gitignore.
func addTree(tw *tar.Writer, fsys fs.FS, name, prefix string) error {
	if _, err := fs.Stat(fsys, name); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return fs.WalkDir(fsys, name, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return writeDir(tw, prefix+"/"+p+"/", fi.ModTime())
		case fi.Mode().IsRegular():
			return writeFile(tw, fsys, p, prefix+"/"+p, fi)
		default:
			return nil // symlinks, devices, sockets: never exported
		}
	})
}

func writeDir(tw *tar.Writer, name string, mod time.Time) error {
	return tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeDir,
		Name:     name,
		Mode:     0o755,
		ModTime:  mod,
		Format:   tar.FormatPAX,
	})
}

// fileMode normalises permissions to 0644, or 0755 when any execute bit is
// set — assets can hold scripts that terminal elements run. Owner/group and
// setuid-style bits never travel.
func fileMode(m fs.FileMode) int64 {
	if m&0o111 != 0 {
		return 0o755
	}
	return 0o644
}

func writeFile(tw *tar.Writer, fsys fs.FS, src, name string, fi fs.FileInfo) error {
	f, err := fsys.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     name,
		Size:     fi.Size(),
		Mode:     fileMode(fi.Mode()),
		ModTime:  fi.ModTime(),
		Format:   tar.FormatPAX,
	}); err != nil {
		return err
	}
	if _, err := io.CopyN(tw, f, fi.Size()); err != nil {
		return fmt.Errorf("archive: %s: %w", src, err)
	}
	return nil
}
