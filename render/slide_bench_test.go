package render

import (
	"bytes"
	"encoding/json"
	"io"
	"testing"

	"github.com/oktalz/gopherence/model"
)

// benchSlide is a representative slide: mix of element types that hit several
// renderXxx branches without being so huge it dominates the benchmark.
func benchSlide() (model.Deck, model.Slide) {
	raw := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}
	deck := model.Deck{Canvas: model.DefaultCanvas()}
	sl := model.Slide{
		ID: "01HBENCHXXX",
		Elements: []model.Element{
			{
				ID: "t1", Type: "text",
				Position: model.Position{X: 100, Y: 100}, Size: model.Size{W: 800, H: 120}, Z: 1,
				Transform: model.Transform{Scale: model.Scale{X: 1, Y: 1}},
				Content:   raw(model.TextContent{Markdown: "**Hello** _world_ `code`"}),
			},
			{
				ID: "i1", Type: "image",
				Position: model.Position{X: 100, Y: 300}, Size: model.Size{W: 400, H: 300}, Z: 2,
				Transform: model.Transform{Scale: model.Scale{X: 1, Y: 1}},
				Content:   raw(model.ImageContent{Src: "logo.png", Fit: "contain"}),
			},
			{
				ID: "s1", Type: "shape",
				Position: model.Position{X: 600, Y: 300}, Size: model.Size{W: 200, H: 200}, Z: 3,
				Transform: model.Transform{Scale: model.Scale{X: 1, Y: 1}},
				Content:   raw(model.ShapeContent{Shape: "rect", Fill: "#3498db", StrokeWidth: 2, Stroke: "#000"}),
			},
			{
				ID: "c1", Type: "code",
				Position: model.Position{X: 100, Y: 700}, Size: model.Size{W: 1200, H: 300}, Z: 4,
				Transform: model.Transform{Scale: model.Scale{X: 1, Y: 1}},
				Content:   raw(model.CodeContent{Language: "go", Source: "package main\n\nfunc main() {}\n"}),
			},
			{
				ID: "u1", Type: "url",
				Position: model.Position{X: 100, Y: 220}, Size: model.Size{W: 600, H: 40}, Z: 5,
				Transform: model.Transform{Scale: model.Scale{X: 1, Y: 1}},
				Content:   raw(model.URLContent{Text: "click me", URL: "https://example.com"}),
			},
		},
	}
	return deck, sl
}

func BenchmarkSlide(b *testing.B) {
	deck, sl := benchSlide()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Slide(deck, sl)
	}
}

// BenchmarkWriteSlide pipes the same slide into a reusable bytes.Buffer.
// Compared to BenchmarkSlide it should report fewer allocations per op
// because the per-slide intermediate string is eliminated.
func BenchmarkWriteSlide(b *testing.B) {
	deck, sl := benchSlide()
	var buf bytes.Buffer
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf.Reset()
		WriteSlide(&buf, deck, sl)
	}
}

// BenchmarkWriteSlideDiscard isolates the renderer's own allocations by
// writing to io.Discard (which doesn't grow a backing buffer).
func BenchmarkWriteSlideDiscard(b *testing.B) {
	deck, sl := benchSlide()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		WriteSlide(io.Discard, deck, sl)
	}
}
