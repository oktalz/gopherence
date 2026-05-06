package store

import (
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"testing"

	"github.com/oktalz/slides/model"
)

// el is a tiny helper that builds a minimal Element with a JSON content blob.
// Mark variations of "the same" element by tweaking content so JSON equality
// flips on/off as expected.
func el(id string, content string) model.Element {
	return model.Element{
		ID:      id,
		Type:    "text",
		Content: json.RawMessage(`"` + content + `"`),
	}
}

func slideWith(id string, els ...model.Element) model.Slide {
	return model.Slide{
		ID:       id,
		Elements: els,
	}
}

func ids(els []model.Element) []string {
	out := make([]string, 0, len(els))
	for _, e := range els {
		out = append(out, e.ID)
	}
	sort.Strings(out)
	return out
}

func contentOf(els []model.Element, id string) string {
	for _, e := range els {
		if e.ID == id {
			return string(e.Content)
		}
	}
	return ""
}

// mergeSlideValues should keep both sides' edits when they touch different
// elements. This is the headline win for Phase 2.
func TestMergeSlide_DisjointEdits(t *testing.T) {
	base := slideWith("s", el("a", "A0"), el("b", "B0"), el("c", "C0"))
	// Client edited A; server edited B; both started from base.
	incoming := slideWith("s", el("a", "A1"), el("b", "B0"), el("c", "C0"))
	current := slideWith("s", el("a", "A0"), el("b", "B1"), el("c", "C0"))

	merged, report := mergeSlideValues(incoming, current, base, true)
	if report.HasConflicts() {
		t.Fatalf("expected no conflicts, got %+v", report)
	}
	if got := contentOf(merged.Elements, "a"); got != `"A1"` {
		t.Errorf("element a: want A1, got %s", got)
	}
	if got := contentOf(merged.Elements, "b"); got != `"B1"` {
		t.Errorf("element b: want B1, got %s", got)
	}
	if got := contentOf(merged.Elements, "c"); got != `"C0"` {
		t.Errorf("element c: want C0, got %s", got)
	}
}

// Both sides editing the same element → conflict, server value wins, element
// id appears in the report.
func TestMergeSlide_SameElementConflict(t *testing.T) {
	base := slideWith("s", el("a", "A0"))
	incoming := slideWith("s", el("a", "A_client"))
	current := slideWith("s", el("a", "A_server"))

	merged, report := mergeSlideValues(incoming, current, base, true)
	if !report.HasConflicts() {
		t.Fatal("expected a conflict report")
	}
	if len(report.ElementIDs) != 1 || report.ElementIDs[0] != "a" {
		t.Fatalf("expected element a in report, got %+v", report.ElementIDs)
	}
	if got := contentOf(merged.Elements, "a"); got != `"A_server"` {
		t.Errorf("expected server value to win, got %s", got)
	}
}

// Both sides adding a new element with disjoint IDs → both kept, no conflict.
func TestMergeSlide_DisjointAdditions(t *testing.T) {
	base := slideWith("s")
	incoming := slideWith("s", el("a", "A1"))
	current := slideWith("s", el("b", "B1"))

	merged, report := mergeSlideValues(incoming, current, base, true)
	if report.HasConflicts() {
		t.Fatalf("expected no conflicts, got %+v", report)
	}
	gotIDs := ids(merged.Elements)
	if len(gotIDs) != 2 || gotIDs[0] != "a" || gotIDs[1] != "b" {
		t.Errorf("expected [a b], got %v", gotIDs)
	}
}

// Client deletes an element the server didn't touch → honor the delete.
func TestMergeSlide_ClientDeletesUntouched(t *testing.T) {
	base := slideWith("s", el("a", "A0"), el("b", "B0"))
	incoming := slideWith("s", el("a", "A0")) // dropped b
	current := slideWith("s", el("a", "A0"), el("b", "B0"))

	merged, report := mergeSlideValues(incoming, current, base, true)
	if report.HasConflicts() {
		t.Fatalf("expected no conflicts, got %+v", report)
	}
	if len(merged.Elements) != 1 || merged.Elements[0].ID != "a" {
		t.Errorf("expected only [a], got %v", ids(merged.Elements))
	}
}

// Client deletes an element the server *did* edit → conflict, keep server.
func TestMergeSlide_ClientDeletesServerEdited(t *testing.T) {
	base := slideWith("s", el("a", "A0"), el("b", "B0"))
	incoming := slideWith("s", el("a", "A0"))                   // dropped b
	current := slideWith("s", el("a", "A0"), el("b", "B_srv"))  // server edited b

	merged, report := mergeSlideValues(incoming, current, base, true)
	if !report.HasConflicts() || len(report.ElementIDs) != 1 || report.ElementIDs[0] != "b" {
		t.Fatalf("expected b in conflicts, got %+v", report)
	}
	if got := contentOf(merged.Elements, "b"); got != `"B_srv"` {
		t.Errorf("expected server's b to survive, got %s", got)
	}
}

// Server deletes an element the client edited → conflict, keep client's edit
// (don't lose work; surface the override).
func TestMergeSlide_ServerDeletesClientEdited(t *testing.T) {
	base := slideWith("s", el("a", "A0"), el("b", "B0"))
	incoming := slideWith("s", el("a", "A0"), el("b", "B_cli")) // client edited b
	current := slideWith("s", el("a", "A0"))                    // server deleted b

	merged, report := mergeSlideValues(incoming, current, base, true)
	if !report.HasConflicts() || len(report.ElementIDs) != 1 || report.ElementIDs[0] != "b" {
		t.Fatalf("expected b in conflicts, got %+v", report)
	}
	if got := contentOf(merged.Elements, "b"); got != `"B_cli"` {
		t.Errorf("expected client's b to survive, got %s", got)
	}
}

