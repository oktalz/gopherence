package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/oktalz/slides/model"
)

const (
	deckFile     = "deck.json"
	passcodeFile = ".passcode.json"
	slidesDir    = "slides"
	assetsDir    = "assets"
	deckPerm     = 0o644
	deckDPerm    = 0o755
)

// Passcode is the on-disk shape of .passcode.json, a sidecar to deck.json that
// gates write/exec endpoints. The bcrypt hash already embeds its own salt.
// Username is stored only as the *initial* one — every subsequent caller can
// pass any username (audit-only); the passcode is what's checked.
type Passcode struct {
	Username string `json:"username"`
	Hash     string `json:"hash"` // bcrypt
}

var ErrNotFound = errors.New("not found")

type Store struct {
	root string

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func Open(root string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(root, slidesDir), deckDPerm); err != nil {
		return nil, fmt.Errorf("mkdir slides: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(root, assetsDir), deckDPerm); err != nil {
		return nil, fmt.Errorf("mkdir assets: %w", err)
	}
	s := &Store{root: root, locks: map[string]*sync.Mutex{}}
	if _, err := os.Stat(filepath.Join(root, deckFile)); errors.Is(err, os.ErrNotExist) {
		if err := s.WriteDeck(model.Deck{
			Title:  filepath.Base(root),
			Canvas: model.DefaultCanvas(),
			Slides: []string{},
		}); err != nil {
			return nil, err
		}
	}
	if err := s.reconcileDeck(); err != nil {
		return nil, fmt.Errorf("reconcile deck: %w", err)
	}
	return s, nil
}

// reconcileDeck ensures the manifest's slide list is consistent with the
// slides/ directory. Any orphaned slide file (file on disk not referenced
// in deck.json) is appended to the manifest in ID-sorted order. Any dangling
// reference (in deck.json but no file) is dropped. Recovers from accidental
// manifest overwrites.
func (s *Store) reconcileDeck() error {
	deck, err := s.ReadDeck()
	if err != nil {
		return err
	}
	files, err := s.ListSlideFiles()
	if err != nil {
		return err
	}
	have := make(map[string]bool, len(files))
	for _, id := range files {
		have[id] = true
	}
	// Drop refs to slides that no longer have files.
	kept := make([]string, 0, len(deck.Slides))
	referenced := make(map[string]bool, len(deck.Slides))
	for _, id := range deck.Slides {
		if have[id] {
			kept = append(kept, id)
			referenced[id] = true
		}
	}
	// Append orphans (files present, not referenced) in sorted order.
	orphans := make([]string, 0)
	for _, id := range files {
		if !referenced[id] {
			orphans = append(orphans, id)
		}
	}
	if len(orphans) == 0 && len(kept) == len(deck.Slides) {
		return nil // nothing to do
	}
	dropped := len(deck.Slides) - len(kept)
	deck.Slides = append(kept, orphans...)
	if err := s.WriteDeck(deck); err != nil {
		return err
	}
	if len(orphans) > 0 || dropped > 0 {
		log.Printf("reconcile deck: %d orphan slide(s) re-attached, %d dangling ref(s) dropped",
			len(orphans), dropped)
	}
	return nil
}

func (s *Store) Root() string { return s.root }

// ReadPasscode returns the deck's passcode sidecar. (false, nil) means no file
// exists yet — the caller should treat this as "not configured."
func (s *Store) ReadPasscode() (Passcode, bool, error) {
	var p Passcode
	b, err := os.ReadFile(filepath.Join(s.root, passcodeFile))
	if errors.Is(err, os.ErrNotExist) {
		return p, false, nil
	}
	if err != nil {
		return p, false, err
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return p, false, fmt.Errorf("decode passcode: %w", err)
	}
	return p, true, nil
}

func (s *Store) WritePasscode(p Passcode) error {
	m := s.lockFor("@passcode")
	m.Lock()
	defer m.Unlock()
	if err := writeJSONAtomic(filepath.Join(s.root, passcodeFile), p); err != nil {
		return err
	}
	// First-write side effect: make sure the passcode file is gitignored so a
	// hashed credential never lands in source control by accident.
	if err := s.ensureGitignore(passcodeFile); err != nil {
		log.Printf("warn: passcode written but .gitignore update failed: %v", err)
	}
	return nil
}

// ensureGitignore appends `pattern` to the deck's .gitignore if it isn't
// already present (any line matching exactly, with or without leading "/").
// Creates the file if missing. Idempotent.
func (s *Store) ensureGitignore(pattern string) error {
	path := filepath.Join(s.root, ".gitignore")
	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, line := range strings.Split(string(existing), "\n") {
		t := strings.TrimSpace(line)
		if t == pattern || t == "/"+pattern {
			return nil
		}
	}
	var b strings.Builder
	b.Write(existing)
	if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") {
		b.WriteByte('\n')
	}
	b.WriteString(pattern)
	b.WriteByte('\n')
	return os.WriteFile(path, []byte(b.String()), deckPerm)
}

