package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/oktalz/slides/model"
)

// ConflictReport lists the element IDs (and slide-level field names) where
// both the client and the server changed the same thing relative to the base
// version. The merged write keeps the server-side value for these; the report
// lets the client surface "your edits to X were overridden" to the user.
type ConflictReport struct {
	// ElementIDs are top-level element IDs where both sides changed something.
	ElementIDs []string `json:"elementIds,omitempty"`
	// Fields are slide-level field names ("title", "notes", "background",
	// "transition", "hidden") where both sides changed.
	Fields []string `json:"fields,omitempty"`
	// SlideIDs is populated by MergeDeck when both sides changed the slide
	// list (e.g. one tab reordered, the other deleted).
	SlideIDs []string `json:"slideIds,omitempty"`
	// DeckFields is populated by MergeDeck for deck-level scalar conflicts
	// ("title", "author", "theme", ...).
	DeckFields []string `json:"deckFields,omitempty"`
}

// HasConflicts reports whether the merge dropped any client-side change.
func (c ConflictReport) HasConflicts() bool {
	return len(c.ElementIDs) > 0 || len(c.Fields) > 0 ||
		len(c.SlideIDs) > 0 || len(c.DeckFields) > 0
}

// MergeSlide writes incoming on top of the slide on disk by performing a
// three-way merge against baseVersion. Returns the merged slide as written
// (with its new Version) and a report of any client edits that were dropped
// because the server-side already had a conflicting change.
//
// baseVersion <= 0 falls back to unconditional write (same as WriteSlide). If
// the on-disk version equals baseVersion, no merge is needed: incoming is
// written as-is. When the base snapshot has been pruned, the merge degrades
// to a two-way merge (any element changed on both sides becomes a conflict).
func (s *Store) MergeSlide(incoming model.Slide, baseVersion int64) (model.Slide, ConflictReport, error) {
	var report ConflictReport
	if !validID(incoming.ID) {
		return incoming, report, fmt.Errorf("invalid id")
	}
	if err := model.ValidateNoNestedContainers(incoming.Elements); err != nil {
		return incoming, report, fmt.Errorf("invalid slide: %w", err)
	}
	if err := model.ValidateCharts(incoming.Elements); err != nil {
		return incoming, report, fmt.Errorf("invalid slide: %w", err)
	}

	s.globalMu.RLock()
	defer s.globalMu.RUnlock()
	m := s.lockFor(incoming.ID)
	m.Lock()
	defer m.Unlock()

	// No base provided → unconditional write (legacy clients, first-time saves).
	if baseVersion <= 0 {
		written, err := s.writeSlideLocked(incoming)
		return written, report, err
	}

	currentVersion := s.readSlideVersion(incoming.ID)

	// Fast path: nothing happened concurrently.
	if currentVersion == baseVersion {
		written, err := s.writeSlideLocked(incoming)
		return written, report, err
	}

	// Slow path: someone wrote between the client's read and write. Reload
	// current and (if available) base, then merge.
	current, err := s.readSlideUnlocked(incoming.ID)
	if err != nil {
		// If the slide has been deleted concurrently, return a clear conflict
		// rather than silently re-creating it. Caller can surface "this slide
		// no longer exists" to the user.
		if errors.Is(err, ErrNotFound) {
			return incoming, report, ErrSlideDeleted
		}
		return incoming, report, err
	}

	base, haveBase, err := s.ReadSlideAtVersion(incoming.ID, baseVersion)
	if err != nil {
		return incoming, report, err
	}

	merged, report := mergeSlideValues(incoming, current, base, haveBase)
	merged.ID = incoming.ID
	written, err := s.writeSlideLocked(merged)
	return written, report, err
}

// ErrSlideDeleted means the slide was deleted on the server while the client
// was editing it; merge can't restore it without explicit recreate intent.
var ErrSlideDeleted = errors.New("slide deleted concurrently")

// readSlideUnlocked is ReadSlide without taking the per-id lock. Caller must
// hold it (used by merge after we've already locked).
func (s *Store) readSlideUnlocked(id string) (model.Slide, error) {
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
	return sl, nil
}

