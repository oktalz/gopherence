package store

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/oktalz/gopherence/model"
)

const (
	deckFile        = "deck.json"
	passcodeFile    = ".passcode.json"
	adminUsersFile  = ".admin-users.json"
	viewerPassFile  = ".viewer-passcode.json"
	viewerUsersFile = ".viewer-users.json"
	authTokensFile  = ".auth-tokens.json"
	slidesDir       = "slides"
	assetsDir       = "assets"
	historyDir      = ".history" // sibling of slides/, holds versioned snapshots
	deckPerm        = 0o644
	deckDPerm       = 0o755
	// secretPerm is for the credential sidecars (.passcode.json,
	// .auth-tokens.json, …). They hold bcrypt hashes and — in the token
	// file — live plaintext bearer/CSRF tokens, so unlike deck/slide JSON
	// they must not be readable by other local users.
	secretPerm = 0o600

	// historyKeep is the number of past versions retained per entity (slide or
	// deck). Older versions are pruned after each write. Slides are small JSON,
	// so 20 is cheap and gives merge a useful base window.
	historyKeep = 20

	// slideCacheCapacity bounds the in-memory cache of parsed slides — large
	// enough that a typical deck (tens to a couple hundred slides) fits
	// entirely, small enough that a thousand-slide deck doesn't pin every
	// slide in RAM.
	slideCacheCapacity = 256
)

// Passcode is the on-disk shape of .passcode.json, a sidecar to deck.json that
// gates write/exec endpoints. The bcrypt hash already embeds its own salt.
// Username is stored only as the *initial* one — every subsequent caller can
// pass any username (audit-only); the passcode is what's checked.
type Passcode struct {
	Username string `json:"username"`
	Hash     string `json:"hash"` // bcrypt
}

var (
	ErrNotFound        = errors.New("not found")
	ErrVersionMismatch = errors.New("version mismatch")
)

// readSlideVersion returns the on-disk Version field for id, or 0 if the file
// is missing or unparseable. Used by If-Match checks where we only need the
// version, not the whole slide. Caller must hold the per-id lock.
//
// Streams the file through json.Decoder.Token() so the read stops as soon
// as it finds the version. Slide.Version is declared as the first JSON
// field, so on freshly-written files the probe reads ~30 bytes; older
// files (with version near the end) parse correctly too, they just don't
// get the early-exit benefit until they're re-saved.
func (s *Store) readSlideVersion(id string) int64 {
	f, err := s.slidesRoot.Open(id + ".json")
	if err != nil {
		return 0
	}
	defer f.Close()
	return decodeVersionFromObject(f)
}

// readDeckVersion is the deck-file analogue of readSlideVersion. Caller
// must hold the @deck lock.
func (s *Store) readDeckVersion() int64 {
	f, err := os.Open(filepath.Join(s.root, deckFile))
	if err != nil {
		return 0
	}
	defer f.Close()
	return decodeVersionFromObject(f)
}

// decodeVersionFromObject walks a JSON object's tokens looking for a
// top-level "version" field and returns its integer value. Returns 0 if
// the stream isn't a JSON object, the field is absent, or the value
// isn't an integer. Stops reading as soon as version is consumed —
// when "version" is the first field, that means the rest of the file
// isn't touched at all.
func decodeVersionFromObject(r io.Reader) int64 {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return 0
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return 0
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return 0
		}
		key, ok := tok.(string)
		if !ok {
			return 0
		}
		if key == "version" {
			var v int64
			if err := dec.Decode(&v); err != nil {
				return 0
			}
			return v
		}
		// Skip this field's value (may be nested).
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return 0
		}
	}
	return 0
}