func (s *Store) AssetsDir() string { return filepath.Join(s.root, assetsDir) }

func (s *Store) lockFor(key string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.locks[key]; ok {
		return m
	}
	m := &sync.Mutex{}
	s.locks[key] = m
	return m
}

func (s *Store) ReadDeck() (model.Deck, error) {
	var d model.Deck
	b, err := os.ReadFile(filepath.Join(s.root, deckFile))
	if err != nil {
		return d, err
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return d, fmt.Errorf("decode deck: %w", err)
	}
	if d.Canvas.Width == 0 || d.Canvas.Height == 0 {
		d.Canvas = model.DefaultCanvas()
	}
	if d.Slides == nil {
		d.Slides = []string{}
	}
	d.Root = s.root
	return d, nil
}

func (s *Store) WriteDeck(d model.Deck) error {
	m := s.lockFor("@deck")
	m.Lock()
	defer m.Unlock()
	if d.Canvas.Width == 0 || d.Canvas.Height == 0 {
		d.Canvas = model.DefaultCanvas()
	}
	if d.Slides == nil {
		d.Slides = []string{}
	}
	return writeJSONAtomic(filepath.Join(s.root, deckFile), d)
}

func (s *Store) ReadSlide(id string) (model.Slide, error) {
	var sl model.Slide
	if !validID(id) {
		return sl, fmt.Errorf("invalid id")
	}
	b, err := os.ReadFile(s.slidePath(id))
	if errors.Is(err, os.ErrNotExist) {
		return sl, ErrNotFound
	}
	if err != nil {
		return sl, err
	}
	if err := json.Unmarshal(b, &sl); err != nil {
		return sl, fmt.Errorf("decode slide %s: %w", id, err)
	}
	if sl.Elements == nil {
		sl.Elements = []model.Element{}
	}
	return sl, nil
}

func (s *Store) WriteSlide(sl model.Slide) error {
	if !validID(sl.ID) {
		return fmt.Errorf("invalid id")
	}
	if err := model.ValidateNoNestedContainers(sl.Elements); err != nil {
		return fmt.Errorf("invalid slide: %w", err)
	}
	m := s.lockFor(sl.ID)
	m.Lock()
	defer m.Unlock()
	if sl.Elements == nil {
		sl.Elements = []model.Element{}
	}
	return writeJSONAtomic(s.slidePath(sl.ID), sl)
}

