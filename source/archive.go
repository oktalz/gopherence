package source

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Extraction limits. An archive is untrusted input, so a small .tar.gz that
// inflates to fill the disk (or holds millions of tiny files) is refused
// instead of unpacked. Variables so tests can shrink them.
var (
	maxArchiveBytes   int64 = 8 << 30 // total uncompressed file bytes
	maxArchiveEntries       = 200_000
)

// ArchiveOptions describes what to unpack.
type ArchiveOptions struct {
	Ref  string // local path, http(s) URL, or "-" for stdin; .tar.gz or plain .tar
	Path string // deck directory inside the archive; empty = auto-pick / prompt
}

// Archive unpacks a .tar.gz (or .tar) into a fresh temp dir and resolves the
// deck directory. Archives written by the raw export hold a single
// "<deck-slug>/" folder, which is picked automatically. On error nothing is
// left behind on disk.
func Archive(ctx context.Context, opts ArchiveOptions) (*Source, error) {
	if opts.Ref == "" {
		return nil, errors.New("archive: empty path")
	}
	r, err := openArchive(ctx, opts.Ref)
	if err != nil {
		return nil, err
	}
	defer r.Close()

	tmp, cleanup, err := tempTree("archive")
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			cleanup()
		}
	}()

	tree := filepath.Join(tmp, "deck")
	log.Printf("gopherence: unpacking %s into %s", opts.Ref, tree)
	if err := extract(ctx, r, tree); err != nil {
		return nil, fmt.Errorf("archive: %s: %w", opts.Ref, err)
	}
	src, err := finish("archive", tree, opts.Path, cleanup)
	if err != nil {
		return nil, err
	}
	ok = true
	return src, nil
}

// openArchive opens a local file, stdin ("-"), or downloads an http(s) URL.
// The download is streamed straight into the extractor; ctx cancels it.
func openArchive(ctx context.Context, ref string) (io.ReadCloser, error) {
	if ref == "-" {
		return io.NopCloser(os.Stdin), nil
	}
	if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, ref, nil)
		if err != nil {
			return nil, fmt.Errorf("archive: %w", err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("archive: download: %w", err)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("archive: download %s: %s", ref, resp.Status)
		}
		return resp.Body, nil
	}
	f, err := os.Open(ref)
	if err != nil {
		return nil, fmt.Errorf("archive: %w", err)
	}
	return f, nil
}

// extract unpacks a tar stream (gzip-compressed or not, detected from the
// magic bytes) into dest. All writes go through an os.Root on dest, so the
// kernel refuses any entry that would land outside it; names are also
// checked up front for a clear error. Only directories and regular files are
// created — symlinks, hard links and device nodes are skipped, so nothing in
// the tree can point elsewhere on the host.
func extract(ctx context.Context, r io.Reader, dest string) error {
	if err := os.Mkdir(dest, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()

	br := bufio.NewReader(r)
	var in io.Reader = br
	if magic, _ := br.Peek(2); len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return err
		}
		defer gz.Close()
		in = gz
	}

	tr := tar.NewReader(in)
	budget := maxArchiveBytes
	entries, skipped := 0, 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read: %w", err)
		}
		if entries++; entries > maxArchiveEntries {
			return fmt.Errorf("more than %d entries", maxArchiveEntries)
		}
		name, err := entryName(hdr.Name)
		if err != nil {
			return err
		}
		if name == "" {
			continue // the archive's own "./" root
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA: //nolint:staticcheck // old writers still emit TypeRegA
			if hdr.Size > budget {
				return fmt.Errorf("unpacked size exceeds %d bytes", maxArchiveBytes)
			}
			budget -= hdr.Size
			if err := writeEntry(root, name, hdr, tr); err != nil {
				return err
			}
		default:
			skipped++
		}
	}
	if skipped > 0 {
		log.Printf("gopherence: skipped %d archive entries that are not plain files or directories (symlinks, links, devices)", skipped)
	}
	return nil
}

// entryName cleans a tar entry name to a root-relative slash path, or
// rejects it if it is absolute or climbs out with "..". "" means the root.
func entryName(raw string) (string, error) {
	name := path.Clean(strings.TrimPrefix(raw, "./"))
	if name == "." {
		return "", nil
	}
	if !filepath.IsLocal(filepath.FromSlash(name)) {
		return "", fmt.Errorf("unsafe entry name %q", raw)
	}
	return name, nil
}

func writeEntry(root *os.Root, name string, hdr *tar.Header, r io.Reader) error {
	if dir := path.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	perm := os.FileMode(0o644)
	if hdr.Mode&0o111 != 0 {
		perm = 0o755
	}
	// O_TRUNC, not O_EXCL: a tar may repeat a name (appended update) and the
	// last copy wins, as with `tar -x`. Nothing here creates symlinks, so a
	// repeated name can't be used to redirect a write.
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(f, r, hdr.Size); err != nil {
		f.Close()
		return fmt.Errorf("%s: %w", name, err)
	}
	return f.Close()
}
