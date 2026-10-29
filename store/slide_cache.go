package store

import (
	"container/list"
	"sync"

	"github.com/oktalz/gopherence/model"
)

// slideCache is a small bounded LRU keyed by slide ID. It returns the
// parsed model.Slide as last seen on disk so hot fan-out paths — /print
// (walks every visible slide), the editor's slide-summary endpoint, etc. —
// stop paying file-read + json.Unmarshal per slide on every request.
//
// Coherence model: every write path that mutates a slide
// (writeSlideLocked, DeleteSlide) calls invalidate(id) while still
// holding the slide's per-id mutex. Readers acquire the same per-id
// mutex around their disk-read + cache-populate window (see ReadSlide),
// so a reader cannot publish a stale entry from a read that completed
// before a concurrent writer's invalidate.
//
// Caller-mutation safety: get() returns a model.Slide whose Elements
// slice is a fresh copy of the cached one. That covers two real test
// patterns — `cur.Elements = append(cur.Elements, x)` (without the
// copy, concurrent readers race on a shared backing array when
// json.Unmarshal leaves cap > len) and `cur.Elements[j].Field = ...`
// (without the copy, the indexed write lands in the cached struct).
// Nested pointer/slice fields inside each Element (Opacity, Padding,
// ClickAction, Content) are still shared — none of the production
// write paths mutate through those references in place; setContentString
// and cloneMutable both assign fresh slices/pointers.
//
// Capacity bounds memory: a deck with thousands of slides can't pin
// every one in RAM. Default 256, set in Open().
type slideCache struct {
	mu       sync.Mutex
	capacity int
	ll       *list.List
	entries  map[string]*list.Element
}

type slideCacheEntry struct {
	id    string
	slide model.Slide
}

func newSlideCache(capacity int) *slideCache {
	return &slideCache{
		capacity: capacity,
		ll:       list.New(),
		entries:  make(map[string]*list.Element, capacity),
	}
}

func (c *slideCache) get(id string) (model.Slide, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[id]
	if !ok {
		return model.Slide{}, false
	}
	c.ll.MoveToFront(e)
	return cloneSlideForCaller(e.Value.(*slideCacheEntry).slide), true
}

// cloneSlideForCaller returns a Slide whose Elements slice has its own
// backing array, so callers can append to it or mutate Elements[j] in
// place without disturbing the cached or any other caller's view.
// Element struct fields are value-copied; pointer-typed fields
// (Opacity, Padding, ClickAction) and the Content []byte are shared.
// None of the production write paths mutate through those references
// in place — setContentString and cloneMutable both allocate fresh
// slices/pointers — so sharing is safe.
func cloneSlideForCaller(sl model.Slide) model.Slide {
	if len(sl.Elements) == 0 {
		return sl
	}
	cp := make([]model.Element, len(sl.Elements))
	copy(cp, sl.Elements)
	sl.Elements = cp
	return sl
}

func (c *slideCache) put(id string, sl model.Slide) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[id]; ok {
		c.ll.MoveToFront(e)
		e.Value.(*slideCacheEntry).slide = sl
		return
	}
	el := c.ll.PushFront(&slideCacheEntry{id: id, slide: sl})
	c.entries[id] = el
	if c.ll.Len() > c.capacity {
		back := c.ll.Back()
		if back != nil {
			c.ll.Remove(back)
			delete(c.entries, back.Value.(*slideCacheEntry).id)
		}
	}
}

func (c *slideCache) invalidate(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[id]; ok {
		c.ll.Remove(e)
		delete(c.entries, id)
	}
}
