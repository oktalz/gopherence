package handlers

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/oktalz/gopherence/model"
	"github.com/oktalz/gopherence/store"
)

// Unique-session workspaces (deck.uniqueSession.enabled).
//
// Every identity — a user, or a distinct value of a configured header — gets
// one private workspace for the life of the server process:
//
//	/tmp/slides-ws-<id>/assets   copy of the deck's assets/, where runs happen
//	/tmp/slides-ws-<id>/ctx      that identity's named useTmp contexts
//
// All terminal runs of that identity use it, and stay private (not broadcast,
// not persisted). Code spliced before a run is written into the workspace
// copy and restored afterwards, so the shared assets are never touched.
//
// Author edits to assets/ after a workspace was made are synced in at the
// start of each run, unless the workspace changed that file itself (the
// session's own change wins).

// Caps on the initial copy: a media-heavy deck fails loudly instead of
// duplicating gigabytes per identity.
const (
	workspaceMaxBytes = 512 << 20
	workspaceMaxFiles = 50000
	// workspaceMaxRuns caps the terminal runs one workspace keeps for replay.
	workspaceMaxRuns = 256
)

type workspace struct {
	err error

	assets *os.Root // dir/assets, kept open for the process lifetime

	stamps  map[string]wsStamp     // per assets-relative file: what was last synced
	current map[string]string      // "slide:el" → latest useTmp dir (per-workspace tmpCurrent)
	runs    map[string]TerminalRun // "slide:el" → last completed run of this workspace

	// fileLocks serialise splice→run→restore per target file, so the same
	// identity running one element from two tabs at once can't run the other
	// tab's code. Different files (and different identities) run in parallel.
	fileLocks sync.Map // rel path → *sync.Mutex

	dir  string // /tmp/slides-ws-<id>
	ctx  string // dir/ctx: named contexts root
	once sync.Once

	mu sync.Mutex
}

// wsStamp records a synced file: the source's mtime/size at copy time and
// the workspace copy's mtime right after, to tell "author changed it" from
// "this session changed it".
type wsStamp struct {
	srcMod  time.Time
	wsMod   time.Time
	srcSize int64
	// wsSum catches a session write in the same mtime tick as the copy.
	wsSum [sha256.Size]byte
}

// wsFileSum hashes a workspace file; a missing file gives the zero sum.
func wsFileSum(root *os.Root, p string) (sum [sha256.Size]byte) {
	if data, err := root.ReadFile(p); err == nil {
		sum = sha256.Sum256(data)
	}
	return sum
}

// uniqueSession returns the deck's setting and whether it is enabled.
func (d *deps) uniqueSession() (model.UniqueSession, bool) {
	deck, err := d.st.ReadDeck()
	if err != nil || !deck.UniqueSessionEnabled() {
		return model.UniqueSession{}, false
	}
	return *deck.UniqueSession, true
}

// workspaceKey names the caller's workspace: the configured header's value,
// else the session's username (the email header in --no-admin mode).
func (d *deps) workspaceKey(r *http.Request, cfg model.UniqueSession) (string, error) {
	if h := strings.TrimSpace(cfg.Header); h != "" {
		v := strings.TrimSpace(r.Header.Get(h))
		if v == "" {
			return "", fmt.Errorf("unique session: request has no %s header", h)
		}
		return "h:" + v, nil
	}
	name, role, ok := d.identityFromRequest(r)
	if !ok || name == "" {
		return "", errors.New("unique session: not logged in")
	}
	// Every nameless --no-admin visitor is "anonymous": one shared key would
	// hand each of them the others' files and runs.
	if role == "noadmin" && name == anonymousUser {
		return "", errors.New("unique session: no user name")
	}
	return "u:" + strings.ToLower(name), nil
}

