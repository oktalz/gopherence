package model

import (
	"encoding/json"
	"fmt"
	"testing"
)

// benchSlideForActions builds a 20-element slide with init actions
// touching only 2 of them. The copy-on-write path should produce 2
// cloneMutable allocations instead of 20.
func benchSlideForActions() Slide {
	raw, _ := json.Marshal(TextContent{Markdown: "hello"})
	els := make([]Element, 0, 20)
	one := 1.0
	for i := 0; i < 20; i++ {
		v := one
		els = append(els, Element{
			ID: fmt.Sprintf("e%d", i), Type: "text",
			Opacity: &v,
			Content: raw,
		})
	}
	zero := 0.0
	return Slide{
		ID: "s", Elements: els,
		Actions: []SlideAction{
			{Target: "e3", Trigger: "init", To: &ActionTo{Opacity: &zero}},
			{Target: "e7", Trigger: "init", To: &ActionTo{Opacity: &zero}},
			{Target: "e3", Trigger: "click", To: &ActionTo{Opacity: &one}},
		},
	}
}

func BenchmarkApplySlideInits(b *testing.B) {
	sl := benchSlideForActions()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ApplySlideInits(sl)
	}
}

func BenchmarkCollapseSlideForPrint(b *testing.B) {
	sl := benchSlideForActions()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = CollapseSlideForPrint(sl)
	}
}

func BenchmarkNonInitActionsJSON(b *testing.B) {
	sl := benchSlideForActions()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = NonInitActionsJSON(sl.Actions)
	}
}

func BenchmarkSetContentString_Replace(b *testing.B) {
	raw := []byte(`{"markdown":"hello world","color":"#fff","fontSize":"24px"}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = setContentString(raw, "color", "#000")
	}
}

func BenchmarkSetContentString_Insert(b *testing.B) {
	raw := []byte(`{"markdown":"hello world","fontSize":"24px"}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = setContentString(raw, "color", "#000")
	}
}
