package handlers

import (
	"errors"
	"io/fs"
	"os"
	"sync"
)

// tmpRootCache caches open os.Root handles for the tmp directories that
// dynamic code elements read through on every render and every 2s poll tick
// (readTerminalFile / readContextFile). Opening a root per request is
// correct but costs an openat/close pair each time and, under load, an
// unbounded stream of short-lived fds on public (viewer-gated) endpoints.
// Per-run dirs churn, so a tiny FIFO of open roots is enough; fd usage is
// bounded by tmpRootCacheCap.
//
// Coherence: a cached handle can outlive its directory (runs replace their
// tmp dir, contexts get reset). ENOENT from a cached root is ambiguous —
// "file not written yet" (normal) or "dir deleted under the fd" — so on
// ENOENT the entry is dropped and the read retried against a fresh open,
// which reports exactly what the uncached code would have.
type tmpRootCache struct {
	mu    sync.RWMutex
	roots map[string]*os.Root
	order []string // FIFO of keys for cap eviction
}

const tmpRootCacheCap = 8

// readFile reads name (a pre-validated root-relative path) inside dir,
// reusing a cached open root when one exists.
func (c *tmpRootCache) readFile(dir, name string) ([]byte, error) {
	if b, err, ok := c.readCached(dir, name); ok {
		return b, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	b, err := root.ReadFile(name)
	c.insert(dir, root)
	return b, err
}

// readCached attempts the read through a cached root. ok=false means the
// caller should retry with a fresh open (no entry, or the entry was dropped
// because its directory may be gone).
func (c *tmpRootCache) readCached(dir, name string) (b []byte, err error, ok bool) {
	c.mu.RLock()
	r := c.roots[dir]
	if r == nil {
		c.mu.RUnlock()
		return nil, nil, false
	}
	// Read while holding RLock so eviction (which closes roots under the
	// write lock) can't close this handle mid-read.
	b, err = r.ReadFile(name)
	c.mu.RUnlock()
	if err != nil && errors.Is(err, fs.ErrNotExist) {
		c.drop(dir)
		return nil, nil, false
	}
	return b, err, true
}

func (c *tmpRootCache) insert(dir string, r *os.Root) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.roots[dir]; exists {
		// A concurrent open won the race; keep theirs.
		_ = r.Close()
		return
	}
	if c.roots == nil {
		c.roots = map[string]*os.Root{}
	}
	c.roots[dir] = r
	c.order = append(c.order, dir)
	for len(c.order) > tmpRootCacheCap {
		old := c.order[0]
		c.order = c.order[1:]
		if or := c.roots[old]; or != nil {
			_ = or.Close()
			delete(c.roots, old)
		}
	}
}

func (c *tmpRootCache) drop(dir string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.roots[dir]
	if r == nil {
		return
	}
	_ = r.Close()
	delete(c.roots, dir)
	for i, k := range c.order {
		if k == dir {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
}

// closeAll releases every cached handle. Called from Shutdown before the
// tmp dirs themselves are removed.
func (c *tmpRootCache) closeAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.roots {
		_ = r.Close()
	}
	c.roots = nil
	c.order = nil
}