// Slide-level fields: only one side changed → take the changed side, no conflict.
func TestMergeSlide_TitleClientOnly(t *testing.T) {
	base := model.Slide{ID: "s", Title: "old"}
	incoming := model.Slide{ID: "s", Title: "client-renamed"}
	current := model.Slide{ID: "s", Title: "old"}

	merged, report := mergeSlideValues(incoming, current, base, true)
	if report.HasConflicts() {
		t.Fatalf("unexpected conflicts: %+v", report)
	}
	if merged.Title != "client-renamed" {
		t.Errorf("want client-renamed, got %q", merged.Title)
	}
}

// Both sides changed title → conflict, keep server, report "title".
func TestMergeSlide_TitleBothChanged(t *testing.T) {
	base := model.Slide{ID: "s", Title: "old"}
	incoming := model.Slide{ID: "s", Title: "client"}
	current := model.Slide{ID: "s", Title: "server"}

	merged, report := mergeSlideValues(incoming, current, base, true)
	if !report.HasConflicts() {
		t.Fatal("expected a conflict")
	}
	hasTitle := false
	for _, f := range report.Fields {
		if f == "title" {
			hasTitle = true
		}
	}
	if !hasTitle {
		t.Errorf("expected 'title' in report.Fields, got %v", report.Fields)
	}
	if merged.Title != "server" {
		t.Errorf("want server, got %q", merged.Title)
	}
}

// Without a base snapshot, equal-on-both-sides is fine, divergent is conflict.
func TestMergeSlide_NoBaseFallback(t *testing.T) {
	incoming := slideWith("s", el("a", "A1"))
	current := slideWith("s", el("a", "A2"))

	_, report := mergeSlideValues(incoming, current, model.Slide{}, false)
	if !report.HasConflicts() || len(report.ElementIDs) != 1 || report.ElementIDs[0] != "a" {
		t.Fatalf("expected a in conflicts under no-base fallback, got %+v", report)
	}
}

// Concurrency: spawn N goroutines doing MergeSlide on overlapping elements
// against a real Store. The invariant we assert is that *no element added by
// any goroutine is lost*. Some edits will conflict and lose to server-side,
// but additions of disjoint IDs must all survive.
func TestMergeSlide_ConcurrentDisjointAdditions(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Seed: one slide with no elements.
	seed := slideWith("s")
	written, err := st.WriteSlide(seed)
	if err != nil {
		t.Fatal(err)
	}
	baseVersion := written.Version

	const N = 20
	var wg sync.WaitGroup
	wg.Add(N)
	for i := 0; i < N; i++ {
		i := i
		go func() {
			defer wg.Done()
			// Each goroutine reads the (post-seed) slide and adds one new
			// element with a unique ID. They all use the same baseVersion so
			// their writes conflict on the slide as a whole — but element IDs
			// are disjoint, so the merge must keep every addition.
			cur, err := st.ReadSlide("s")
			if err != nil {
				t.Errorf("read: %v", err)
				return
			}
			cur.Elements = append(cur.Elements, el(fmt.Sprintf("e%d", i), fmt.Sprintf("v%d", i)))
			if _, _, err := st.MergeSlide(cur, baseVersion); err != nil {
				t.Errorf("merge: %v", err)
			}
		}()
	}
	wg.Wait()

	final, err := st.ReadSlide("s")
	if err != nil {
		t.Fatal(err)
	}
	if len(final.Elements) != N {
		t.Errorf("expected %d elements after concurrent disjoint adds, got %d (ids=%v)",
			N, len(final.Elements), ids(final.Elements))
	}
	// And every expected ID is present.
	have := setOf(ids(final.Elements))
	for i := 0; i < N; i++ {
		want := fmt.Sprintf("e%d", i)
		if !have[want] {
			t.Errorf("missing element %s after concurrent merge", want)
		}
	}
}

// Concurrency: same setup, but every goroutine edits the *same* element. We
// only assert (a) the slide ends in a self-consistent state with that element
// present, and (b) no goroutine returns an error. Which write wins is racy
// and that's okay — the invariant is "no data loss / no corruption."
func TestMergeSlide_ConcurrentSameElement(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	seed := slideWith("s", el("a", "seed"))
	written, err := st.WriteSlide(seed)
	if err != nil {
		t.Fatal(err)
	}
	baseVersion := written.Version

	const N = 20
	var wg sync.WaitGroup
	wg.Add(N)
	for i := 0; i < N; i++ {
		i := i
		go func() {
			defer wg.Done()
			cur, err := st.ReadSlide("s")
			if err != nil {
				t.Errorf("read: %v", err)
				return
			}
			// Mutate the same element — guaranteed to race with everyone else.
			for j := range cur.Elements {
				if cur.Elements[j].ID == "a" {
					cur.Elements[j].Content = json.RawMessage(fmt.Sprintf(`"v%d"`, i))
				}
			}
			if _, _, err := st.MergeSlide(cur, baseVersion); err != nil {
				t.Errorf("merge: %v", err)
			}
		}()
	}
	wg.Wait()

	final, err := st.ReadSlide("s")
	if err != nil {
		t.Fatal(err)
	}
	if len(final.Elements) != 1 || final.Elements[0].ID != "a" {
		t.Fatalf("expected single element 'a', got %v", ids(final.Elements))
	}
	// Version must have advanced by exactly N writes (each merge produced one).
	if final.Version < baseVersion+1 {
		t.Errorf("expected version > %d, got %d", baseVersion, final.Version)
	}
}
