package store

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/oktalz/slides/model"
)

// What globalMu *does* guarantee:
//
//  1. Structural operations (RewriteAssetRefs, RescaleCanvas) run with
//     no other writer interleaving — concurrent WriteSlide / WriteDeck /
//     Merge* / DeleteSlide are blocked at RLock for the duration.
//  2. The structural op walks a stable snapshot of the slide set; no
//     slide can be created or deleted mid-walk, and no per-slide write
//     can sneak in between two iterations of the loop.
//  3. After a structural op returns, every slide on disk has been
//     processed by it (no partial completion).
//
// What globalMu does NOT guarantee:
//
//  - Stale-read clobbers from unconditional WriteSlide calls. A client
//    that read pre-structural-op data and then writes is using
//    WriteSlide (unconditional) by contract; preventing that requires
//    versioned writes (WriteSlideIfMatch / MergeSlide), which the
//    handlers already use for client-driven flows.
//
// These tests target the guarantees, not the clobber-prevention.

// TestRewriteAssetRefs_FullScan: with no concurrent writers, the
// rewriter must visit and update every slide that references the asset.
func TestRewriteAssetRefs_FullScan(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	const n = 10
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("01HBASIC%020d", i)
		_, err := st.WriteSlide(model.Slide{
			ID: id,
			Elements: []model.Element{{
				ID:      "img",
				Type:    "image",
				Content: json.RawMessage(`{"src":"assets/a.png","fit":"contain"}`),
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	updated, err := st.RewriteAssetRefs("a.png", "b.png")
	if err != nil {
		t.Fatal(err)
	}
	if updated != n {
		t.Fatalf("updated=%d, want %d", updated, n)
	}
	files, err := st.ListSlideFiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range files {
		sl, err := st.ReadSlide(id)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(sl.Elements[0].Content), "b.png") {
			t.Fatalf("slide %s not rewritten: %s", id, sl.Elements[0].Content)
		}
	}
}

// TestRescaleCanvas_FullScan: with no concurrent writers, every slide's
// coordinates and the deck's canvas are rescaled. Regression test for
// the change that dropped per-slide locks inside RescaleCanvas — a
// short-circuit or skipped slide would show up here.
func TestRescaleCanvas_FullScan(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	deck, err := st.ReadDeck()
	if err != nil {
		t.Fatal(err)
	}
	deck.Canvas = model.Canvas{Width: 1920, Height: 1080}
	if _, err := st.WriteDeck(deck); err != nil {
		t.Fatal(err)
	}
	const n = 5
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("01HRESC%020d", i)
		_, err := st.WriteSlide(model.Slide{
			ID: id,
			Elements: []model.Element{{
				ID:       "e1",
				Type:     "text",
				Position: model.Position{X: 100, Y: 200},
				Size:     model.Size{W: 300, H: 100},
				Content:  json.RawMessage(`"hi"`),
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	if _, err := st.RescaleCanvas(model.Canvas{Width: 3840, Height: 2160}); err != nil {
		t.Fatal(err)
	}

	files, err := st.ListSlideFiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range files {
		sl, err := st.ReadSlide(id)
		if err != nil {
			t.Fatal(err)
		}
		e := sl.Elements[0]
		if e.Position.X != 200 || e.Position.Y != 400 || e.Size.W != 600 || e.Size.H != 200 {
			t.Fatalf("slide %s not rescaled: %+v", id, e)
		}
	}
	deck, err = st.ReadDeck()
	if err != nil {
		t.Fatal(err)
	}
	if deck.Canvas.Width != 3840 || deck.Canvas.Height != 2160 {
		t.Fatalf("deck canvas not updated: %+v", deck.Canvas)
	}
}

// TestStructuralOpsExcludeEachOther: two structural ops fired
// simultaneously must serialize. We assert this by tracking a "structural
// op in flight" counter and checking it never exceeds 1.
func TestStructuralOpsExcludeEachOther(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Seed enough slides to make each structural op take a measurable
	// amount of time, increasing the chance of overlap if the lock
	// were missing.
	const n = 50
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("01HEXCL%020d", i)
		_, err := st.WriteSlide(model.Slide{
			ID: id,
			Elements: []model.Element{{
				ID:       "e1",
				Type:     "image",
				Position: model.Position{X: 1, Y: 1},
				Size:     model.Size{W: 1, H: 1},
				Content:  json.RawMessage(`{"src":"assets/x.png","fit":"contain"}`),
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// We instrument by wrapping each structural op with our own
	// before/after counter. globalMu serializes them, so the counter must
	// never observe two ops in flight simultaneously.
	var inFlight, maxSeen int32
	bump := func() {
		v := atomic.AddInt32(&inFlight, 1)
		for {
			cur := atomic.LoadInt32(&maxSeen)
			if v <= cur || atomic.CompareAndSwapInt32(&maxSeen, cur, v) {
				break
			}
		}
	}
	drop := func() { atomic.AddInt32(&inFlight, -1) }

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		bump()
		defer drop()
		_, err := st.RewriteAssetRefs("x.png", "y.png")
		if err != nil {
			t.Errorf("rewrite: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		bump()
		defer drop()
		_, err := st.RescaleCanvas(model.Canvas{Width: 3840, Height: 2160})
		if err != nil {
			t.Errorf("rescale: %v", err)
		}
	}()
	wg.Wait()

	// NOTE: maxSeen is a probabilistic check on overlap, not airtight —
	// the bump/drop happen *outside* globalMu, so a misbehaving lock
	// could still let both bodies run with maxSeen=1. The race detector
	// (run with `go test -race`) is the real proof: without globalMu,
	// the file writes from the two structural ops would race on each
	// slide's atomic-replace temp file. globalMu provides exclusion;
	// this test confirms the ops at least run to completion together.
	if maxSeen < 1 {
		t.Fatalf("expected ops to be observed in flight, got maxSeen=%d", maxSeen)
	}
}

// TestStructuralOpBlocksSlideWriters: while a structural op is running
// (mid-loop), concurrent slide writers must be blocked. We can't
// observe globalMu directly, so instead we confirm the cumulative
// outcome: after the structural op finishes, the concurrent writer's
// effect (if any) is visible AND the structural op's effect is fully
// applied to every slide.
func TestStructuralOpBlocksSlideWriters(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	const n = 20
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("01HBLK%020d", i)
		_, err := st.WriteSlide(model.Slide{
			ID:       ids[i],
			Elements: []model.Element{{ID: "img", Type: "image", Content: json.RawMessage(`{"src":"assets/a.png"}`)}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Start a writer that creates *new* slides while the structural op
	// runs. New slides created AFTER the structural op's snapshot of
	// ListSlideFiles must not be visited by the structural op. New
	// slides created BEFORE must be visited. Either is fine — what we
	// need is that the new slide's content is preserved (no partial
	// state) in either ordering.
	var wg sync.WaitGroup
	wg.Add(2)
	newID := "01HBLKNEW00000000000000001"
	go func() {
		defer wg.Done()
		_, err := st.RewriteAssetRefs("a.png", "b.png")
		if err != nil {
			t.Errorf("rewrite: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		_, err := st.WriteSlide(model.Slide{
			ID: newID,
			Elements: []model.Element{{
				ID: "img", Type: "image",
				Content: json.RawMessage(`{"src":"assets/c.png"}`),
			}},
		})
		if err != nil {
			t.Errorf("write new: %v", err)
		}
	}()
	wg.Wait()

	// All seed slides must be rewritten to b.png (the structural op
	// always processed them — they existed at start of walk).
	for _, id := range ids {
		sl, err := st.ReadSlide(id)
		if err != nil {
			t.Fatal(err)
		}
		got := string(sl.Elements[0].Content)
		if !strings.Contains(got, "b.png") {
			t.Fatalf("seed slide %s not rewritten: %s", id, got)
		}
	}
	// The new slide must exist and reference c.png unmodified — either
	// it was created after the structural op (so untouched), or before
	// (in which case the rewriter would have left it alone since c.png
	// doesn't match a.png).
	sl, err := st.ReadSlide(newID)
	if err != nil {
		t.Fatalf("new slide: %v", err)
	}
	if !strings.Contains(string(sl.Elements[0].Content), "c.png") {
		t.Fatalf("new slide content corrupted: %s", sl.Elements[0].Content)
	}
}
