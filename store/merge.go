package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/oktalz/gopherence/model"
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
		return incoming, report, errors.New("invalid id")
	}
	if err := model.ValidateSlide(incoming); err != nil {
		return incoming, report, fmt.Errorf("invalid slide: %w", err)
	}

	s.globalMu.RLock()
	defer s.globalMu.RUnlock()
	m := s.lockFor(incoming.ID)
	m.Lock()
	defer m.Unlock()

	// No base → unconditional write.
	if baseVersion <= 0 {
		written, err := s.writeSlideLocked(incoming)
		return written, report, err
	}

	currentVersion := s.readSlideVersion(incoming.ID)

	// Fast path: no concurrent change.
	if currentVersion == baseVersion {
		written, err := s.writeSlideLocked(incoming)
		return written, report, err
	}

	// Slow path: concurrent write detected, reload and merge.
	current, err := s.readSlideUnlocked(incoming.ID)
	if err != nil {
		// Don't silently recreate a concurrently-deleted slide.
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
// hold it (used by merge after we've already locked). Bypasses the slide
// cache: callers are always inside a writer flow (read-modify-write under
// the per-id lock, or a bulk op under globalMu exclusive) and want the
// canonical on-disk bytes, not whatever the cache happens to hold.
func (s *Store) readSlideUnlocked(id string) (model.Slide, error) {
	return s.readSlideFromDisk(id)
}

// mergeSlideValues is the pure-function core of MergeSlide. Exposed for tests.
// haveBase=false signals the snapshot was pruned; we degrade to a two-way
// conflict-on-overlap merge.
//
//revive:disable-next-line:function-length
func mergeSlideValues(incoming, current, base model.Slide, haveBase bool) (model.Slide, ConflictReport) {
	var report ConflictReport
	out := model.Slide{ID: current.ID}

	// Slide-level fields: three-way per field.
	out.Title = mergeStringField("title", incoming.Title, current.Title, base.Title, haveBase, &report.Fields)
	out.Notes = mergeStringField("notes", incoming.Notes, current.Notes, base.Notes, haveBase, &report.Fields)
	out.Hidden = mergeBoolField("hidden", incoming.Hidden, current.Hidden, base.Hidden, haveBase, &report.Fields)
	out.HideInPrint = mergeBoolField("hideInPrint", incoming.HideInPrint, current.HideInPrint, base.HideInPrint, haveBase, &report.Fields)
	out.HideInView = mergeBoolField("hideInView", incoming.HideInView, current.HideInView, base.HideInView, haveBase, &report.Fields)
	out.OnlyIf = mergeStringField("onlyIf", incoming.OnlyIf, current.OnlyIf, base.OnlyIf, haveBase, &report.Fields)
	out.LoopActions = mergeBoolField("loopActions", incoming.LoopActions, current.LoopActions, base.LoopActions, haveBase, &report.Fields)
	out.Background = mergeBackgroundField(incoming.Background, current.Background, base.Background, haveBase, &report.Fields)
	out.Transition = mergeTransitionField(incoming.Transition, current.Transition, base.Transition, haveBase, &report.Fields)

	// Elements: three-way keyed by ID.
	curByID := indexElements(current.Elements)
	inByID := indexElements(incoming.Elements)
	baseByID := indexElements(base.Elements)

	// Avoid double-adding by tracking emitted IDs.
	emitted := make(map[string]struct{}, len(curByID)+len(inByID))
	merged := make([]model.Element, 0, len(inByID)+4)

	// First pass: incoming order preserves client's intent.
	for _, in := range incoming.Elements {
		eid := in.ID
		emitted[eid] = struct{}{}
		cur, inCur := curByID[eid]
		bs, inBase := baseByID[eid]

		switch {
		case !inCur && !inBase:
			// Client-only addition.
			merged = append(merged, in)
		case !inCur && inBase:
			// Server deleted; keep client's edit if any, else honor delete.
			if !haveBase || elementsEqual(in, bs) {
				continue
			}
			report.ElementIDs = append(report.ElementIDs, eid)
			merged = append(merged, in)
		case inCur && !inBase:
			// Both added same ID: server wins on conflict.
			if elementsEqual(in, cur) {
				merged = append(merged, cur)
			} else {
				report.ElementIDs = append(report.ElementIDs, eid)
				merged = append(merged, cur)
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
			default:
				// Both changed: server wins.
				report.ElementIDs = append(report.ElementIDs, eid)
				merged = append(merged, cur)
			}
		}
	}

	// Second pass: server-only or client-deleted elements.
	for _, cur := range current.Elements {
		eid := cur.ID
		if _, done := emitted[eid]; done {
			continue
		}
		bs, inBase := baseByID[eid]
		if !inBase {
			// Server-only addition.
			merged = append(merged, cur)
			emitted[eid] = struct{}{}
			continue
		}
		// Client deleted; honor unless server also changed it.
		if !haveBase || elementsEqual(cur, bs) {
			emitted[eid] = struct{}{}
			continue
		}
		// Client delete + server edit: keep server.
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
	// No base: can't attribute change, treat as conflict.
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

// readDeckUnlocked is the deck read used while the @deck lock is already
// held. ReadDeck itself never takes @deck (only the leaf deckCacheMu), so
// delegating is deadlock-free and shares the parsed-deck cache.
func (s *Store) readDeckUnlocked() (model.Deck, error) {
	return s.ReadDeck()
}

// mergeDeckValues is the pure-function core of MergeDeck. Exposed for tests.
func mergeDeckValues(incoming, current, base model.Deck, haveBase bool) (model.Deck, ConflictReport) {
	var report ConflictReport
	out := model.Deck{}

	// Scalar fields.
	out.Title = mergeStringField("title", incoming.Title, current.Title, base.Title, haveBase, &report.DeckFields)
	out.Author = mergeStringField("author", incoming.Author, current.Author, base.Author, haveBase, &report.DeckFields)
	out.ShowSlideNumbers = mergeBoolField("showSlideNumbers",
		incoming.ShowSlideNumbers, current.ShowSlideNumbers, base.ShowSlideNumbers,
		haveBase, &report.DeckFields)

	// Opaque structs compared by JSON equality.
	out.Canvas = mergeJSONField("canvas", incoming.Canvas, current.Canvas, base.Canvas, haveBase, &report.DeckFields)
	out.Vars = mergeJSONField("vars", incoming.Vars, current.Vars, base.Vars, haveBase, &report.DeckFields)
	out.Theme = mergeJSONField("theme", incoming.Theme, current.Theme, base.Theme, haveBase, &report.DeckFields)
	out.Transition = mergeTransitionField(incoming.Transition, current.Transition, base.Transition,
		haveBase, &report.DeckFields)

	// Slides list: membership + order.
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

	// Kept = union of incoming/current minus either-side deletes vs base.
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
			// In neither: both agree it's gone.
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

	// Filter each side to the kept set before deciding order.
	inOrdered := filterOrder(incoming, keep)
	curOrdered := filterOrder(current, keep)

	if !haveBase {
		// Two-way: prefer incoming; conflict if same set, different order.
		merged, _ := unionOrder(inOrdered, curOrdered)
		conflict := stringSetEqual(inSet, curSet) && !stringSliceEqual(inOrdered, curOrdered)
		return merged, conflict
	}

	baseOrdered := filterOrder(base, keep)
	curReordered := !stringSliceEqual(curOrdered, baseOrdered)
	inReordered := !stringSliceEqual(inOrdered, baseOrdered)

	switch {
	case !curReordered && !inReordered:
		// Neither reordered; merge additions.
		merged, _ := unionOrder(inOrdered, curOrdered)
		return merged, false
	case !curReordered && inReordered:
		// Only client reordered; trust client.
		merged, _ := unionOrder(inOrdered, curOrdered)
		return merged, false
	case curReordered && !inReordered:
		// Only server reordered.
		merged, _ := unionOrder(curOrdered, inOrdered)
		return merged, false
	default:
		// Both reordered: server wins, flag conflict.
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
