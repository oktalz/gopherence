package handlers

import (
	"cmp"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/oktalz/gopherence/model"
)

// elemRef is a compact identifier for an element in a history diff: its id plus
// the author-facing label (name, falling back to type) so the UI reads well.
type elemRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// historyEntry is one saved version: who/when, plus which elements were added,
// removed, or modified relative to the previous retained snapshot.
type historyEntry struct {
	Author   string    `json:"author,omitempty"`
	Added    []elemRef `json:"added,omitempty"`
	Removed  []elemRef `json:"removed,omitempty"`
	Modified []elemRef `json:"modified,omitempty"`
	Version  int64     `json:"version"`
	TS       int64     `json:"ts"`
	Baseline bool      `json:"baseline,omitempty"` // oldest retained snapshot — no prior to diff against
}

// slideHistory returns the per-element change log for one slide, newest first,
// derived by diffing consecutive retained snapshots and annotated with the
// attribution log. Editor-gated (d.auth) because it carries author identities.
func (d *deps) slideHistory(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "missing id", http.StatusBadRequest)
		return
	}
	versions, err := d.st.ListSlideHistoryVersions(id)
	if err != nil {
		httpErr(w, err)
		return
	}
	meta, err := d.st.ReadSlideHistoryMeta(id)
	if err != nil {
		httpErr(w, err)
		return
	}

	// Load the retained snapshots once (ascending). A missing snapshot is
	// skipped — the version simply won't appear.
	snaps := make(map[int64]model.Slide, len(versions))
	kept := versions[:0]
	for _, v := range versions {
		sl, ok, err := d.st.ReadSlideAtVersion(id, v)
		if err != nil {
			httpErr(w, err)
			return
		}
		if ok {
			snaps[v] = sl
			kept = append(kept, v)
		}
	}

	entries := make([]historyEntry, 0, len(kept))
	for i, v := range kept {
		cur := snaps[v]
		e := historyEntry{Version: v, Author: meta[v].Author, TS: meta[v].TS}
		if i == 0 {
			e.Baseline = true // oldest retained — nothing to diff against
		} else {
			e.Added, e.Removed, e.Modified = diffElements(snaps[kept[i-1]], cur)
		}
		entries = append(entries, e)
	}
	// Newest first for display.
	slices.SortFunc(entries, func(a, b historyEntry) int { return cmp.Compare(b.Version, a.Version) })
	writeJSON(w, entries)
}

// diffElements compares two slide snapshots by element id and reports which
// elements were added, removed, or modified (content/geometry/etc. differ).
func diffElements(base, cur model.Slide) (added, removed, modified []elemRef) {
	baseByID := indexElements(base.Elements)
	curByID := indexElements(cur.Elements)
	for id, ce := range curByID {
		be, ok := baseByID[id]
		if !ok {
			added = append(added, refOf(ce))
			continue
		}
		if !elementsEqual(be, ce) {
			modified = append(modified, refOf(ce))
		}
	}
	for id, be := range baseByID {
		if _, ok := curByID[id]; !ok {
			removed = append(removed, refOf(be))
		}
	}
	sortRefs(added)
	sortRefs(removed)
	sortRefs(modified)
	return added, removed, modified
}

func indexElements(els []model.Element) map[string]model.Element {
	m := make(map[string]model.Element, len(els))
	for _, e := range els {
		m[e.ID] = e
	}
	return m
}

// elementsEqual compares two elements by their JSON encoding. Struct field
// order is stable, so byte-equality is a sound "unchanged" test.
func elementsEqual(a, b model.Element) bool {
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(ab) == string(bb)
}

func refOf(e model.Element) elemRef {
	name := e.Name
	if name == "" {
		name = e.Type
	}
	return elemRef{ID: e.ID, Name: name, Type: e.Type}
}

func sortRefs(refs []elemRef) {
	slices.SortFunc(refs, func(a, b elemRef) int { return cmp.Compare(a.ID, b.ID) })
}
