package store

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
)

const (
	cacheDir        = ".cache"        // sibling of slides/, holds non-authoritative caches
	terminalRunsDir = "terminal-runs" // <root>/.cache/terminal-runs/<slide>~<el>.json
)

// terminalRunsAbs is the directory holding persisted terminal-run output. It is
// non-authoritative: deleting it only forgets the last run of each terminal
// element, which the editor/viewer then show as "nothing has run yet".
func (s *Store) terminalRunsAbs() string {
	return filepath.Join(s.root, cacheDir, terminalRunsDir)
}

// sanitizeCacheSeg makes one path segment filesystem-safe. Slide/element IDs are
// already constrained to [A-Za-z0-9_-] in practice; this is belt-and-braces so a
// stray id can never escape the cache directory or smuggle in path/control
// characters.
func sanitizeCacheSeg(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "_"
	}
	return b.String()
}

// terminalRunFile is the cache path for one terminal element's last run. The
// "~" delimiter keeps the slide segment from prefix-colliding with another
// slide's files (see DeleteTerminalRunsForSlide).
func (s *Store) terminalRunFile(slideID, elID string) string {
	return filepath.Join(s.terminalRunsAbs(), sanitizeCacheSeg(slideID)+"~"+sanitizeCacheSeg(elID)+".json")
}

// SaveTerminalRun persists one terminal element's most recent run as JSON so it
// survives a server restart. v is the run payload — the store stays agnostic of
// its shape. Durability uses the same atomic temp-file+rename as everything
// else; the directory is created on demand.
func (s *Store) SaveTerminalRun(slideID, elID string, v any) error {
	if err := os.MkdirAll(s.terminalRunsAbs(), deckDPerm); err != nil {
		return err
	}
	return writeJSONAtomic(s.terminalRunFile(slideID, elID), v)
}

// LoadTerminalRuns reads every persisted run and returns the raw JSON blobs.
// Callers decode them into their own run type and re-key by the slide/element
// ids inside each payload (the filename is only a sanitized hint). A missing
// cache directory yields no blobs and no error.
func (s *Store) LoadTerminalRuns() ([][]byte, error) {
	dir := s.terminalRunsAbs()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out [][]byte
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasPrefix(e.Name(), ".tmp-") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			log.Printf("store: read cached run %s: %v", e.Name(), err)
			continue
		}
		out = append(out, b)
	}
	return out, nil
}

// ClearTerminalRuns removes every persisted terminal-run output (the whole
// terminal-runs cache dir). Callers should also drop their in-memory copy. The
// dir is recreated lazily on the next SaveTerminalRun.
func (s *Store) ClearTerminalRuns() error {
	return os.RemoveAll(s.terminalRunsAbs())
}

// DeleteTerminalRunsForSlide removes every cached run belonging to one slide,
// used when the slide is deleted so its output doesn't linger as an orphan.
// A missing cache directory is not an error.
func (s *Store) DeleteTerminalRunsForSlide(slideID string) error {
	dir := s.terminalRunsAbs()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	prefix := sanitizeCacheSeg(slideID) + "~"
	var firstErr error
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