// mergeSlideValues is the pure-function core of MergeSlide. Exposed for tests.
// haveBase=false signals the snapshot was pruned; we degrade to a two-way
// conflict-on-overlap merge.
func mergeSlideValues(incoming, current, base model.Slide, haveBase bool) (model.Slide, ConflictReport) {
	var report ConflictReport
	out := model.Slide{ID: current.ID}

	// --- Slide-level fields: three-way per field ---
	out.Title = mergeStringField("title", incoming.Title, current.Title, base.Title, haveBase, &report.Fields)
	out.Notes = mergeStringField("notes", incoming.Notes, current.Notes, base.Notes, haveBase, &report.Fields)
	out.Hidden = mergeBoolField("hidden", incoming.Hidden, current.Hidden, base.Hidden, haveBase, &report.Fields)
	out.Background = mergeBackgroundField(incoming.Background, current.Background, base.Background, haveBase, &report.Fields)
	out.Transition = mergeTransitionField(incoming.Transition, current.Transition, base.Transition, haveBase, &report.Fields)

	// --- Elements: three-way keyed by ID ---
	curByID := indexElements(current.Elements)
	inByID := indexElements(incoming.Elements)
	baseByID := indexElements(base.Elements)

	// Track which IDs we've already emitted so we don't double-add.
	emitted := make(map[string]struct{}, len(curByID)+len(inByID))
	merged := make([]model.Element, 0, len(inByID)+4)

	// First pass: walk incoming in order. This preserves the client's most
	// recent intent for elements they touched.
	for _, in := range incoming.Elements {
		eid := in.ID
		emitted[eid] = struct{}{}
		cur, inCur := curByID[eid]
		bs, inBase := baseByID[eid]

		switch {
		case !inCur && !inBase:
			// Pure addition by client.
			merged = append(merged, in)
		case !inCur && inBase:
			// Server deleted it; client either kept it as-is (drop) or edited
			// it (conflict — keep client's edit so they don't lose work, and
			// flag it so they know the server's delete was overruled).
			if !haveBase || elementsEqual(in, bs) {
				continue // client didn't edit, honor server delete
			}
			report.ElementIDs = append(report.ElementIDs, eid)
			merged = append(merged, in)
		case inCur && !inBase:
			// Both sides added an element with the same ID (or base is missing
			// and we're seeing the same ID on both sides). Treat as conflict
			// if they differ; otherwise just take it.
			if elementsEqual(in, cur) {
				merged = append(merged, cur)
			} else {
				report.ElementIDs = append(report.ElementIDs, eid)
				merged = append(merged, cur) // server wins for additions-with-conflict
			}
		case inCur && inBase:
			inChanged := !elementsEqual(in, bs)
			curChanged := !elementsEqual(cur, bs)
			switch {
			case !haveBase:
				if elementsEqual(in, cur) {
					merged = append(merged, cur)
				} else {
					report.ElementIDs = append(report.ElementIDs, eid)
					merged = append(merged, cur)
				}
			case !inChanged && !curChanged:
				merged = append(merged, cur)
			case inChanged && !curChanged:
				merged = append(merged, in)
			case !inChanged && curChanged:
				merged = append(merged, cur)
			default: // both changed
				report.ElementIDs = append(report.ElementIDs, eid)
				merged = append(merged, cur)
			}
		}
	}

	// Second pass: server-only elements (in current but not yet emitted).
	// These were either added by the server, or in base+current but missing
	// from incoming → client deleted them.
	for _, cur := range current.Elements {
		eid := cur.ID
		if _, done := emitted[eid]; done {
			continue
		}
		bs, inBase := baseByID[eid]
		if !inBase {
			// Server-only addition. Keep.
			merged = append(merged, cur)
			emitted[eid] = struct{}{}
			continue
		}
		// In base + current, missing from incoming → client deleted.
		if !haveBase || elementsEqual(cur, bs) {
			// Server didn't change it after base; honor client's delete.
			emitted[eid] = struct{}{}
			continue
		}
		// Server edited it after base, and client deleted it → conflict.
		// Keep the server's value so server-side work isn't lost.
		report.ElementIDs = append(report.ElementIDs, eid)
		merged = append(merged, cur)
		emitted[eid] = struct{}{}
	}

	out.Elements = merged
	return out, report
}

// indexElements returns a map id→element for lookup.
func indexElements(els []model.Element) map[string]model.Element {
	m := make(map[string]model.Element, len(els))
	for _, e := range els {
		m[e.ID] = e
	}
	return m
}

// elementsEqual deep-compares two elements via their JSON encoding. Cheap
// enough for slide-sized payloads (single slides are kilobytes, not MB) and
// avoids hand-writing field-by-field equality for every Element variant.
func elementsEqual(a, b model.Element) bool {
	ab, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bb, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return bytes.Equal(ab, bb)
}

// mergeStringField is the three-way merge for a string field. Records the
// field name in the report when both sides changed it relative to base.
func mergeStringField(name, in, cur, base string, haveBase bool, conflicts *[]string) string {
	if in == cur {
		return cur
	}
	if !haveBase {
		*conflicts = append(*conflicts, name)
		return cur
	}
	inChanged := in != base
	curChanged := cur != base
	switch {
	case inChanged && !curChanged:
		return in
	case !inChanged && curChanged:
		return cur
	case inChanged && curChanged:
		*conflicts = append(*conflicts, name)
		return cur
	}
	return cur
}