type Store struct {
	// assetsRoot confines all asset-directory operations (read, write, list,
	// rename, delete, upload, terminal-shell working dir) to <root>/assets.
	// Any user-controlled path that ends up at a Root method is rejected by
	// the kernel if it escapes via "..", absolute path, or symlink — so the
	// "is the deck the only filesystem the server can touch?" guarantee is
	// enforced at the OS layer rather than by string checks. See
	// https://go.dev/blog/osroot.
	assetsRoot *os.Root

	// slidesRoot does the same for <root>/slides — slide JSON read/write/
	// delete go through this root, so even if validID() ever regressed and
	// let a "../" through, the kernel would still refuse to escape the
	// slides directory.
	slidesRoot *os.Root

	locks map[string]*sync.Mutex

	// slideCache memoizes ReadSlide results so /print and the slide-list
	// summary endpoint don't re-read every slide from disk on every
	// request. See slide_cache.go for the coherence contract.
	slideCache *slideCache

	deckCache *deckCacheEntry

	adminCache *adminCacheEntry

	gitignoreOK map[string]fileStamp
	root        string

	// globalMu serializes structural operations (RewriteAssetRefs,
	// RescaleCanvas) against every other writer. Single-entity writers
	// (WriteSlide / WriteDeck / Merge* / DeleteSlide / WritePasscode)
	// take RLock so they can still run in parallel with each other; the
	// per-id locks above continue to protect any one entity from itself.
	// Structural ops take Lock — exclusive — so they get an atomic view
	// of the slide set with no other writer interleaving partial state.
	// Readers are unsynchronized in the historical sense (no globalMu);
	// they take the per-id lock briefly when populating slideCache on a
	// miss so they can't publish a value that races with an invalidate.
	globalMu sync.RWMutex

	// deckCache memoizes the parsed deck.json keyed on the file's
	// mtime+size, so hot read paths (render, slide list, viewer-auth gate)
	// pay an os.Stat instead of a full read+parse. Stamp-keying makes the
	// cache self-healing: any rewrite (always an atomic rename here)
	// changes the stamp, and a stale populate loses on the next stat.
	deckCacheMu sync.RWMutex

	// adminCache does the same for .admin-users.json, which is consulted
	// on every presence heartbeat (adminIdentity lookup).
	adminCacheMu sync.RWMutex

	mu sync.Mutex

	// gitignoreOK remembers, per pattern, the .gitignore stamp at which the
	// pattern was last confirmed present. ensureGitignore runs on every
	// login and every token flush; an unchanged file then costs one stat,
	// and a hand edit (new stamp) is re-checked. gitignoreMu also
	// serializes the read-modify-write so concurrent callers can't append
	// the same pattern twice.
	gitignoreMu sync.Mutex
}

// fileStamp identifies one on-disk version of a JSON sidecar: every rewrite
// in this package goes through an atomic rename, which refreshes mtime, so a
// matching stamp means the cached parse is still current. Size is included
// to guard against coarse mtime granularity.
type fileStamp struct {
	modTime time.Time
	size    int64
}

type deckCacheEntry struct {
	deck  model.Deck // canonical parsed copy; Clone()d on every read
	stamp fileStamp
}

type adminCacheEntry struct {
	stamp fileStamp
	users []AdminUser // cloned on every read
}

// Open opens the deck directory root, creating what is missing. A relative
// root is made absolute: terminal commands compare and mount paths below it.
func Open(root string) (*Store, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("deck directory: %w", err)
	}
	slidesAbs := filepath.Join(root, slidesDir)
	if err := os.MkdirAll(slidesAbs, deckDPerm); err != nil {
		return nil, fmt.Errorf("mkdir slides: %w", err)
	}
	slidesRoot, err := os.OpenRoot(slidesAbs)
	if err != nil {
		return nil, fmt.Errorf("open slides root: %w", err)
	}
	assetsAbs := filepath.Join(root, assetsDir)
	if err := os.MkdirAll(assetsAbs, deckDPerm); err != nil {
		return nil, fmt.Errorf("mkdir assets: %w", err)
	}
	assetsRoot, err := os.OpenRoot(assetsAbs)
	if err != nil {
		return nil, fmt.Errorf("open assets root: %w", err)
	}
	s := &Store{
		root:       root,
		assetsRoot: assetsRoot,
		slidesRoot: slidesRoot,
		locks:      map[string]*sync.Mutex{},
		slideCache: newSlideCache(slideCacheCapacity),
	}
	if _, err := os.Stat(filepath.Join(root, deckFile)); errors.Is(err, os.ErrNotExist) {
		_, err := s.WriteDeck(model.Deck{
			Title:  filepath.Base(root),
			Canvas: model.DefaultCanvas(),
			Slides: []string{},
		})
		if err != nil {
			return nil, err
		}
	}
	if err := s.reconcileDeck(); err != nil {
		return nil, fmt.Errorf("reconcile deck: %w", err)
	}
	tightenSecretPerms(root)
	return s, nil
}

// SecretFiles lists the credential sidecars a deck directory may hold
// (passcode hashes, user lists, live bearer tokens). Callers that import a
// deck from an untrusted source strip these so the source can't pre-seed
// who is allowed to edit and run commands.
func SecretFiles() []string {
	return []string{passcodeFile, adminUsersFile, viewerPassFile, viewerUsersFile, authTokensFile}
}