func (s *Store) DeleteSlide(id string) error {
	if !validID(id) {
		return fmt.Errorf("invalid id")
	}
	m := s.lockFor(id)
	m.Lock()
	defer m.Unlock()
	err := os.Remove(s.slidePath(id))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// RewriteAssetRefs walks every slide and rewrites references to the renamed
// asset in slide.Background.Image and image-element content.src. Both
// `assets/<old>` and `/assets/<old>` forms are matched. If newName is empty,
// references are cleared instead of rewritten. Returns the number of slides
// modified.
func (s *Store) RewriteAssetRefs(oldName, newName string) (int, error) {
	if oldName == "" || oldName == newName {
		return 0, nil
	}
	ids, err := s.ListSlideFiles()
	if err != nil {
		return 0, err
	}
	updated := 0
	for _, id := range ids {
		sl, err := s.ReadSlide(id)
		if err != nil {
			return updated, fmt.Errorf("read slide %s: %w", id, err)
		}
		changed := rewriteSlideAssetRefs(&sl, oldName, newName)
		if changed {
			if err := s.WriteSlide(sl); err != nil {
				return updated, fmt.Errorf("write slide %s: %w", id, err)
			}
			updated++
		}
	}
	return updated, nil
}

// CountAssetRefs returns how many slides reference the asset (in
// background.image or any image-element src), so the UI can warn the user.
func (s *Store) CountAssetRefs(name string) (int, error) {
	if name == "" {
		return 0, nil
	}
	ids, err := s.ListSlideFiles()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		sl, err := s.ReadSlide(id)
		if err != nil {
			return n, fmt.Errorf("read slide %s: %w", id, err)
		}
		if slideRefsAsset(sl, name) {
			n++
		}
	}
	return n, nil
}

func slideRefsAsset(sl model.Slide, name string) bool {
	if sl.Background != nil && matchesAssetPath(sl.Background.Image, name) {
		return true
	}
	for _, el := range sl.Elements {
		if el.Type != "image" {
			continue
		}
		var c model.ImageContent
		if err := json.Unmarshal(el.Content, &c); err != nil {
			continue
		}
		if matchesAssetPath(c.Src, name) {
			return true
		}
	}
	return false
}

func rewriteSlideAssetRefs(sl *model.Slide, oldName, newName string) bool {
	changed := false
	if sl.Background != nil && sl.Background.Image != "" {
		if next, hit := swapAssetPath(sl.Background.Image, oldName, newName); hit {
			sl.Background.Image = next
			changed = true
		}
	}
	for i := range sl.Elements {
		el := &sl.Elements[i]
		if el.Type != "image" {
			continue
		}
		var c model.ImageContent
		if err := json.Unmarshal(el.Content, &c); err != nil {
			continue
		}
		next, hit := swapAssetPath(c.Src, oldName, newName)
		if !hit {
			continue
		}
		c.Src = next
		raw, err := json.Marshal(c)
		if err != nil {
			continue
		}
		el.Content = raw
		changed = true
	}
	return changed
}

// swapAssetPath replaces the asset filename in `src` if it matches the
// `assets/<oldName>` or `/assets/<oldName>` form. If newName is empty the
// reference is cleared (replaced with "").
func swapAssetPath(src, oldName, newName string) (string, bool) {
	if src == "" {
		return src, false
	}
	for _, prefix := range []string{"/assets/", "assets/"} {
		if src == prefix+oldName {
			if newName == "" {
				return "", true
			}
			return prefix + newName, true
		}
	}
	return src, false
}

func matchesAssetPath(src, name string) bool {
	if src == "" || name == "" {
		return false
	}
	return src == "assets/"+name || src == "/assets/"+name
}

func (s *Store) ListSlideFiles() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.root, slidesDir))
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if filepath.Ext(name) != ".json" {
			continue
		}
		ids = append(ids, name[:len(name)-len(".json")])
	}
	sort.Strings(ids)
	return ids, nil
}

func (s *Store) slidePath(id string) string {
	return filepath.Join(s.root, slidesDir, id+".json")
}

func writeJSONAtomic(path string, v any) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	enc := json.NewEncoder(tmp)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpPath)
		return err
	}
	if err := os.Chmod(tmpPath, deckPerm); err != nil {
		os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return nil
}

func validID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= '0' && r <= '9':
		case r >= 'A' && r <= 'Z':
		case r >= 'a' && r <= 'z':
		case r == '-' || r == '_':
		default:
			return false
		}
	}
	return true
}