func mergeBoolField(name string, in, cur, base, haveBase bool, conflicts *[]string) bool {
	if in == cur {
		return cur
	}
	// Without a base we can't tell which side changed; keep server's value
	// and flag the field as conflicting.
	if !haveBase {
		*conflicts = append(*conflicts, name)
		return cur
	}
	inChanged := in != base
	curChanged := cur != base
	switch {
	case inChanged && !curChanged:
		return in
	case !inChanged && curChanged:
		return cur
	case inChanged && curChanged:
		*conflicts = append(*conflicts, name)
		return cur
	}
	return cur
}

// mergeBackgroundField merges *Background pointers via JSON equality.
func mergeBackgroundField(in, cur, base *model.Background, haveBase bool, conflicts *[]string) *model.Background {
	if jsonEqualPtr(in, cur) {
		return cur
	}
	if !haveBase {
		*conflicts = append(*conflicts, "background")
		return cur
	}
	inChanged := !jsonEqualPtr(in, base)
	curChanged := !jsonEqualPtr(cur, base)
	switch {
	case inChanged && !curChanged:
		return in
	case !inChanged && curChanged:
		return cur
	case inChanged && curChanged:
		*conflicts = append(*conflicts, "background")
		return cur
	}
	return cur
}

func mergeTransitionField(in, cur, base *model.Transition, haveBase bool, conflicts *[]string) *model.Transition {
	if jsonEqualPtr(in, cur) {
		return cur
	}
	if !haveBase {
		*conflicts = append(*conflicts, "transition")
		return cur
	}
	inChanged := !jsonEqualPtr(in, base)
	curChanged := !jsonEqualPtr(cur, base)
	switch {
	case inChanged && !curChanged:
		return in
	case !inChanged && curChanged:
		return cur
	case inChanged && curChanged:
		*conflicts = append(*conflicts, "transition")
		return cur
	}
	return cur
}

// MergeDeck performs the three-way merge for the deck manifest. Slide-list
// changes are merged by membership (added/removed) and reordering; deck-level
// scalar fields are merged per-field. baseVersion <= 0 falls back to an
// unconditional write.
func (s *Store) MergeDeck(incoming model.Deck, baseVersion int64) (model.Deck, ConflictReport, error) {
	var report ConflictReport
	s.globalMu.RLock()
	defer s.globalMu.RUnlock()
	m := s.lockFor("@deck")
	m.Lock()
	defer m.Unlock()

	if baseVersion <= 0 {
		written, err := s.writeDeckLocked(incoming)
		return written, report, err
	}

	currentVersion := s.readDeckVersion()
	if currentVersion == baseVersion {
		written, err := s.writeDeckLocked(incoming)
		return written, report, err
	}

	current, err := s.readDeckUnlocked()
	if err != nil {
		return incoming, report, err
	}
	base, haveBase, err := s.ReadDeckAtVersion(baseVersion)
	if err != nil {
		return incoming, report, err
	}

	merged, report := mergeDeckValues(incoming, current, base, haveBase)
	written, err := s.writeDeckLocked(merged)
	return written, report, err
}