// tightenSecretPerms chmods any pre-existing credential sidecars down to
// owner-only. Decks written before secretPerm existed have these at 0644,
// and only .auth-tokens.json rewrites itself often enough to self-heal —
// .passcode.json would stay world-readable until the next rotation.
// Missing files are fine; a failed chmod is only logged (the deck may be
// on a filesystem without POSIX modes).
func tightenSecretPerms(root string) {
	for _, name := range SecretFiles() {
		p := filepath.Join(root, name)
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm() == secretPerm {
			continue
		}
		if err := os.Chmod(p, secretPerm); err != nil {
			log.Printf("warn: could not tighten permissions on %s: %v", name, err)
		}
	}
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
	// Drop refs to missing files.
	kept := make([]string, 0, len(deck.Slides))
	referenced := make(map[string]bool, len(deck.Slides))
	for _, id := range deck.Slides {
		if have[id] {
			kept = append(kept, id)
			referenced[id] = true
		}
	}
	// Append orphan files in sorted order.
	orphans := make([]string, 0)
	for _, id := range files {
		if !referenced[id] {
			orphans = append(orphans, id)
		}
	}
	if len(orphans) == 0 && len(kept) == len(deck.Slides) {
		return nil
	}
	dropped := len(deck.Slides) - len(kept)
	deck.Slides = append(kept, orphans...)
	if _, err := s.WriteDeck(deck); err != nil {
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
	if err := writeJSONAtomicSecret(filepath.Join(s.root, passcodeFile), p); err != nil {
		return err
	}
	// Ensure passcode file is gitignored so credentials don't get committed.
	if err := s.ensureGitignore(passcodeFile); err != nil {
		log.Printf("warn: passcode written but .gitignore update failed: %v", err)
	}
	return nil
}

// AdminUser is one entry in .admin-users.json — a named editor with their own
// bcrypt-hashed password. Same shape as ViewerUser, but these credentials open
// an editor (full-access) session, not a viewer one. The username is the
// lookup key and becomes the session's authoritative identity.
type AdminUser struct {
	Username string `json:"username"`
	Hash     string `json:"hash"` // bcrypt
	// Name is an optional display name shown in place of the email/username
	// wherever the user surfaces (presence avatars, admin connections list).
	// Empty falls back to the username.
	Name string `json:"name,omitempty"`
	// Image is an optional avatar URL shown instead of the Gravatar derived
	// from the username. Empty falls back to Gravatar, then a letter avatar.
	Image string `json:"image,omitempty"`
}

// AdminUsers is the on-disk shape of .admin-users.json — a list of named admin
// users. They authenticate alongside the shared .passcode.json: either secret
// opens an editor session, but a per-user password is individually revocable
// without rotating the shared passcode.
type AdminUsers struct {
	Users []AdminUser `json:"users"`
}

// ReadAdminUsers returns the named-admin list. Missing file → empty list, not
// an error (a deck without named admins just uses the shared passcode).
// Called on every presence heartbeat, so the parsed list is cached keyed on
// the file's mtime+size — a hit costs one os.Stat.
func (s *Store) ReadAdminUsers() (AdminUsers, error) {
	var u AdminUsers
	path := filepath.Join(s.root, adminUsersFile)
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return u, nil
	}
	if err != nil {
		return u, err
	}
	stamp := fileStamp{modTime: fi.ModTime(), size: fi.Size()}
	s.adminCacheMu.RLock()
	c := s.adminCache
	s.adminCacheMu.RUnlock()
	if c != nil && c.stamp == stamp {
		return AdminUsers{Users: slices.Clone(c.users)}, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return u, nil
	}
	if err != nil {
		return u, err
	}
	if err := json.Unmarshal(b, &u); err != nil {
		return u, fmt.Errorf("decode admin users: %w", err)
	}
	s.adminCacheMu.Lock()
	s.adminCache = &adminCacheEntry{stamp: stamp, users: slices.Clone(u.Users)}
	s.adminCacheMu.Unlock()
	return u, nil
}

func (s *Store) WriteAdminUsers(u AdminUsers) error {
	m := s.lockFor("@admin-users")
	m.Lock()
	defer m.Unlock()
	if u.Users == nil {
		u.Users = []AdminUser{}
	}
	if err := writeJSONAtomicSecret(filepath.Join(s.root, adminUsersFile), u); err != nil {
		return err
	}
	s.adminCacheMu.Lock()
	s.adminCache = nil // next ReadAdminUsers re-stamps and re-parses
	s.adminCacheMu.Unlock()
	if err := s.ensureGitignore(adminUsersFile); err != nil {
		log.Printf("warn: admin users written but .gitignore update failed: %v", err)
	}
	return nil
}

