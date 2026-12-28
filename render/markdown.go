package render

import (
	"container/list"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Block-parser regexes used by renderMarkdown. Hoisted to package scope so
// they compile once at init rather than per call.
var (
	reHR         = regexp.MustCompile(`^(\-{3,}|\*{3,}|_{3,})\s*$`)
	reHeading    = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	reBlockquote = regexp.MustCompile(`^>\s?(.*)$`)
	reTaskUl     = regexp.MustCompile(`^(\s*)([-*+])\s+\[([ xX])\]\s+(.*)$`)
	reUl         = regexp.MustCompile(`^(\s*)([-*+])\s+(.*)$`)
	reOl         = regexp.MustCompile(`^(\s*)\d+\.\s+(.*)$`)
	reTableSep   = regexp.MustCompile(`^\|?(?:\s*:?-+:?\s*\|)+\s*:?-+:?\s*\|?$`)
)

// taskBox renders a CSS-drawn task-list checkbox. A native
// <input type=checkbox disabled> ignores accent-color (browsers force the
// disabled-gray style), so we draw the box ourselves: a 1em square that
// inherits color via currentColor and a U+1F5D9 CANCELLATION X glyph when
// checked. Sized in em so it scales with the font. Must stay byte-identical to
// taskBoxJS() in ui/static/markdown.js.
func taskBox(checked bool) string {
	// The box is itself the flex centering context; the glyph is a bare child
	// (no positioned inner span), so flex centers it exactly. line-height:1 and
	// a 0.85em glyph keep the X clear of the border.
	const box = "display:inline-flex; align-items:center; justify-content:center;" +
		" box-sizing:border-box; width:1em; height:1em; line-height:1;" +
		" font-size:0.85em; vertical-align:-0.05em; margin-right:0.4em; flex:none;" +
		" text-indent:0; overflow:hidden;" +
		" border:0.12em solid currentColor; border-radius:0.18em;"
	// Emoji glyphs carry descender padding, so the X reads slightly low; nudge
	// it up. Horizontal centering stays with flex.
	mark := ""
	if checked {
		const tick = "position:relative; top:-0.12em;"
		mark = "<span style=\"" + tick + "\">🗙</span>"
	}
	return "<span style=\"" + box + "\">" + mark + "</span>"
}

// mdCache memoizes renderMarkdown. The function is pure — output depends
// only on the source string — so entries never need invalidation; the LRU
// bound alone caps memory. Hot paths (slide render for view/print/thumbs,
// table cells) re-render the same markdown over and over, so a hit skips
// the whole block parser and its ~18 inline regex passes.
//
// Oversized sources are not cached: a single pasted wall of text shouldn't
// pin source+HTML pairs in RAM for the lifetime of the process.
const (
	mdCacheCapacity = 512
	mdCacheMaxSrc   = 64 << 10 // 64 KiB
)

var mdCache = struct {
	sync.Mutex
	ll      *list.List               // front = most recent; values are *mdCacheEntry
	entries map[string]*list.Element // keyed by markdown source
}{
	ll:      list.New(),
	entries: make(map[string]*list.Element, mdCacheCapacity),
}

type mdCacheEntry struct {
	src  string
	html string
}

func renderMarkdown(s string) string {
	if len(s) > mdCacheMaxSrc {
		return renderMarkdownUncached(s)
	}

	mdCache.Lock()
	if e, ok := mdCache.entries[s]; ok {
		mdCache.ll.MoveToFront(e)
		out := e.Value.(*mdCacheEntry).html
		mdCache.Unlock()
		return out
	}
	mdCache.Unlock()

	// Render outside the lock; duplicate concurrent renders of the same
	// source are harmless (identical output, last one wins the cache slot).
	out := renderMarkdownUncached(s)

	mdCache.Lock()
	if e, ok := mdCache.entries[s]; ok {
		mdCache.ll.MoveToFront(e)
	} else {
		mdCache.entries[s] = mdCache.ll.PushFront(&mdCacheEntry{src: s, html: out})
		if mdCache.ll.Len() > mdCacheCapacity {
			oldest := mdCache.ll.Back()
			mdCache.ll.Remove(oldest)
			delete(mdCache.entries, oldest.Value.(*mdCacheEntry).src)
		}
	}
	mdCache.Unlock()
	return out
}

//revive:disable-next-line:function-length,cognitive-complexity
func renderMarkdownUncached(s string) string {
	lines := strings.Split(s, "\n")
	var htmlOut strings.Builder

	inUl := false
	inOl := false
	inTable := false
	inBlockquote := false

	closeBlocks := func() {
		if inUl {
			htmlOut.WriteString("</ul>")
			inUl = false
		}
		if inOl {
			htmlOut.WriteString("</ol>")
			inOl = false
		}
		if inTable {
			htmlOut.WriteString("</tbody></table>")
			inTable = false
		}
		if inBlockquote {
			htmlOut.WriteString("</blockquote>")
			inBlockquote = false
		}
	}

	for i := 0; i < len(lines); i++ {
		line := lines[i]

		if reHR.MatchString(line) {
			closeBlocks()
			htmlOut.WriteString("<hr style=\"margin: 8px 0;\" />")
			continue
		}

		if m := reHeading.FindStringSubmatch(line); m != nil {
			closeBlocks()
			level := len(m[1])
			htmlOut.WriteString("<h" + string(rune('0'+level)) + " style=\"margin:0;\">" + renderInlineMarkdown(m[2]) + "</h" + string(rune('0'+level)) + ">")
			continue
		}

		if m := reBlockquote.FindStringSubmatch(line); m != nil {
			if !inBlockquote {
				closeBlocks()
				htmlOut.WriteString("<blockquote style=\"margin:0; padding-left:12px; border-left:4px solid #ccc;\">")
				inBlockquote = true
			}
			htmlOut.WriteString(renderInlineMarkdown(m[1]) + "<br>")
			continue
		}

		if strings.Contains(line, "|") {
			// peek next line for separator
			if i+1 < len(lines) && reTableSep.MatchString(lines[i+1]) {
				closeBlocks()
				htmlOut.WriteString("<table style=\"border-collapse:collapse; margin:0;\"><thead><tr>")
				cols := strings.SplitSeq(strings.Trim(line, "|"), "|")
				for col := range cols {
					htmlOut.WriteString("<th style=\"border:1px solid #ccc; padding:4px 8px;\">" + renderInlineMarkdown(strings.TrimSpace(col)) + "</th>")
				}
				htmlOut.WriteString("</tr></thead><tbody>")
				inTable = true
				i++ // skip separator
				continue
			} else if inTable {
				htmlOut.WriteString("<tr>")
				cols := strings.SplitSeq(strings.Trim(line, "|"), "|")
				for col := range cols {
					htmlOut.WriteString("<td style=\"border:1px solid #ccc; padding:4px 8px;\">" + renderInlineMarkdown(strings.TrimSpace(col)) + "</td>")
				}
				htmlOut.WriteString("</tr>")
				continue
			}
		}

		if m := reTaskUl.FindStringSubmatch(line); m != nil {
			if !inUl {
				closeBlocks()
				htmlOut.WriteString("<ul style=\"margin:0; padding:0;\">")
				inUl = true
			}
			spaces := len(m[1])
			padStr := "48px"
			if spaces >= 4 {
				padStr = "144px"
			} else if spaces >= 2 {
				padStr = "96px"
			}
			checked := m[3] == "x" || m[3] == "X"
			htmlOut.WriteString("<li style=\"margin-left:" + padStr + "; list-style-type:none; padding-left:1.6em; text-indent:-1.6em;\">" +
				taskBox(checked) + " " + renderInlineMarkdown(m[4]) + "</li>")
			continue
		}

		if m := reUl.FindStringSubmatch(line); m != nil {
			if !inUl {
				closeBlocks()
				htmlOut.WriteString("<ul style=\"margin:0; padding:0;\">")
				inUl = true
			}
			spaces := len(m[1])
			padStr := "0px"
			style := "disc"
			if spaces >= 4 {
				padStr = "48px"
				style = "square"
			} else if spaces >= 2 {
				padStr = "24px"
				style = "circle"
			}
			// Outside marker so wrapped lines align with the first line (an
			// inside marker's width is font-dependent, so a fixed text-indent
			// never matched it). The extra 1.1em of margin keeps the marker
			// inside the element box, where overflow:hidden can't clip it.
			htmlOut.WriteString("<li style=\"margin-left:calc(" + padStr + " + 1.1em); list-style-type:" + style + "; list-style-position:outside;\">" + renderInlineMarkdown(m[3]) + "</li>")
			continue
		}

		if m := reOl.FindStringSubmatch(line); m != nil {
			if !inOl {
				closeBlocks()
				htmlOut.WriteString("<ol style=\"margin:0; padding:0;\">")
				inOl = true
			}
			spaces := len(m[1])
			padStr := "48px"
			style := "decimal"
			if spaces >= 4 {
				padStr = "96px"
				style = "lower-roman"
			} else if spaces >= 2 {
				padStr = "72px"
				style = "lower-alpha"
			}
			htmlOut.WriteString("<li style=\"margin-left:" + padStr + "; list-style-type:" + style + "; list-style-position:outside;\">" + renderInlineMarkdown(m[2]) + "</li>")
			continue
		}

		closeBlocks()
		if strings.TrimSpace(line) == "" {
			if i < len(lines)-1 {
				htmlOut.WriteString("<br>")
			}
		} else {
			htmlOut.WriteString(renderInlineMarkdown(line))
			if i < len(lines)-1 {
				htmlOut.WriteString("<br>")
			}
		}
	}
	closeBlocks()

	return htmlOut.String()
}

// mathSegment holds one TeX snippet pulled out of the markdown source.
// displayMode mirrors KaTeX's option: true renders \displaystyle (block-ish
// fractions/sums); false renders inline-style. The client KaTeX wiring
// honors data-display-mode to pick the right call.
type mathSegment struct {
	tex         string
	displayMode bool
}

func (m mathSegment) toHTML() string {
	disp := "0"
	if m.displayMode {
		disp = "1"
	}
	return fmt.Sprintf(`<span class="el-math-inline" data-display-mode="%s">%s</span>`,
		disp, html.EscapeString(m.tex))
}

// Inline-markdown regexes. Order of *application* matters (see
// renderInlineMarkdown), but the patterns themselves are pure data —
// hoisted so each call doesn't recompile ~12 small NFAs.
//
// Math delimiters: display first ($$...$$) so the inline regex doesn't
// grab the outer $s. Pandoc rule: $...$ requires non-whitespace
// immediately adjacent to both delimiters; that keeps "Cost is $5 each"
// from being parsed as math. Multi-line math is not supported in inline
// markdown — use the standalone Math element for that.
//
// reEscape: \$ is included so authors can write a literal dollar in
// prose ("\$5") without triggering math extraction.
var (
	reMathDisplay = regexp.MustCompile(`\$\$([^\n]+?)\$\$`)
	reMathInline  = regexp.MustCompile(`\$([^\s$\n][^$\n]*?[^\s$\n]|[^\s$\n])\$`)
	reEscape      = regexp.MustCompile(`\\([\\` + "`" + `*_{}\[\]()#+\-.!|~$])`)
	reCode        = regexp.MustCompile("`(.*?)`")
	reImg         = regexp.MustCompile(`!\[(.*?)\]\((.*?)\)`)
	reLink        = regexp.MustCompile(`\[(.*?)\]\((.*?)\)`)
	reAutoLink    = regexp.MustCompile("&" + "lt;(https?://.*?)" + "&" + "gt;")
	reBoldItalic1 = regexp.MustCompile(`\*\*\*(.*?)\*\*\*`)
	reBoldItalic2 = regexp.MustCompile(`___(.*?)___`)
	reBold1       = regexp.MustCompile(`\*\*(.*?)\*\*`)
	reBold2       = regexp.MustCompile(`__(.*?)__`)
	reItalic1     = regexp.MustCompile(`\*(.*?)\*`)
	reItalic2     = regexp.MustCompile(`_(.*?)_`)
	reStrike      = regexp.MustCompile(`~~(.*?)~~`)
	reHighlight   = regexp.MustCompile(`==(.*?)==`)
)

//revive:disable-next-line:function-length
func renderInlineMarkdown(s string) string {
	// Each pass opacifies content into placeholders so later passes skip it.
	// Math pulled before html-escape (KaTeX needs raw TeX); code spans pulled
	// before math so $..$ inside backticks stays literal.
	//
	// Every regex pass is gated on a cheap strings.Contains check for its
	// marker byte(s) — most lines are plain prose, and a memchr scan beats
	// spinning up the regex machinery just to find nothing. Token maps are
	// allocated lazily for the same reason.
	var escapedTokens, codeTokens map[string]string
	var mathTokens map[string]mathSegment
	counter := 0
	nextKey := func(prefix string) string {
		counter++
		return "@@" + prefix + strconv.Itoa(counter) + "@@"
	}

	if strings.Contains(s, `\`) {
		s = reEscape.ReplaceAllStringFunc(s, func(m string) string {
			k := nextKey("ESC")
			if escapedTokens == nil {
				escapedTokens = make(map[string]string)
			}
			escapedTokens[k] = string(m[1])
			return k
		})
	}

	if strings.Contains(s, "`") {
		s = reCode.ReplaceAllStringFunc(s, func(m string) string {
			k := nextKey("CODE")
			if codeTokens == nil {
				codeTokens = make(map[string]string)
			}
			codeTokens[k] = m[1 : len(m)-1]
			return k
		})
	}

	if strings.Contains(s, "$") {
		// Display math before inline so outer $s aren't grabbed.
		s = reMathDisplay.ReplaceAllStringFunc(s, func(m string) string {
			k := nextKey("MATH")
			if mathTokens == nil {
				mathTokens = make(map[string]mathSegment)
			}
			mathTokens[k] = mathSegment{tex: m[2 : len(m)-2], displayMode: true}
			return k
		})
		s = reMathInline.ReplaceAllStringFunc(s, func(m string) string {
			k := nextKey("MATH")
			if mathTokens == nil {
				mathTokens = make(map[string]mathSegment)
			}
			mathTokens[k] = mathSegment{tex: m[1 : len(m)-1], displayMode: false}
			return k
		})
	}

	// Placeholders survive html.EscapeString intact.
	s = html.EscapeString(s)

	if strings.Contains(s, "[") {
		// The URL group is author-controlled, so its scheme is allowlisted
		// (safeImageURL / safeLinkURL) — a `javascript:` link would otherwise
		// execute in the viewer's origin on click. html.EscapeString above
		// leaves ':' alone, so scheme sniffing on the escaped text is sound.
		s = reImg.ReplaceAllStringFunc(s, func(m string) string {
			p := reImg.FindStringSubmatch(m)
			return `<img alt="` + p[1] + `" src="` + safeImageURL(p[2]) + `" />`
		})

		// rel="noopener noreferrer" prevents tabnabbing and strips Referer.
		s = reLink.ReplaceAllStringFunc(s, func(m string) string {
			p := reLink.FindStringSubmatch(m)
			return `<a href="` + safeLinkURL(p[2]) + `" target="_blank" rel="noopener noreferrer">` + p[1] + `</a>`
		})
	}
	if strings.Contains(s, "&lt;http") {
		// reAutoLink only matches http(s):// by construction — no scheme check needed.
		s = reAutoLink.ReplaceAllString(s, `<a href="$1" target="_blank" rel="noopener noreferrer">$1</a>`)
	}

	// Keep the original interleaved pass order — for overlapping */_ spans
	// the order decides which wins, so grouping by marker isn't equivalent.
	hasStar := strings.Contains(s, "*")
	hasUnderscore := strings.Contains(s, "_")
	if hasStar {
		s = reBoldItalic1.ReplaceAllString(s, `<strong><em>$1</em></strong>`)
	}
	if hasUnderscore {
		s = reBoldItalic2.ReplaceAllString(s, `<strong><em>$1</em></strong>`)
	}
	if hasStar {
		s = reBold1.ReplaceAllString(s, `<strong>$1</strong>`)
	}
	if hasUnderscore {
		s = reBold2.ReplaceAllString(s, `<strong>$1</strong>`)
	}
	if hasStar {
		s = reItalic1.ReplaceAllString(s, `<em>$1</em>`)
	}
	if hasUnderscore {
		s = reItalic2.ReplaceAllString(s, `<em>$1</em>`)
	}
	if strings.Contains(s, "~~") {
		s = reStrike.ReplaceAllString(s, `<del>$1</del>`)
	}
	if strings.Contains(s, "==") {
		s = reHighlight.ReplaceAllString(s, `<mark>$1</mark>`)
	}

	// Restore placeholders; substitution stays HTML-safe (already escaped).
	// Keys are @@WORD<n>@@ — no HTML-escapable bytes — so the escaped form
	// equals the key and one ReplaceAll per token suffices.
	for k, v := range escapedTokens {
		s = strings.ReplaceAll(s, k, html.EscapeString(v))
	}
	for k, v := range codeTokens {
		s = strings.ReplaceAll(s, k, "<code>"+html.EscapeString(v)+"</code>")
	}
	for k, m := range mathTokens {
		s = strings.ReplaceAll(s, k, m.toHTML())
	}

	return s
}