// readDeckUnlocked is ReadDeck without taking @deck lock. Caller must hold it.
func (s *Store) readDeckUnlocked() (model.Deck, error) {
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

// mergeDeckValues is the pure-function core of MergeDeck. Exposed for tests.
func mergeDeckValues(incoming, current, base model.Deck, haveBase bool) (model.Deck, ConflictReport) {
	var report ConflictReport
	out := model.Deck{}

	// --- Scalar fields ---
	out.Title = mergeStringField("title", incoming.Title, current.Title, base.Title, haveBase, &report.DeckFields)
	out.Author = mergeStringField("author", incoming.Author, current.Author, base.Author, haveBase, &report.DeckFields)
	out.ShowSlideNumbers = mergeBoolField("showSlideNumbers",
		incoming.ShowSlideNumbers, current.ShowSlideNumbers, base.ShowSlideNumbers,
		haveBase, &report.DeckFields)

	// Canvas, Theme, Transition: treat as opaque structs via JSON equality.
	out.Canvas = mergeJSONField("canvas", incoming.Canvas, current.Canvas, base.Canvas, haveBase, &report.DeckFields)
	out.Theme = mergeJSONField("theme", incoming.Theme, current.Theme, base.Theme, haveBase, &report.DeckFields)
	out.Transition = mergeTransitionField(incoming.Transition, current.Transition, base.Transition,
		haveBase, &report.DeckFields)

	// --- Slides list: membership + order ---
	merged, slideConflict := mergeSlidesList(incoming.Slides, current.Slides, base.Slides, haveBase)
	out.Slides = merged
	if slideConflict {
		report.DeckFields = append(report.DeckFields, "slides")
	}

	return out, report
}

// mergeSlidesList merges the deck's ordered slide-id list. Returns the merged
// list and whether the order itself was conflicted (both sides reordered
// independently).
func mergeSlidesList(incoming, current, base []string, haveBase bool) ([]string, bool) {
	inSet := setOf(incoming)
	curSet := setOf(current)
	baseSet := setOf(base)

	// Membership: the kept set = everything in incoming or current, minus
	// anything explicitly deleted by either side relative to base.
	clientDeleted := make(map[string]bool)
	serverDeleted := make(map[string]bool)
	if haveBase {
		for id := range baseSet {
			if !inSet[id] && curSet[id] {
				clientDeleted[id] = true
			}
			if !curSet[id] && inSet[id] {
				serverDeleted[id] = true
			}
			if !inSet[id] && !curSet[id] {
				// Both sides agree it's gone; no entry needed.
			}
		}
	}

	keep := make(map[string]bool)
	for id := range inSet {
		if !serverDeleted[id] {
			keep[id] = true
		}
	}
	for id := range curSet {
		if !clientDeleted[id] {
			keep[id] = true
		}
	}

	// Order: filter each input to the kept set, then decide which order to use.
	inOrdered := filterOrder(incoming, keep)
	curOrdered := filterOrder(current, keep)

	if !haveBase {
		// Two-way: prefer incoming order; append current-only ids in current's
		// order. Flag a conflict if both have the same set of ids but in a
		// different order.
		merged, _ := unionOrder(inOrdered, curOrdered)
		conflict := stringSetEqual(inSet, curSet) && !stringSliceEqual(inOrdered, curOrdered)
		return merged, conflict
	}

	baseOrdered := filterOrder(base, keep)
	curReordered := !stringSliceEqual(curOrdered, baseOrdered)
	inReordered := !stringSliceEqual(inOrdered, baseOrdered)

	switch {
	case !curReordered && !inReordered:
		// Neither side reordered relative to base; produce an order that
		// honors both sets of additions.
		merged, _ := unionOrder(inOrdered, curOrdered)
		return merged, false
	case !curReordered && inReordered:
		// Only client reordered; trust it. Append server-only additions
		// (those not in incoming) at the end in current's order.
		merged, _ := unionOrder(inOrdered, curOrdered)
		return merged, false
	case curReordered && !inReordered:
		// Only server reordered.
		merged, _ := unionOrder(curOrdered, inOrdered)
		return merged, false
	default:
		// Both reordered → take server, flag conflict.
		merged, _ := unionOrder(curOrdered, inOrdered)
		return merged, true
	}
}

func setOf(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

func filterOrder(in []string, keep map[string]bool) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, x := range in {
		if !keep[x] || seen[x] {
			continue
		}
		seen[x] = true
		out = append(out, x)
	}
	return out
}

// unionOrder returns primary's order, then any items in secondary that don't
// appear in primary, in secondary's order. Returns whether secondary
// contributed any tail items.
func unionOrder(primary, secondary []string) ([]string, bool) {
	out := make([]string, 0, len(primary)+len(secondary))
	out = append(out, primary...)
	in := setOf(primary)
	tail := false
	for _, x := range secondary {
		if !in[x] {
			out = append(out, x)
			in[x] = true
			tail = true
		}
	}
	return out, tail
}

func stringSliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func stringSetEqual(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// mergeJSONField merges a struct field via JSON equality. Records the field
// name in the conflict report when both sides changed it.
func mergeJSONField[T any](name string, in, cur, base T, haveBase bool, conflicts *[]string) T {
	if jsonEqual(in, cur) {
		return cur
	}
	if !haveBase {
		*conflicts = append(*conflicts, name)
		return cur
	}
	inChanged := !jsonEqual(in, base)
	curChanged := !jsonEqual(cur, base)
	switch {
	case inChanged && !curChanged:
		return in
	case !inChanged && curChanged:
		return cur
	case inChanged && curChanged:
		*conflicts = append(*conflicts, name)
		return cur
	}
	return cur
}

func jsonEqual[T any](a, b T) bool {
	ab, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bb, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return bytes.Equal(ab, bb)
}

// jsonEqualPtr reports whether two pointer-to-struct values are deep-equal,
// treating nil and zero-value as distinct. Both nil → equal.
func jsonEqualPtr[T any](a, b *T) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	ab, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bb, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return bytes.Equal(ab, bb)
}
