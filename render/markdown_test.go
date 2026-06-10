package render

import (
	"strconv"
	"strings"
	"testing"
)

// TestRenderInlineMarkdown pins the inline pipeline's behavior across all
// marker types and their interactions, so the Contains-guarded fast paths
// and the single-ReplaceAll token restore can't silently change output.
func TestRenderInlineMarkdown(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "just prose, nothing else", "just prose, nothing else"},
		{"html escaped", `a < b & c > "d"`, "a &lt; b &amp; c &gt; &#34;d&#34;"},
		{"bold star", "**b**", "<strong>b</strong>"},
		{"bold underscore", "__b__", "<strong>b</strong>"},
		{"italic star", "*i*", "<em>i</em>"},
		{"italic underscore", "_i_", "<em>i</em>"},
		{"bolditalic star", "***bi***", "<strong><em>bi</em></strong>"},
		{"bolditalic underscore", "___bi___", "<strong><em>bi</em></strong>"},
		{"strike", "~~s~~", "<del>s</del>"},
		{"highlight", "==h==", "<mark>h</mark>"},
		{"code", "`x < 1`", "<code>x &lt; 1</code>"},
		{"code shields math", "`$5`", "<code>$5</code>"},
		{"code shields markers", "`**not bold**`", "<code>**not bold**</code>"},
		{"link", "[t](https://e.com)", `<a href="https://e.com" target="_blank" rel="noopener noreferrer">t</a>`},
		{"image", "![alt](x.png)", `<img alt="alt" src="x.png" />`},
		{"autolink", "<https://e.com>", `<a href="https://e.com" target="_blank" rel="noopener noreferrer">https://e.com</a>`},
		{"math inline", "$a^2$", `<span class="el-math-inline" data-display-mode="0">a^2</span>`},
		{"math display", "$$\\frac{a}{b}$$", `<span class="el-math-inline" data-display-mode="1">\frac{a}{b}</span>`},
		{"not math (spaced dollars)", "Cost is $5 each and $3 there ok", "Cost is $5 each and $3 there ok"},
		{"escaped star", `\*literal\*`, "*literal*"},
		{"escaped dollar", `\$5`, "$5"},
		{"escaped backtick stays literal", "\\`not code\\`", "`not code`"},
		{"mixed star in underscore", "__a *b* c__", "<strong>a <em>b</em> c</strong>"},
		{"mixed underscore in star", "**a _b_ c**", "<strong>a <em>b</em> c</strong>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := renderInlineMarkdown(tc.in); got != tc.want {
				t.Errorf("renderInlineMarkdown(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRenderMarkdownMemoized(t *testing.T) {
	src := "# Memo test\n\nwith **bold** and `code`"
	want := renderMarkdownUncached(src)

	// First call populates, second hits the cache; both must equal the
	// uncached render.
	if got := renderMarkdown(src); got != want {
		t.Fatalf("first renderMarkdown = %q, want %q", got, want)
	}
	mdCache.Lock()
	_, cached := mdCache.entries[src]
	mdCache.Unlock()
	if !cached {
		t.Fatal("source not cached after renderMarkdown")
	}
	if got := renderMarkdown(src); got != want {
		t.Fatalf("cached renderMarkdown = %q, want %q", got, want)
	}
}

func TestRenderMarkdownMemoEviction(t *testing.T) {
	seed := "evict-seed-**x**"
	_ = renderMarkdown(seed)

	// Flood the cache past capacity; the seed entry must be evicted and the
	// cache must stay bounded.
	for i := 0; i < mdCacheCapacity+10; i++ {
		_ = renderMarkdown("evict-filler-" + strconv.Itoa(i))
	}

	mdCache.Lock()
	_, seedAlive := mdCache.entries[seed]
	size, llLen := len(mdCache.entries), mdCache.ll.Len()
	mdCache.Unlock()

	if seedAlive {
		t.Error("oldest entry survived eviction")
	}
	if size > mdCacheCapacity || llLen != size {
		t.Errorf("cache size %d (list %d), capacity %d", size, llLen, mdCacheCapacity)
	}
}

func TestRenderMarkdownOversizedNotCached(t *testing.T) {
	src := strings.Repeat("a", mdCacheMaxSrc+1)
	out := renderMarkdown(src)
	if out != src { // pure ASCII letters render as-is
		t.Fatalf("unexpected render of plain text: %d bytes", len(out))
	}
	mdCache.Lock()
	_, cached := mdCache.entries[src]
	mdCache.Unlock()
	if cached {
		t.Error("oversized source was cached")
	}
}
