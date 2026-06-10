package render

import "testing"

// Representative inputs: not huge, but cover most parser branches (headings,
// lists, tables, blockquote, code, bold/italic, links, inline math) so the
// benchmark exercises the full regex pipeline.
const benchBlockInput = `# Heading

A paragraph with **bold**, *italic*, ***bolditalic***, ~~strike~~, ` + "`code`" + ` and a [link](https://example.com).

- list one
- list two
  - nested
- list three with $a^2 + b^2 = c^2$ inline math

1. ordered
2. items

> a blockquote line
> continues

| col a | col b |
|-------|-------|
| one   | two   |
| three | four  |

---

Plain trailing paragraph with an autolink <https://example.com>.`

const benchInlineInput = "A line with **bold**, *italic*, `code`, $x^2$ math, [a link](https://example.com), and ~~strike~~."

func BenchmarkRenderMarkdown(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = renderMarkdownUncached(benchBlockInput)
	}
}

// BenchmarkRenderMarkdownMemoized measures the cache-hit path: everything
// after the first iteration is an LRU lookup.
func BenchmarkRenderMarkdownMemoized(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = renderMarkdown(benchBlockInput)
	}
}

func BenchmarkRenderInlineMarkdown(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = renderInlineMarkdown(benchInlineInput)
	}
}