// ViewerUser is one entry in .viewer-users.json. Same shape as Passcode but
// the username is the lookup key, not just an audit string.
type ViewerUser struct {
	Username string `json:"username"`
	Hash     string `json:"hash"` // bcrypt
}

// ViewerUsers is the on-disk shape of .viewer-users.json — a list of users
// with bcrypt-hashed passwords. Order is the order the admin added them.
type ViewerUsers struct {
	Users []ViewerUser `json:"users"`
}

// ReadViewerPasscode returns the shared-mode viewer passcode sidecar.
// (false, nil) means no file — the deck has not been configured for shared
// viewer auth yet.
func (s *Store) ReadViewerPasscode() (Passcode, bool, error) {
	var p Passcode
	b, err := os.ReadFile(filepath.Join(s.root, viewerPassFile))
	if errors.Is(err, os.ErrNotExist) {
		return p, false, nil
	}
	if err != nil {
		return p, false, err
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return p, false, fmt.Errorf("decode viewer passcode: %w", err)
	}
	return p, true, nil
}

func (s *Store) WriteViewerPasscode(p Passcode) error {
	m := s.lockFor("@viewer-passcode")
	m.Lock()
	defer m.Unlock()
	if err := writeJSONAtomicSecret(filepath.Join(s.root, viewerPassFile), p); err != nil {
		return err
	}
	if err := s.ensureGitignore(viewerPassFile); err != nil {
		log.Printf("warn: viewer passcode written but .gitignore update failed: %v", err)
	}
	return nil
}