// workspaceFor returns the caller's workspace. (nil, nil) when unique
// sessions are off, or when create is false and none exists yet (read paths
// must not allocate a copy just to answer "nothing here").
func (d *deps) workspaceFor(r *http.Request, create bool) (*workspace, error) {
	cfg, on := d.uniqueSession()
	if !on {
		return nil, nil
	}
	key, err := d.workspaceKey(r, cfg)
	if err != nil {
		return nil, err
	}
	d.wsMu.Lock()
	ws := d.workspaces[key]
	if ws == nil {
		if !create {
			d.wsMu.Unlock()
			return nil, nil
		}
		ws = &workspace{}
		d.workspaces[key] = ws
	}
	d.wsMu.Unlock()

	// Copy outside wsMu: other identities aren't blocked by this one's copy;
	// concurrent first runs of the same identity wait on once.
	ws.once.Do(func() { ws.err = d.initWorkspace(ws, key) })
	// A workspace whose folder vanished (tmp cleaner, manual rm) is dropped
	// and rebuilt from assets/ rather than failing every run with "stat".
	if ws.err == nil && create {
		if _, err := os.Stat(filepath.Join(ws.dir, "assets")); err != nil {
			d.wsMu.Lock()
			if d.workspaces[key] == ws {
				delete(d.workspaces, key)
			}
			d.wsMu.Unlock()
			_ = ws.assets.Close()
			log.Printf("slides: unique session workspace %s is gone, rebuilding", ws.dir)
			return d.workspaceFor(r, create)
		}
	}
	if ws.err != nil {
		d.wsMu.Lock()
		if d.workspaces[key] == ws {
			delete(d.workspaces, key) // let a later run retry
		}
		d.wsMu.Unlock()
		return nil, ws.err
	}
	return ws, nil
}

func (d *deps) initWorkspace(ws *workspace, key string) error {
	dir := filepath.Join(os.TempDir(), "slides-ws-"+store.NewID())
	for _, sub := range []string{"assets", "ctx"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			return err
		}
	}
	root, err := os.OpenRoot(filepath.Join(dir, "assets"))
	if err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	ws.dir, ws.ctx, ws.assets = dir, filepath.Join(dir, "ctx"), root
	ws.stamps = map[string]wsStamp{}
	ws.current = map[string]string{}
	src := d.st.AssetsRoot().FS()
	err = copyTreeCapped(src, root, workspaceMaxFiles, workspaceMaxBytes, func(p string, info fs.FileInfo, data []byte) {
		ws.stamps[p] = wsStamp{srcMod: info.ModTime(), srcSize: info.Size(), wsMod: wsModTime(root, p), wsSum: sha256.Sum256(data)}
	})
	if err != nil {
		_ = root.Close()
		_ = os.RemoveAll(dir)
		return fmt.Errorf("unique session: copy assets: %w", err)
	}
	d.tmpMu.Lock()
	d.tmpDirs = append(d.tmpDirs, dir) // removed on shutdown
	d.tmpMu.Unlock()
	who := key[2:]
	if len(who) > 3 {
		who = who[:3] + "…" // log a hint, not the identity
	}
	log.Printf("slides: unique session workspace for %s%s -> %s", key[:2], who, dir)
	return nil
}

func wsModTime(root *os.Root, p string) time.Time {
	if fi, err := root.Stat(p); err == nil {
		return fi.ModTime()
	}
	return time.Time{}
}

// sync brings author changes to assets/ into the workspace: new files are
// copied in, changed files are re-copied unless the workspace modified its
// own copy since the last sync. Deletions upstream are left alone.
func (ws *workspace) sync(src fs.FS) error {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return fs.WalkDir(src, ".", func(p string, de fs.DirEntry, err error) error {
		if err != nil || p == "." || de.IsDir() || !de.Type().IsRegular() {
			return nil // best effort: an unreadable entry just isn't synced
		}
		info, err := de.Info()
		if err != nil {
			return nil
		}
		st, known := ws.stamps[p]
		if known && st.srcMod.Equal(info.ModTime()) && st.srcSize == info.Size() {
			return nil // author hasn't touched it
		}
		cur := wsModTime(ws.assets, p)
		switch {
		case !known && !cur.IsZero():
			return nil // a file the session created itself: keep it
		case known && (!cur.Equal(st.wsMod) || wsFileSum(ws.assets, p) != st.wsSum):
			return nil // the session changed its copy: session wins
		}
		data, err := fs.ReadFile(src, p)
		if err != nil {
			return nil
		}
		if dir := path.Dir(p); dir != "." {
			if err := ws.assets.MkdirAll(dir, 0o755); err != nil {
				return nil
			}
		}
		if err := ws.assets.WriteFile(p, data, info.Mode().Perm()|0o200); err != nil {
			return nil
		}
		ws.stamps[p] = wsStamp{srcMod: info.ModTime(), srcSize: info.Size(), wsMod: wsModTime(ws.assets, p), wsSum: sha256.Sum256(data)}
		return nil
	})
}

