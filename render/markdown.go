package render

import (
	"fmt"
	"html"
	"regexp"
	"strings"
)

func renderMarkdown(s string) string {
	// Simple block and inline parser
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

	reHR := regexp.MustCompile(`^(\-{3,}|\*{3,}|_{3,})\s*$`)
	reHeading := regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	reBlockquote := regexp.MustCompile(`^>\s?(.*)$`)
	reTaskUl := regexp.MustCompile(`^(\s*)([-*+])\s+\[([ xX])\]\s+(.*)$`)
	reUl := regexp.MustCompile(`^(\s*)([-*+])\s+(.*)$`)
	reOl := regexp.MustCompile(`^(\s*)\d+\.\s+(.*)$`)
	reTableSep := regexp.MustCompile(`^\|?(?:\s*:?-+:?\s*\|)+\s*:?-+:?\s*\|?$`)

	for i := 0; i < len(lines); i++ {
		line := lines[i]

		// Check for horizontal rule
		if reHR.MatchString(line) {
			closeBlocks()
			htmlOut.WriteString("<hr style=\"margin: 8px 0;\" />")
			continue
		}

		// Check for heading
		if m := reHeading.FindStringSubmatch(line); m != nil {
			closeBlocks()
			level := len(m[1])
			htmlOut.WriteString("<h" + string(rune('0'+level)) + " style=\"margin:0;\">" + renderInlineMarkdown(m[2]) + "</h" + string(rune('0'+level)) + ">")
			continue
		}

		// Check for blockquote
		if m := reBlockquote.FindStringSubmatch(line); m != nil {
			if !inBlockquote {
				closeBlocks()
				htmlOut.WriteString("<blockquote style=\"margin:0; padding-left:12px; border-left:4px solid #ccc;\">")
				inBlockquote = true
			}
			htmlOut.WriteString(renderInlineMarkdown(m[1]) + "<br>")
			continue
		}

		// Table support (very simple)
		if strings.Contains(line, "|") {
			// peek next line to see if it's a separator
			if i+1 < len(lines) && reTableSep.MatchString(lines[i+1]) {
				closeBlocks()
				htmlOut.WriteString("<table style=\"border-collapse:collapse; margin:0;\"><thead><tr>")
				cols := strings.Split(strings.Trim(line, "|"), "|")
				for _, col := range cols {
					htmlOut.WriteString("<th style=\"border:1px solid #ccc; padding:4px 8px;\">" + renderInlineMarkdown(strings.TrimSpace(col)) + "</th>")
				}
				htmlOut.WriteString("</tr></thead><tbody>")
				inTable = true
				i++ // skip separator
				continue
			} else if inTable {
				htmlOut.WriteString("<tr>")
				cols := strings.Split(strings.Trim(line, "|"), "|")
				for _, col := range cols {
					htmlOut.WriteString("<td style=\"border:1px solid #ccc; padding:4px 8px;\">" + renderInlineMarkdown(strings.TrimSpace(col)) + "</td>")
				}
				htmlOut.WriteString("</tr>")
				continue
			}
		}

		// Task list
		if m := reTaskUl.FindStringSubmatch(line); m != nil {
			if !inUl {
				closeBlocks()
				htmlOut.WriteString("<ul style=\"margin:0; padding:0;\">")
				inUl = true
			}
			spaces := len(m[1])
			padStr := "24px"
			if spaces >= 4 {
				padStr = "72px"
			} else if spaces >= 2 {
				padStr = "48px"
			}
			checked := ""
			if m[3] == "x" || m[3] == "X" {
				checked = ` checked="checked"`
			}
			htmlOut.WriteString("<li style=\"margin-left:" + padStr + "; list-style-type:none; padding-left:1.6em; text-indent:-1.6em;\"><input type=\"checkbox\" disabled" + checked + " style=\"width:1em; height:1em; vertical-align:-0.15em; margin-right:0.4em;\"> " + renderInlineMarkdown(m[4]) + "</li>")
			continue
		}

		// Unordered list
		if m := reUl.FindStringSubmatch(line); m != nil {
			if !inUl {
				closeBlocks()
				htmlOut.WriteString("<ul style=\"margin:0; padding:0;\">")
				inUl = true
			}
			spaces := len(m[1])
			padStr := "48px"
			style := "disc"
			if spaces >= 4 {
				padStr = "96px"
				style = "square"
			} else if spaces >= 2 {
				padStr = "72px"
				style = "circle"
			}
			htmlOut.WriteString("<li style=\"margin-left:" + padStr + "; list-style-type:" + style + "; list-style-position:outside;\">" + renderInlineMarkdown(m[3]) + "</li>")
			continue
		}

		// Ordered list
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

		// Normal text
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

// Inline-math delimiters. Display first ($$...$$) so the inline regex
// doesn't grab the outer $s. Pandoc rule: $...$ requires non-whitespace
// immediately adjacent to both delimiters; that keeps "Cost is $5 each"
// from being parsed as math. Multi-line math is not supported in
// inline markdown — use the standalone Math element for that.
var (
	reMathDisplay = regexp.MustCompile(`\$\$([^\n]+?)\$\$`)
	reMathInline  = regexp.MustCompile(`\$([^\s$\n][^$\n]*?[^\s$\n]|[^\s$\n])\$`)
)

func renderInlineMarkdown(s string) string {
	// Order of operations matters: each pass opacifies certain content
	// (escapes, code spans, math) into a placeholder so later passes
	// don't touch it. Math has to be pulled before html-escape because
	// KaTeX expects raw TeX (a `<` in `a < b` is a real less-than, not
	// `&lt;`); code spans have to be pulled before math because `$..$`
	// inside backticks should stay literal.
	escapedTokens := make(map[string]string)
	codeTokens := make(map[string]string)
	mathTokens := make(map[string]mathSegment)
	counter := 0
	nextKey := func(prefix string) string {
		counter++
		return fmt.Sprintf("@@%s%d@@", prefix, counter)
	}

	// Backslash escapes. \$ is included so authors can write a literal
	// dollar in prose ("\$5") without triggering math extraction.
	reEscape := regexp.MustCompile(`\\([\\` + "`" + `*_{}\[\]()#+\-.!|~$])`)
	s = reEscape.ReplaceAllStringFunc(s, func(m string) string {
		k := nextKey("ESC")
		escapedTokens[k] = string(m[1])
		return k
	})

	// Code spans next so $..$ inside backticks stays literal.
	reCode := regexp.MustCompile("`(.*?)`")
	s = reCode.ReplaceAllStringFunc(s, func(m string) string {
		k := nextKey("CODE")
		codeTokens[k] = m[1 : len(m)-1]
		return k
	})

	// Display math first, then inline.
	s = reMathDisplay.ReplaceAllStringFunc(s, func(m string) string {
		k := nextKey("MATH")
		mathTokens[k] = mathSegment{tex: m[2 : len(m)-2], displayMode: true}
		return k
	})
	s = reMathInline.ReplaceAllStringFunc(s, func(m string) string {
		k := nextKey("MATH")
		mathTokens[k] = mathSegment{tex: m[1 : len(m)-1], displayMode: false}
		return k
	})

	// HTML-escape the residue — placeholders survive intact (no & < > ").
	s = html.EscapeString(s)

	// Images
	reImg := regexp.MustCompile(`!\[(.*?)\]\((.*?)\)`)
	s = reImg.ReplaceAllString(s, `<img alt="$1" src="$2" />`)

	// Links — rel="noopener noreferrer" denies the opened tab access to
	// window.opener (tabnabbing / XSS pivot) and strips the Referer header
	// so the destination can't see what deck linked it.
	reLink := regexp.MustCompile(`\[(.*?)\]\((.*?)\)`)
	s = reLink.ReplaceAllString(s, `<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>`)

	// Auto links
	reAutoLink := regexp.MustCompile("&" + "lt;(https?://.*?)" + "&" + "gt;")
	s = reAutoLink.ReplaceAllString(s, `<a href="$1" target="_blank" rel="noopener noreferrer">$1</a>`)

	// Bold and Italic
	reBoldItalic1 := regexp.MustCompile(`\*\*\*(.*?)\*\*\*`)
	s = reBoldItalic1.ReplaceAllString(s, `<strong><em>$1</em></strong>`)
	reBoldItalic2 := regexp.MustCompile(`___(.*?)___`)
	s = reBoldItalic2.ReplaceAllString(s, `<strong><em>$1</em></strong>`)

	// Bold
	reBold1 := regexp.MustCompile(`\*\*(.*?)\*\*`)
	s = reBold1.ReplaceAllString(s, `<strong>$1</strong>`)
	reBold2 := regexp.MustCompile(`__(.*?)__`)
	s = reBold2.ReplaceAllString(s, `<strong>$1</strong>`)

	// Italic
	reItalic1 := regexp.MustCompile(`\*(.*?)\*`)
	s = reItalic1.ReplaceAllString(s, `<em>$1</em>`)
	reItalic2 := regexp.MustCompile(`_(.*?)_`)
	s = reItalic2.ReplaceAllString(s, `<em>$1</em>`)

	// Strikethrough
	reStrike := regexp.MustCompile(`~~(.*?)~~`)
	s = reStrike.ReplaceAllString(s, `<del>$1</del>`)

	// Restore in the order they were extracted (reverse of opacification).
	// Each restore uses HTML-safe substitution because we already escaped.
	for k, v := range escapedTokens {
		s = strings.ReplaceAll(s, html.EscapeString(k), html.EscapeString(v))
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