// DeleteViewerPasscode removes the shared-mode sidecar. Used when the admin
// switches viewer-auth mode away from "shared". Missing file is not an error.
func (s *Store) DeleteViewerPasscode() error {
	m := s.lockFor("@viewer-passcode")
	m.Lock()
	defer m.Unlock()
	err := os.Remove(filepath.Join(s.root, viewerPassFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// ReadViewerUsers returns the per-user list. Missing file → empty list, not
// an error (a freshly configured deck just has no users yet).
func (s *Store) ReadViewerUsers() (ViewerUsers, error) {
	var u ViewerUsers
	b, err := os.ReadFile(filepath.Join(s.root, viewerUsersFile))
	if errors.Is(err, os.ErrNotExist) {
		return u, nil
	}
	if err != nil {
		return u, err
	}
	if err := json.Unmarshal(b, &u); err != nil {
		return u, fmt.Errorf("decode viewer users: %w", err)
	}
	return u, nil
}

func (s *Store) WriteViewerUsers(u ViewerUsers) error {
	m := s.lockFor("@viewer-users")
	m.Lock()
	defer m.Unlock()
	if u.Users == nil {
		u.Users = []ViewerUser{}
	}
	if err := writeJSONAtomicSecret(filepath.Join(s.root, viewerUsersFile), u); err != nil {
		return err
	}
	if err := s.ensureGitignore(viewerUsersFile); err != nil {
		log.Printf("warn: viewer users written but .gitignore update failed: %v", err)
	}
	return nil
}

// AuthToken is the on-disk shape of one persisted editor/viewer session in
// .auth-tokens.json. It mirrors the handlers package's in-memory authToken but
// with exported fields and the bearer string carried inline (it's the map key
// in memory). Persisting these lets sessions survive a server restart instead
// of logging every connected user out — the file is gitignored because the
// tokens are live credentials.
type AuthToken struct {
	Expires  time.Time         `json:"expires"`
	Fields   map[string]string `json:"fields,omitempty"`
	Token    string            `json:"token"`
	Username string            `json:"username"`
	CSRF     string            `json:"csrf"`
	Role     string            `json:"role,omitempty"`
}

// ReadAuthTokens returns the persisted session tokens. A missing file is not an
// error (no sessions have been minted yet) — it returns an empty slice. The
// caller is responsible for dropping expired entries.
func (s *Store) ReadAuthTokens() ([]AuthToken, error) {
	b, err := os.ReadFile(filepath.Join(s.root, authTokensFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var toks []AuthToken
	if err := json.Unmarshal(b, &toks); err != nil {
		return nil, fmt.Errorf("decode auth tokens: %w", err)
	}
	return toks, nil
}

// WriteAuthTokens replaces the persisted session set atomically. The caller
// passes the full live set (already pruned of expired entries); this is a full
// overwrite, not an append. Keeps the file gitignored so live tokens never get
// committed.
func (s *Store) WriteAuthTokens(toks []AuthToken) error {
	m := s.lockFor("@auth-tokens")
	m.Lock()
	defer m.Unlock()
	if err := writeJSONAtomicSecret(filepath.Join(s.root, authTokensFile), toks); err != nil {
		return err
	}
	if err := s.ensureGitignore(authTokensFile); err != nil {
		log.Printf("warn: auth tokens written but .gitignore update failed: %v", err)
	}
	return nil
}

// ensureGitignore appends `pattern` to the deck's .gitignore if it isn't
// already present (any line matching exactly, with or without leading "/").
// Creates the file if missing. Idempotent.
func (s *Store) ensureGitignore(pattern string) error {
	path := filepath.Join(s.root, ".gitignore")
	s.gitignoreMu.Lock()
	defer s.gitignoreMu.Unlock()
	stampOf := func() (fileStamp, bool) {
		fi, err := os.Stat(path)
		if err != nil {
			return fileStamp{}, false
		}
		return fileStamp{modTime: fi.ModTime(), size: fi.Size()}, true
	}
	if st, ok := stampOf(); ok && s.gitignoreOK[pattern] == st {
		return nil
	}
	remember := func() {
		if st, ok := stampOf(); ok {
			if s.gitignoreOK == nil {
				s.gitignoreOK = map[string]fileStamp{}
			}
			s.gitignoreOK[pattern] = st
		}
	}

	existing, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for line := range strings.SplitSeq(string(existing), "\n") {
		t := strings.TrimSpace(line)
		if t == pattern || t == "/"+pattern {
			remember()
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
	if err := os.WriteFile(path, []byte(b.String()), deckPerm); err != nil {
		return err
	}
	remember()
	return nil
}

func (s *Store) AssetsDir() string { return filepath.Join(s.root, assetsDir) }

// AssetsRoot returns the os.Root confined to <deck>/assets. All handlers that
// touch user-supplied filenames inside the assets tree (upload, rename,
// delete, list, serve, terminal cwd) should go through this root so the
// kernel enforces the boundary instead of string-prefix checks.
func (s *Store) AssetsRoot() *os.Root { return s.assetsRoot }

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
	path := filepath.Join(s.root, deckFile)
	fi, err := os.Stat(path)
	if err != nil {
		return d, err
	}
	stamp := fileStamp{modTime: fi.ModTime(), size: fi.Size()}
	s.deckCacheMu.RLock()
	c := s.deckCache
	s.deckCacheMu.RUnlock()
	if c != nil && c.stamp == stamp {
		return c.deck.Clone(), nil
	}
	b, err := os.ReadFile(path)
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
	// The stamp was taken before the read: if a writer raced in between, the
	// content may be newer than the stamp claims, and the very next stat
	// misses and re-reads — never serves stale data.
	s.deckCacheMu.Lock()
	s.deckCache = &deckCacheEntry{stamp: stamp, deck: d.Clone()}
	s.deckCacheMu.Unlock()
	return d, nil
}

// DeckViewerAuthMode returns the deck's viewer-auth mode. It is consulted on
// every public page and read-API request, so on a cache hit it reads the
// cached deck in place instead of paying ReadDeck's full Clone.
func (s *Store) DeckViewerAuthMode() (string, error) {
	fi, err := os.Stat(filepath.Join(s.root, deckFile))
	if err != nil {
		return "", err
	}
	stamp := fileStamp{modTime: fi.ModTime(), size: fi.Size()}
	s.deckCacheMu.RLock()
	c := s.deckCache
	s.deckCacheMu.RUnlock()
	if c != nil && c.stamp == stamp {
		return c.deck.ViewerAuthMode(), nil
	}
	d, err := s.ReadDeck()
	if err != nil {
		return "", err
	}
	return d.ViewerAuthMode(), nil
}

func (s *Store) WriteDeck(d model.Deck) (model.Deck, error) {
	s.globalMu.RLock()
	defer s.globalMu.RUnlock()
	m := s.lockFor("@deck")
	m.Lock()
	defer m.Unlock()
	return s.writeDeckLocked(d)
}

// WriteDeckIfMatch writes the deck only if the on-disk version equals
// expected. Returns ErrVersionMismatch when stale. expected==0 means "no
// version check" (legacy clients).
func (s *Store) WriteDeckIfMatch(d model.Deck, expected int64) (model.Deck, error) {
	s.globalMu.RLock()
	defer s.globalMu.RUnlock()
	m := s.lockFor("@deck")
	m.Lock()
	defer m.Unlock()
	if expected != 0 {
		current := s.readDeckVersion()
		if current != expected {
			return d, ErrVersionMismatch
		}
	}
	return s.writeDeckLocked(d)
}

// writeDeckLocked is the inner write. Caller must already have exclusive
// write access to the deck — either by holding the @deck per-id lock, or
// by holding globalMu exclusively (used by bulk operations like
// RescaleCanvas).
//
// Bumps Version monotonically (incoming Version is ignored; server is
// authoritative). Returns the deck as written so callers can echo the new
// Version back.
func (s *Store) writeDeckLocked(d model.Deck) (model.Deck, error) {
	if d.Canvas.Width == 0 || d.Canvas.Height == 0 {
		d.Canvas = model.DefaultCanvas()
	}
	if d.Slides == nil {
		d.Slides = []string{}
	}
	d.Version = s.readDeckVersion() + 1
	if err := writeJSONAtomic(filepath.Join(s.root, deckFile), d); err != nil {
		return d, err
	}
	s.deckCacheMu.Lock()
	s.deckCache = nil // next ReadDeck re-stamps and re-parses
	s.deckCacheMu.Unlock()
	// Best-effort snapshot: failure only costs merge a base, primary write succeeded.
	if err := s.snapshotDeck(d); err != nil {
		log.Printf("warn: deck history snapshot v%d failed: %v", d.Version, err)
	}
	return d, nil
}

func (s *Store) ReadSlide(id string) (model.Slide, error) {
	if !validID(id) {
		return model.Slide{}, errors.New("invalid id")
	}
	if sl, ok := s.slideCache.get(id); ok {
		return sl, nil
	}
	// Lock around disk-read + put so we can't publish stale data past a writer's invalidate.
	m := s.lockFor(id)
	m.Lock()
	defer m.Unlock()
	// Another reader may have populated while we waited.
	if sl, ok := s.slideCache.get(id); ok {
		return sl, nil
	}
	sl, err := s.readSlideFromDisk(id)
	if err != nil {
		return sl, err
	}
	s.slideCache.put(id, sl)
	// Give caller its own Elements backing so mutations don't touch the cache.
	return cloneSlideForCaller(sl), nil
}

// readSlideFromDisk reads and parses one slide JSON file without
// consulting the cache. Used by ReadSlide on cache miss and by
// readSlideUnlocked (which is itself called from contexts that already
// hold the per-id lock or globalMu exclusively).
func (s *Store) readSlideFromDisk(id string) (model.Slide, error) {
	var sl model.Slide
	b, err := s.slidesRoot.ReadFile(id + ".json")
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
	// Pre-marshal action timeline so renderer's data-slide-actions embed is a byte-copy, not re-marshal.
	sl.ActionsRaw = model.NonInitActionsJSON(sl.Actions)
	return sl, nil
}

func (s *Store) WriteSlide(sl model.Slide) (model.Slide, error) {
	if !validID(sl.ID) {
		return sl, errors.New("invalid id")
	}
	if err := model.ValidateSlide(sl); err != nil {
		return sl, fmt.Errorf("invalid slide: %w", err)
	}
	s.globalMu.RLock()
	defer s.globalMu.RUnlock()
	m := s.lockFor(sl.ID)
	m.Lock()
	defer m.Unlock()
	return s.writeSlideLocked(sl)
}

// WriteSlideIfMatch writes the slide only if the on-disk version equals
// expected. Returns ErrVersionMismatch when stale. expected==0 means "no
// version check" (legacy clients or first-time writes).
func (s *Store) WriteSlideIfMatch(sl model.Slide, expected int64) (model.Slide, error) {
	if !validID(sl.ID) {
		return sl, errors.New("invalid id")
	}
	if err := model.ValidateSlide(sl); err != nil {
		return sl, fmt.Errorf("invalid slide: %w", err)
	}
	s.globalMu.RLock()
	defer s.globalMu.RUnlock()
	m := s.lockFor(sl.ID)
	m.Lock()
	defer m.Unlock()
	if expected != 0 {
		current := s.readSlideVersion(sl.ID)
		if current != expected {
			return sl, ErrVersionMismatch
		}
	}
	return s.writeSlideLocked(sl)
}

// writeSlideLocked is the inner write. Caller must already have exclusive
// write access to this slide — either by holding the per-id lock, or by
// holding globalMu exclusively (which excludes every other writer at the
// store level and is what bulk operations like RewriteAssetRefs and
// RescaleCanvas rely on instead of taking N per-id locks).
//
// Bumps Version monotonically (incoming Version is ignored). Returns the slide
// as written (with the new Version) so callers can echo it back to clients.
func (s *Store) writeSlideLocked(sl model.Slide) (model.Slide, error) {
	if sl.Elements == nil {
		sl.Elements = []model.Element{}
	}
	sl.Version = s.readSlideVersion(sl.ID) + 1
	model.StampEngineVersions(&sl, func() model.Slide {
		prev, _ := s.readSlideFromDisk(sl.ID) // missing → zero slide: every element is new
		return prev
	})
	if err := writeJSONAtomicInRoot(s.slidesRoot, sl.ID+".json", sl); err != nil {
		return sl, err
	}
	// Invalidate before snapshot so readers can't see stale cache after commit.
	s.slideCache.invalidate(sl.ID)
	if err := s.snapshotSlide(sl); err != nil {
		log.Printf("warn: slide %s history snapshot v%d failed: %v", sl.ID, sl.Version, err)
	}
	return sl, nil
}

// snapshotSlide writes sl into .history/slides/<id>/<version>.json and prunes
// the oldest snapshots above historyKeep. Best-effort — caller must hold the
// per-id write lock so the snapshot reflects the just-written file.
func (s *Store) snapshotSlide(sl model.Slide) error {
	dir := filepath.Join(s.root, historyDir, slidesDir, sl.ID)
	if err := os.MkdirAll(dir, deckDPerm); err != nil {
		return err
	}
	name := fmt.Sprintf("%020d.json", sl.Version)
	if err := writeJSONAtomic(filepath.Join(dir, name), sl); err != nil {
		return err
	}
	return pruneHistory(dir, historyKeep)
}

// snapshotDeck writes d into .history/deck/<version>.json and prunes.
func (s *Store) snapshotDeck(d model.Deck) error {
	dir := filepath.Join(s.root, historyDir, "deck")
	if err := os.MkdirAll(dir, deckDPerm); err != nil {
		return err
	}
	name := fmt.Sprintf("%020d.json", d.Version)
	if err := writeJSONAtomic(filepath.Join(dir, name), d); err != nil {
		return err
	}
	return pruneHistory(dir, historyKeep)
}

// ClearHistory removes every retained version snapshot (the whole .history
// tree). The on-disk merge/version base window is lost; current slides and the
// deck manifest are untouched, and .history is recreated lazily on the next
// write. Missing dir is not an error (RemoveAll handles it).
func (s *Store) ClearHistory() error {
	return os.RemoveAll(filepath.Join(s.root, historyDir))
}

// pruneHistory deletes the oldest .json files in dir, keeping keep newest.
// Snapshot filenames are zero-padded versions so lexical sort == version sort.
func pruneHistory(dir string, keep int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		names = append(names, e.Name())
	}
	if len(names) <= keep {
		return nil
	}
	slices.Sort(names)
	for _, n := range names[:len(names)-keep] {
		if err := os.Remove(filepath.Join(dir, n)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// ReadSlideAtVersion returns the historical snapshot at version v. Returns
// (zero, false, nil) when the snapshot has been pruned out — callers must
// treat that as "no base available, fall back to conflict-on-overlap."
func (s *Store) ReadSlideAtVersion(id string, v int64) (model.Slide, bool, error) {
	var sl model.Slide
	if !validID(id) || v <= 0 {
		return sl, false, nil
	}
	path := filepath.Join(s.root, historyDir, slidesDir, id, fmt.Sprintf("%020d.json", v))
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return sl, false, nil
	}
	if err != nil {
		return sl, false, err
	}
	if err := json.Unmarshal(b, &sl); err != nil {
		return sl, false, fmt.Errorf("decode slide history %s v%d: %w", id, v, err)
	}
	if sl.Elements == nil {
		sl.Elements = []model.Element{}
	}
	return sl, true, nil
}

// ReadDeckAtVersion returns the historical deck snapshot at version v.
func (s *Store) ReadDeckAtVersion(v int64) (model.Deck, bool, error) {
	var d model.Deck
	if v <= 0 {
		return d, false, nil
	}
	path := filepath.Join(s.root, historyDir, "deck", fmt.Sprintf("%020d.json", v))
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return d, false, nil
	}
	if err != nil {
		return d, false, err
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return d, false, fmt.Errorf("decode deck history v%d: %w", v, err)
	}
	if d.Slides == nil {
		d.Slides = []string{}
	}
	return d, true, nil
}

func (s *Store) DeleteSlide(id string) error {
	if !validID(id) {
		return errors.New("invalid id")
	}
	s.globalMu.RLock()
	defer s.globalMu.RUnlock()
	m := s.lockFor(id)
	m.Lock()
	defer m.Unlock()
	err := s.slidesRoot.Remove(id + ".json")
	if errors.Is(err, os.ErrNotExist) {
		s.slideCache.invalidate(id)
		return ErrNotFound
	}
	if err == nil {
		s.slideCache.invalidate(id)
	}
	return err
}

// RewriteAssetRefs walks every slide and rewrites references to the renamed
// asset in slide.Background.Image and image-element content.src. Both
// `assets/<old>` and `/assets/<old>` forms are matched. If newName is empty,
// references are cleared instead of rewritten. Returns the number of slides
// modified.
//
// Holds globalMu (exclusive) for the duration so no concurrent slide writer
// can interleave: without this, a slide write that lands between our read
// and our write inside the loop would be silently overwritten with the
// stale version, and a slide created mid-scan would have its asset refs
// missed entirely.
func (s *Store) RewriteAssetRefs(oldName, newName string) (int, error) {
	if oldName == "" || oldName == newName {
		return 0, nil
	}
	s.globalMu.Lock()
	defer s.globalMu.Unlock()
	ids, err := s.ListSlideFiles()
	if err != nil {
		return 0, err
	}
	updated := 0
	for _, id := range ids {
		// Exclusive globalMu already blocks all writers; per-id locks would be redundant.
		sl, err := s.readSlideUnlocked(id)
		if err != nil {
			return updated, fmt.Errorf("read slide %s: %w", id, err)
		}
		changed := rewriteSlideAssetRefs(&sl, oldName, newName)
		if changed {
			if _, err := s.writeSlideLocked(sl); err != nil {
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

// swapAssetPath replaces `src` with `newName` if it equals `oldName`.
// `src` is a bare assets-relative path (e.g. `pics/logo.png`) — the
// canonical shape since the editor strips the `assets/` prefix on input
// and the renderer prepends `/assets/` on emit. If newName is empty the
// reference is cleared (replaced with "").
func swapAssetPath(src, oldName, newName string) (string, bool) {
	if src == "" || src != oldName {
		return src, false
	}
	return newName, true
}

func matchesAssetPath(src, name string) bool {
	return src != "" && name != "" && src == name
}

func (s *Store) ListSlideFiles() ([]string, error) {
	dir, err := s.slidesRoot.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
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
	slices.Sort(ids)
	return ids, nil
}

func writeJSONAtomic(path string, v any) error {
	return writeJSONAtomicPerm(path, v, deckPerm)
}

// writeJSONAtomicSecret is writeJSONAtomic for the credential sidecars:
// owner-only permissions so other local users can't read hashes or live
// session tokens. The atomic rename means an existing world-readable file
// is replaced wholesale, so a rewrite also repairs old files' modes.
func writeJSONAtomicSecret(path string, v any) error {
	return writeJSONAtomicPerm(path, v, secretPerm)
}

func writeJSONAtomicPerm(path string, v any, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	enc := json.NewEncoder(tmp)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Chmod(tmpPath, perm); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// writeJSONAtomicInRoot is writeJSONAtomic confined to an os.Root. The temp
// file is created in the same root-relative directory as the destination so
// the rename is on the same filesystem (atomic) and never crosses the root
// boundary. name must be the root-relative target path.
func writeJSONAtomicInRoot(root *os.Root, name string, v any) error {
	dir := filepath.Dir(name)
	if dir == "" {
		dir = "."
	}
	// os.Root has no CreateTemp; generate our own unique name.
	var rb [8]byte
	if _, err := rand.Read(rb[:]); err != nil {
		return err
	}
	tmpName := filepath.Join(dir, fmt.Sprintf(".tmp-%x", rb))
	tmp, err := root.OpenFile(tmpName, os.O_RDWR|os.O_CREATE|os.O_EXCL, deckPerm)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(tmp)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		_ = tmp.Close()
		_ = root.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = root.Remove(tmpName)
		return err
	}
	if err := root.Rename(tmpName, name); err != nil {
		_ = root.Remove(tmpName)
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
