package store

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/oktalz/gopherence/model"
)

// BenchmarkReadSlide_CacheHit measures ReadSlide after the cache is
// primed: every iteration should be a hit and the disk path should be
// untouched. This is the /print fan-out's steady state.
func BenchmarkReadSlide_CacheHit(b *testing.B) {
	st, err := Open(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	id := "01HBENCHXX" + "00000000000000007A"
	sl := benchSlideFixture(id)
	if _, err := st.WriteSlide(sl); err != nil {
		b.Fatal(err)
	}
	if _, err := st.ReadSlide(id); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = st.ReadSlide(id)
	}
}

// BenchmarkReadSlide_CacheMiss measures the cold-cache path: every
// iteration evicts and re-reads. Comparison baseline for the hit case.
func BenchmarkReadSlide_CacheMiss(b *testing.B) {
	st, err := Open(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	id := "01HBENCHXX" + "00000000000000007B"
	sl := benchSlideFixture(id)
	if _, err := st.WriteSlide(sl); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		st.slideCache.invalidate(id)
		_, _ = st.ReadSlide(id)
	}
}

// benchSlideFixture is a representative slide: ~10 mixed-type elements,
// the kind of thing /print walks per page.
func benchSlideFixture(id string) model.Slide {
	raw := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}
	els := make([]model.Element, 0, 10)
	for i := 0; i < 10; i++ {
		els = append(els, model.Element{
			ID:      fmt.Sprintf("el%d", i),
			Type:    "text",
			Content: raw(model.TextContent{Markdown: fmt.Sprintf("line %d with **emphasis**", i)}),
		})
	}
	return model.Slide{ID: id, Title: "bench", Elements: els}
}