// spliceInto writes sp into the workspace copy and returns a func that puts
// the original back (bytes and mtime, so sync still sees it as untouched).
// The target file stays locked until restore runs: a concurrent run of the
// same file in this workspace waits for it.
func (ws *workspace) spliceInto(sp *isolatedSplice) (restore func(), err error) {
	rel, err := resolveAssetPath(sp.Path)
	if err != nil {
		return nil, fmt.Errorf("target file: %w", err)
	}
	rel = filepath.ToSlash(rel)
	lk, _ := ws.fileLocks.LoadOrStore(rel, &sync.Mutex{})
	mu, isMutex := lk.(*sync.Mutex)
	if !isMutex {
		return nil, fmt.Errorf("target file: unexpected lock type %T", lk)
	}
	mu.Lock()
	ok := false
	defer func() {
		if !ok {
			mu.Unlock()
		}
	}()
	fi, statErr := ws.assets.Stat(rel)
	original, readErr := ws.assets.ReadFile(rel)
	exists := readErr == nil
	if readErr != nil && !errors.Is(readErr, fs.ErrNotExist) {
		return nil, readErr
	}
	if dir := path.Dir(rel); dir != "." {
		if err := ws.assets.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	if err := ws.assets.WriteFile(rel, splicedBytes(original, exists, sp.Content, sp.StartLine, sp.Lines), 0o644); err != nil {
		return nil, err
	}
	ok = true
	return func() {
		defer mu.Unlock()
		if !exists {
			_ = ws.assets.Remove(rel)
			return
		}
		if err := ws.assets.WriteFile(rel, original, 0o644); err == nil && statErr == nil {
			_ = ws.assets.Chtimes(rel, fi.ModTime(), fi.ModTime())
		}
	}, nil
}

func (ws *workspace) setCurrent(key, dir string) {
	ws.mu.Lock()
	ws.current[key] = dir
	ws.mu.Unlock()
}

func (ws *workspace) getCurrent(key string) string {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return ws.current[key]
}

// readWorkspace is the read-side lookup: on reports whether unique sessions
// are enabled; ws is the caller's workspace if one exists (never created
// here). With on && ws == nil there is simply nothing to read yet.
func (d *deps) readWorkspace(r *http.Request) (ws *workspace, on bool) {
	if _, enabled := d.uniqueSession(); !enabled {
		return nil, false
	}
	ws, _ = d.workspaceFor(r, false)
	return ws, true
}

// wsTerminalDir / wsContextDir resolve a terminal's latest useTmp dir and a
// named context dir inside a workspace ("" when none).
func (ws *workspace) terminalDir(slideID, elID string) string {
	if ws == nil {
		return ""
	}
	return ws.getCurrent(slideID + ":" + elID)
}

func (ws *workspace) contextDir(context string) string {
	if ws == nil || !validContextName(context) {
		return ""
	}
	return filepath.Join(ws.ctx, context)
}

// readUnder reads rel (validated) from dir through the cached os.Root pool.
func (d *deps) readUnder(dir, rel string) ([]byte, error) {
	if dir == "" {
		return nil, os.ErrNotExist
	}
	clean := filepath.ToSlash(filepath.Clean(rel))
	if clean == "" || clean == "." || clean == ".." ||
		strings.HasPrefix(clean, "../") || filepath.IsAbs(clean) {
		return nil, fs.ErrInvalid
	}
	return d.tmpRoots.readFile(dir, clean)
}

// saveRun keeps the last completed run of one terminal for this workspace.
// Same signature as deps.persistRun; the context is not needed here.
func (ws *workspace) saveRun(slideID, elID, _ string, lines []TerminalLine, exit int) {
	if slideID == "" || elID == "" {
		return
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if ws.runs == nil {
		ws.runs = map[string]TerminalRun{}
	}
	key := slideID + ":" + elID
	// The ids come from the request: cap the map, dropping the oldest run.
	if _, ok := ws.runs[key]; !ok && len(ws.runs) >= workspaceMaxRuns {
		oldest := ""
		for k, r := range ws.runs {
			if oldest == "" || r.Ts < ws.runs[oldest].Ts {
				oldest = k
			}
		}
		delete(ws.runs, oldest)
	}
	ws.runs[key] = TerminalRun{
		SlideID: slideID,
		ElID:    elID,
		Lines:   append([]TerminalLine(nil), lines...),
		Exit:    exit,
		Ts:      time.Now().UnixMilli(),
	}
}

// loadRun returns the last completed run of one terminal in this workspace.
func (ws *workspace) loadRun(slideID, elID string) (TerminalRun, bool) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	run, ok := ws.runs[slideID+":"+elID]
	return run, ok
}
