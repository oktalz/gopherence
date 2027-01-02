package render

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/oktalz/gopherence/model"
)

// Writer-form helpers used throughout the renderer in place of
// fmt.Fprintf. Profile data showed fmt.Fprintf + the strings.Builder.Write
// it calls into accounted for ~half of the allocation volume on /print;
// each fmt.Fprintf allocates a fresh []any for its args.

// writeInt writes a decimal int to w with no string allocation
// (strconv.AppendInt fills a stack buffer).
func writeInt(w io.Writer, n int) {
	var buf [20]byte
	out := strconv.AppendInt(buf[:0], int64(n), 10)
	_, _ = w.Write(out)
}

// writeFloat writes a float64 to w with no string allocation. 'g'
// format matches what fmt.Fprintf's %g produces (compact decimal).
func writeFloat(w io.Writer, f float64) {
	var buf [32]byte
	out := strconv.AppendFloat(buf[:0], f, 'g', -1, 64)
	_, _ = w.Write(out)
}

// writeEsc writes s to w with the same HTML escaping as
// html.EscapeString, but skips the allocation when the input has no
// characters that need escaping — which is the common case for the
// element IDs, class names, and color codes the renderer embeds.
func writeEsc(w io.Writer, s string) {
	last := 0
	for i := 0; i < len(s); i++ {
		var esc string
		switch s[i] {
		case '&':
			esc = "&amp;"
		case '<':
			esc = "&lt;"
		case '>':
			esc = "&gt;"
		case '"':
			esc = "&#34;"
		case '\'':
			esc = "&#39;"
		default:
			continue
		}
		if last < i {
			_, _ = io.WriteString(w, s[last:i])
		}
		_, _ = io.WriteString(w, esc)
		last = i + 1
	}
	if last < len(s) {
		_, _ = io.WriteString(w, s[last:])
	}
}

// emojiFontFallback is appended after every element font-family the renderer
// emits so emoji codepoints (❌ ✅ …) the chosen text font lacks resolve to the
// embedded color-emoji face (ui/static/fonts/NotoColorEmoji.woff2, declared in
// fonts.css). Without it the headless-Chrome PDF/PNG exporter — which has no
// system emoji font — renders them as tofu, even though the OS-emoji-equipped
// editor/viewer looked fine (same class of bug the embedded Latin faces fixed;
// see ui/static/fonts.css). Appending a last-resort fallback never changes the
// primary font: it only catches glyphs earlier families don't provide.
const emojiFontFallback = `,"Noto Color Emoji"`

// writeFontFamily emits `font-family:<value><emojiFontFallback>;`. All font
// stacks reaching the DOM must go through here (or include the fallback in CSS)
// so exported emoji match the viewer.
//
// The value AND the fallback are escaped together: emojiFontFallback contains
// double quotes (,"Noto Color Emoji"), and this whole string is written into a
// double-quoted inline style="..." attribute. Emitting the quotes raw truncated
// the attribute at the first `"`, which left font-family with a trailing comma
// (invalid → the browser dropped it entirely) and discarded every property
// after it, e.g. font-size. Escaping to &#34; keeps the attribute valid; the
// HTML parser decodes it back to a proper CSS string before CSS parsing. This
// was invisible for text (the body font-family in CSS masked it) but terminals
// have no CSS font backstop, so it made a terminal's font and size unchangeable.
func writeFontFamily(w io.Writer, value string) {
	_, _ = io.WriteString(w, "font-family:")
	writeEsc(w, value+emojiFontFallback)
	_, _ = io.WriteString(w, ";")
}

// scrollHideClasses returns the space-separated CSS classes that visually hide
// the requested scrollbar axes on a scrollable box (code <pre>, terminal box).
// The classes are defined in viewer.css / editor.css / print.html; the box
// stays scrollable, only the scrollbar chrome is hidden. Empty when neither
// axis is hidden. A leading space is included so it can be concatenated after
// an existing class name.
func scrollHideClasses(hideX, hideY bool) string {
	switch {
	case hideX && hideY:
		return " hide-scroll-x hide-scroll-y"
	case hideX:
		return " hide-scroll-x"
	case hideY:
		return " hide-scroll-y"
	}
	return ""
}

// shapePatternSeq is a process-wide counter used to suffix shape image-fill
// pattern IDs. Element IDs are short random strings (not always globally
// unique across slides) and the print page renders every slide into the same
// document, so a counter is the simplest way to guarantee no `<pattern>` ID
// clashes within a document. The cost is non-deterministic HTML output —
// acceptable since the renderer's output isn't hashed or diffed anywhere.
var shapePatternSeq atomic.Uint64

// WriteSlide streams one slide's HTML directly to w, wrapped in a
// <div class="slide-canvas"> ... </div> with absolutely-positioned element
// children. Caller is responsible for the outer scaling wrapper. Prefer
// this over Slide when the caller already has an io.Writer to hand —
// it avoids one allocation of the full slide HTML.
func WriteSlide(w io.Writer, d model.Deck, sl model.Slide) {
	slideHTML(w, d, sl, false)
}

// Slide is the string-returning convenience wrapper around WriteSlide.
// Kept for tests and code that doesn't already hold a writer.
func Slide(d model.Deck, sl model.Slide) string {
	var b strings.Builder
	slideHTML(&b, d, sl, false)
	return b.String()
}

// assetURL turns the on-disk asset path stored on an element (e.g.
// `code/main.go`, `pics/logo.png`) into the URL the browser uses to
// fetch it (`/assets/code/main.go`).
//
// External URLs (`http://`, `https://`, `data:`) and absolute-path URLs
// (already starting with `/`) are returned unchanged so authors retain
// the escape hatch when they need it.
func assetURL(p string) string {
	if p == "" {
		return ""
	}
	switch {
	case strings.HasPrefix(p, "http://"),
		strings.HasPrefix(p, "https://"),
		strings.HasPrefix(p, "data:"),
		strings.HasPrefix(p, "/"):
		return p
	}
	return "/assets/" + p
}

// WriteSlideForPrint streams the slide with all property-delta actions
// pre-applied (post-animation end state) directly to w. Animation data
// attributes are omitted because nothing should animate in print output.
func WriteSlideForPrint(w io.Writer, d model.Deck, sl model.Slide) {
	slideHTML(w, d, sl, true)
}

// SlideForPrint is the string-returning convenience wrapper around
// WriteSlideForPrint.
func SlideForPrint(d model.Deck, sl model.Slide) string {
	var b strings.Builder
	slideHTML(&b, d, sl, true)
	return b.String()
}

func slideHTML(w io.Writer, d model.Deck, sl model.Slide, forPrint bool) {
	bg := slideBackground(d, sl)

	// Print collapses all actions to final state; viewer pre-applies inits
	// and hands remaining actions to the runtime via data-slide-actions.
	var actionsAttr string
	sl = model.ResolveMoveStart(sl)
	if forPrint {
		sl = model.CollapseSlideForPrint(sl)
	} else {
		// Capture ActionsRaw before ApplySlideInits for clarity.
		pre := sl.ActionsRaw
		sl = model.ApplySlideInits(sl)
		if len(sl.Actions) > 0 {
			// Fast path: store pre-marshals non-init blob; fall back for tests.
			raw := pre
			if len(raw) == 0 {
				raw, _ = json.Marshal(sl.Actions)
			}
			if len(raw) > 0 {
				actionsAttr = ` data-slide-actions="` + html.EscapeString(string(raw)) + `"`
				if sl.LoopActions {
					actionsAttr += ` data-actions-loop="1"`
				}
			}
		}
	}

	fmt.Fprintf(w, `<div class="slide-canvas" data-slide-id="%s"%s style="width:%dpx;height:%dpx;%s">`,
		html.EscapeString(sl.ID), actionsAttr, d.Canvas.Width, d.Canvas.Height, bg)
	d.ActiveSlideID = sl.ID
	for _, el := range sl.Elements {
		renderElement(w, d, prepareElement(el))
	}
	_, _ = io.WriteString(w, `</div>`)
}

func slideBackground(d model.Deck, sl model.Slide) string {
	color := ""
	image := ""
	if d.Theme.Background != "" {
		color = d.Theme.Background
	}
	if sl.Background != nil {
		if sl.Background.Color != "" {
			color = sl.Background.Color
		}
		if sl.Background.Image != "" {
			image = sl.Background.Image
		}
	}
	var s strings.Builder
	if color != "" {
		fmt.Fprintf(&s, "background-color:%s;", html.EscapeString(color))
	}
	if image != "" {
		fmt.Fprintf(&s, "background-image:url('%s');background-size:cover;background-position:center;",
			html.EscapeString(assetURL(image)))
	}
	if d.Theme.FontFamily != "" {
		writeFontFamily(&s, d.Theme.FontFamily)
	}
	if d.Theme.Color != "" {
		fmt.Fprintf(&s, "color:%s;", html.EscapeString(d.Theme.Color))
	}
	if css := sanitizeCustomCSS(d.Theme.CustomCSS); css != "" {
		s.WriteString(css)
	}
	if css := sanitizeCustomCSS(sl.CustomCSS); css != "" {
		s.WriteString(css)
	}
	return s.String()
}

// decodedElement bundles an Element with its already-parsed Content payload
// so the renderer doesn't json.Unmarshal on every dispatch. `content` holds
// the typed payload (model.TextContent, etc.) or nil for chart/unknown
// element types where the raw el.Content is consumed directly. `children`
// is populated for containers — pre-decoded so nested rendering doesn't
// re-walk the JSON either. Table cells stay JIT-decoded inside renderTable
// (tables are uncommon, the nested shape is awkward to flatten here).
type decodedElement struct {
	el       model.Element
	content  any
	children []decodedElement
}

// prepareElement runs the type-switch from renderElement up front and
// stashes the result in a decodedElement.
// Containers are recursed into so their children also arrive pre-decoded;
// nested containers are filtered here (the write-time validator already
// rejects them, this is defense-in-depth that matches the prior runtime
// filter in renderContainer).
//
//revive:disable-next-line:function-length
func prepareElement(el model.Element) decodedElement {
	de := decodedElement{el: el}
	switch el.Type {
	case "text":
		var c model.TextContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "image":
		var c model.ImageContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "gif":
		var c model.GIFContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "video":
		var c model.VideoContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "audio":
		var c model.AudioContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "take":
		var c model.TakeContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "tts":
		var c model.TTSContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "shape":
		var c model.ShapeContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "code":
		var c model.CodeContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "embed":
		var c model.EmbedContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "iframe":
		var c model.IframeContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "math":
		var c model.MathContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "url":
		var c model.URLContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "input":
		var c model.InputContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "terminal":
		var c model.TerminalContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "mermaid":
		var c model.MermaidContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "qrcode":
		var c model.QRCodeContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "container":
		var c model.ContainerContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
		if len(c.Children) > 0 {
			de.children = make([]decodedElement, 0, len(c.Children))
			for _, ch := range c.Children {
				if ch.Type == "container" {
					continue
				}
				de.children = append(de.children, prepareElement(ch))
			}
		}
	case "table":
		var c model.TableContent
		_ = json.Unmarshal(el.Content, &c)
		de.content = c
	case "chart":
		// Chart content stays raw JSON.
	}
	return de
}

func renderElement(b io.Writer, d model.Deck, de decodedElement) {
	el := de.el
	el.ClickAction = el.ClickAction.Resolve(d.Vars)
	switch v := de.content.(type) {
	case model.TextContent:
		if v.Placeholders {
			v.Markdown = model.ExpandDeckVars(v.Markdown, d.Vars)
		}
		renderText(b, d, el, v)
	case model.ImageContent:
		renderImage(b, el, v)
	case model.GIFContent:
		renderGIF(b, el, v)
	case model.VideoContent:
		renderVideo(b, el, v)
	case model.AudioContent:
		renderAudio(b, el, v)
	case model.TakeContent:
		renderTake(b, d, el, v)
	case model.TTSContent:
		renderTTS(b, el, v)
	case model.ShapeContent:
		renderShape(b, el, v)
	case model.CodeContent:
		renderCode(b, d, el, v)
	case model.EmbedContent:
		renderEmbed(b, el, v)
	case model.IframeContent:
		renderIframe(b, el, v)
	case model.MathContent:
		renderMath(b, d, el, v)
	case model.URLContent:
		renderURL(b, d, el, v)
	case model.InputContent:
		renderInput(b, d, el, v)
	case model.TerminalContent:
		if v.Placeholders {
			v.Command = model.ExpandDeckVars(v.Command, d.Vars)
			v.Prepare = model.ExpandDeckVars(v.Prepare, d.Vars)
			v.Cleanup = model.ExpandDeckVars(v.Cleanup, d.Vars)
		}
		renderTerminal(b, d, el, v)
	case model.MermaidContent:
		renderMermaid(b, d, el, v)
	case model.QRCodeContent:
		renderQRCode(b, el, v)
	case model.ContainerContent:
		renderContainer(b, d, de, v)
	case model.TableContent:
		renderTable(b, d, el, v)
	default:
		if el.Type == "chart" {
			renderChart(b, el)
			return
		}
		_, _ = io.WriteString(b, `<div class="el el-unknown" style="`)
		writeElementStyle(b, el)
		_, _ = io.WriteString(b, `">[unknown:`)
		writeEsc(b, el.Type)
		_, _ = io.WriteString(b, `]</div>`)
	}
}

// animAttrs returns the data-* attributes for element identity. Action data
// no longer lives on individual elements — the slide canvas carries a
// data-slide-actions blob that the runtime parses once per slide. We still
// emit data-el-id so the runtime (and other code: terminal, etc.) can find
// the element to apply effects to.
//
// When the element has a per-click navigation action attached, we also emit
// data-click-action (and data-click-slide-id / data-click-slide-index for
// the "goto" kind). The viewer wires these into a click handler that calls
// go() / openMenu(). The editor ignores them — selection on click is more
// important during authoring.
func writeAnimAttrs(w io.Writer, el model.Element) {
	_, _ = io.WriteString(w, ` data-el-id="`)
	writeEsc(w, el.ID)
	_, _ = io.WriteString(w, `"`)
	if ca := el.ClickAction; ca != nil && ca.Kind != "" {
		_, _ = io.WriteString(w, ` data-click-action="`)
		writeEsc(w, ca.Kind)
		_, _ = io.WriteString(w, `"`)
		if ca.SlideID != "" {
			_, _ = io.WriteString(w, ` data-click-slide-id="`)
			writeEsc(w, ca.SlideID)
			_, _ = io.WriteString(w, `"`)
		}
		if ca.SlideIndex > 0 {
			_, _ = io.WriteString(w, ` data-click-slide-index="`)
			writeInt(w, ca.SlideIndex)
			_, _ = io.WriteString(w, `"`)
		}
		if ca.Kind == "ask" {
			writeJSONAttr(w, "data-click-ask", ca.Fields)
		}
		if ca.Kind == "toggle" {
			_, _ = io.WriteString(w, ` data-click-var="`)
			writeEsc(w, ca.Var)
			_, _ = io.WriteString(w, `" data-click-value="`)
			writeEsc(w, ca.Value)
			_, _ = io.WriteString(w, `"`)
		}
		if ca.Remember && (ca.Kind == "ask" || ca.Kind == "toggle") {
			_, _ = io.WriteString(w, ` data-click-remember="1"`)
		}
	}
}

// writeJSONAttr emits name="<json of v>" for the viewer to parse.
func writeJSONAttr(w io.Writer, name string, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	_, _ = io.WriteString(w, ` `+name+`="`)
	writeEsc(w, string(raw))
	_, _ = io.WriteString(w, `"`)
}

func writeElementStyle(w io.Writer, el model.Element) {
	_, _ = io.WriteString(w, "position:absolute;left:")
	writeInt(w, el.Position.X)
	_, _ = io.WriteString(w, "px;top:")
	writeInt(w, el.Position.Y)
	_, _ = io.WriteString(w, "px;width:")
	writeInt(w, el.Size.W)
	_, _ = io.WriteString(w, "px;height:")
	writeInt(w, el.Size.H)
	_, _ = io.WriteString(w, "px;z-index:")
	writeInt(w, el.Z)
	_, _ = io.WriteString(w, ";transform:rotate(")
	writeInt(w, el.Transform.Rotate)
	_, _ = io.WriteString(w, "deg) scale(")
	sx, sy := el.Transform.Scale.X, el.Transform.Scale.Y
	if sx == 0 {
		sx = 1
	}
	if sy == 0 {
		sy = 1
	}
	writeFloat(w, sx)
	_, _ = io.WriteString(w, ",")
	writeFloat(w, sy)
	_, _ = io.WriteString(w, ") skew(")
	writeInt(w, el.Transform.Skew.X)
	_, _ = io.WriteString(w, "deg,")
	writeInt(w, el.Transform.Skew.Y)
	_, _ = io.WriteString(w, "deg);transform-origin:center center;display:flex;flex-direction:column;box-sizing:border-box;overflow:hidden;")
	if el.Opacity != nil {
		_, _ = io.WriteString(w, "opacity:")
		writeFloat(w, *el.Opacity)
		_, _ = io.WriteString(w, ";")
	}
	switch el.Align.H {
	case "center":
		_, _ = io.WriteString(w, "text-align:center;align-items:center;")
	case "right":
		_, _ = io.WriteString(w, "text-align:right;align-items:flex-end;")
	default:
		_, _ = io.WriteString(w, "text-align:left;align-items:flex-start;")
	}
	// Emit before CustomCSS so authors can override per-property.
	if p := el.Padding; p != nil && (p.Top|p.Right|p.Bottom|p.Left) != 0 {
		_, _ = io.WriteString(w, "padding:")
		writeInt(w, p.Top)
		_, _ = io.WriteString(w, "px ")
		writeInt(w, p.Right)
		_, _ = io.WriteString(w, "px ")
		writeInt(w, p.Bottom)
		_, _ = io.WriteString(w, "px ")
		writeInt(w, p.Left)
		_, _ = io.WriteString(w, "px;")
	}
	// Pointer cursor signals affordance; before CustomCSS so authors can override.
	if ca := el.ClickAction; ca != nil && ca.Kind != "" {
		_, _ = io.WriteString(w, "cursor:pointer;")
	}
	if css := sanitizeCustomCSS(el.CustomCSS); css != "" {
		_, _ = io.WriteString(w, css)
	}
}

// customCSSReplacer strips the three characters (`"`, `<`, `>`) that would
// let an inline `style="..."` value escape the attribute. Reused by
// sanitizeCustomCSS and the print handler's outside-CSS sanitizer.
var customCSSReplacer = strings.NewReplacer(`"`, "", `<`, "", `>`, "")

// sanitizeCustomCSS prepares a user-authored CSS-declaration block to be
// concatenated into an inline style attribute. It strips characters that would
// let the value escape the attribute (`"`, `<`, `>`) and ensures the result
// ends with `;` so the next style segment cannot accidentally merge into it.
// Selectors / @-rules are not supported — this is a declaration list only.
func sanitizeCustomCSS(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = customCSSReplacer.Replace(s)
	if !strings.HasSuffix(s, ";") {
		s += ";"
	}
	return s
}

func vJustify(align string) string {
	switch align {
	case "middle":
		return "center"
	case "bottom":
		return "flex-end"
	default:
		return "flex-start"
	}
}

// writePlaceholdersAttr marks an element that opted into session
// placeholders; ui/static/placeholders.js fills only marked elements.
func writePlaceholdersAttr(b io.Writer, on bool) {
	if on {
		_, _ = io.WriteString(b, ` data-placeholders="1"`)
	}
}

func renderText(b io.Writer, d model.Deck, el model.Element, c model.TextContent) {
	_, _ = io.WriteString(b, `<div class="el el-text"`)
	writePlaceholdersAttr(b, c.Placeholders)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` style="`)
	writeElementStyle(b, el)
	_, _ = io.WriteString(b, `justify-content:`)
	_, _ = io.WriteString(b, vJustify(el.Align.V))
	_, _ = io.WriteString(b, `;"><div class="el-text-inner" style="font-size:`)
	writeEsc(b, model.ThemeFontSize(d, c.FontSize))
	_, _ = io.WriteString(b, `;`)
	if c.Color != "" {
		_, _ = io.WriteString(b, `color:`)
		writeEsc(b, c.Color)
		_, _ = io.WriteString(b, `;`)
	}
	if c.FontFamily != "" {
		writeFontFamily(b, c.FontFamily)
	}
	if c.Bold {
		_, _ = io.WriteString(b, `font-weight:700;`)
	}
	if c.Italic {
		_, _ = io.WriteString(b, `font-style:italic;`)
	}
	_, _ = io.WriteString(b, `">`)
	if c.IsPlaintext {
		_, _ = io.WriteString(b, strings.ReplaceAll(html.EscapeString(c.Markdown), "\n", "<br>"))
	} else {
		_, _ = io.WriteString(b, renderMarkdown(c.Markdown))
	}
	_, _ = io.WriteString(b, `</div></div>`)
}

func renderImage(b io.Writer, el model.Element, c model.ImageContent) {
	writeImageLike(b, "el el-image", el, c.Shape, c.Src, c.Fit)
}

// renderGIF renders the same <img> tag as renderImage but tagged with the
// el-gif class so styling can differentiate (and the editor knows the source
// element type when round-tripping).
func renderGIF(b io.Writer, el model.Element, c model.GIFContent) {
	writeImageLike(b, "el el-gif", el, c.Shape, c.Src, c.Fit)
}

// writeImageLike is the shared image/gif wrapper. Shape prefix
// (border-radius for ellipse) goes BEFORE writeElementStyle's output so
// user-authored CustomCSS (which writeElementStyle appends at the end)
// still wins per-property if the author overrides border-radius.
func writeImageLike(b io.Writer, class string, el model.Element, shape, src, fit string) {
	if fit == "" {
		fit = "contain"
	}
	_, _ = io.WriteString(b, `<div class="`)
	_, _ = io.WriteString(b, class)
	_, _ = io.WriteString(b, `"`)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` style="`)
	_, _ = io.WriteString(b, imageShapePrefix(shape))
	writeElementStyle(b, el)
	_, _ = io.WriteString(b, `"><img src="`)
	writeEsc(b, assetURL(src))
	_, _ = io.WriteString(b, `" style="width:100%;height:100%;object-fit:`)
	writeEsc(b, fit)
	_, _ = io.WriteString(b, `;display:block;"></div>`)
}

// imageShapePrefix returns the inline-style fragment that clips an image
// element to the requested shape. Returned string ends with `;` (or is empty).
func imageShapePrefix(shape string) string {
	if shape == "ellipse" {
		return "border-radius:50%;"
	}
	return ""
}

func renderVideo(b io.Writer, el model.Element, c model.VideoContent) {
	fit := c.Fit
	if fit == "" {
		fit = "contain"
	}
	_, _ = io.WriteString(b, `<div class="el el-video"`)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` style="`)
	writeElementStyle(b, el)
	_, _ = io.WriteString(b, `"><video src="`)
	writeEsc(b, assetURL(c.Src))
	_, _ = io.WriteString(b, `"`)
	if c.Controls {
		_, _ = io.WriteString(b, ` controls`)
	}
	// Delayed autoplay handled by viewer JS; otherwise let browser handle it.
	if c.Autoplay && c.AutoplayDelay <= 0 {
		_, _ = io.WriteString(b, ` autoplay`)
	}
	if c.Autoplay && c.AutoplayDelay > 0 {
		_, _ = io.WriteString(b, ` data-autoplay-delay="`)
		writeInt(b, c.AutoplayDelay)
		_, _ = io.WriteString(b, `"`)
	}
	if c.Loop {
		_, _ = io.WriteString(b, ` loop`)
	}
	if c.Muted {
		_, _ = io.WriteString(b, ` muted`)
	}
	if c.Autoplay {
		_, _ = io.WriteString(b, ` playsinline`)
	}
	if c.Poster != "" {
		_, _ = io.WriteString(b, ` poster="`)
		writeEsc(b, assetURL(c.Poster))
		_, _ = io.WriteString(b, `"`)
	}
	_, _ = io.WriteString(b, ` style="width:100%;height:100%;object-fit:`)
	writeEsc(b, fit)
	_, _ = io.WriteString(b, `;display:block;background:#000"></video></div>`)
}

// audioDisplay resolves the effective display mode for an audio element,
// honoring the legacy Hidden flag for back-compat with older decks.
func audioDisplay(c model.AudioContent) string {
	if c.Hidden {
		return "invisible"
	}
	switch c.Display {
	case "button", "icon", "invisible":
		return c.Display
	default:
		return "bar"
	}
}

func renderAudio(b io.Writer, el model.Element, c model.AudioContent) {
	mode := audioDisplay(c)
	_, _ = io.WriteString(b, `<div class="el el-audio"`)
	if c.Restart {
		_, _ = io.WriteString(b, ` data-restart="1"`)
	}
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` style="`)
	writeElementStyle(b, el)
	if mode == "invisible" {
		_, _ = io.WriteString(b, `display:none;`)
	}
	_, _ = io.WriteString(b, `">`)

	if mode == "button" || mode == "icon" {
		// Custom click target; audio stays in DOM (0x0) so JS can reach it.
		_, _ = io.WriteString(b, `<div class="audio-widget audio-widget-`)
		_, _ = io.WriteString(b, mode)
		_, _ = io.WriteString(b, `" data-state="paused">`)
	}

	_, _ = io.WriteString(b, `<audio src="`)
	writeEsc(b, assetURL(c.Src))
	_, _ = io.WriteString(b, `"`)
	// Native bar only for "bar" mode; other modes use custom widgets.
	if mode == "bar" {
		// Default controls on if nothing else would make audio audible/visible.
		if c.Controls || (!c.Autoplay && !c.Loop) {
			_, _ = io.WriteString(b, ` controls`)
		}
	}
	// Delayed autoplay: see renderVideo.
	if c.Autoplay && c.AutoplayDelay <= 0 {
		_, _ = io.WriteString(b, ` autoplay`)
	}
	if c.Autoplay && c.AutoplayDelay > 0 {
		_, _ = io.WriteString(b, ` data-autoplay-delay="`)
		writeInt(b, c.AutoplayDelay)
		_, _ = io.WriteString(b, `"`)
	}
	if c.Loop {
		_, _ = io.WriteString(b, ` loop`)
	}
	if c.Muted {
		_, _ = io.WriteString(b, ` muted`)
	}
	if c.AutoplayVar != "" {
		_, _ = io.WriteString(b, ` data-autoplay-var="`)
		writeEsc(b, c.AutoplayVar)
		_, _ = io.WriteString(b, `"`)
	}

	if mode == "button" || mode == "icon" {
		_, _ = io.WriteString(b, ` style="width:0;height:0;display:none"></audio></div></div>`)
	} else {
		_, _ = io.WriteString(b, ` style="width:100%;height:100%;display:block"></audio></div>`)
	}
}

// ttsDisplay resolves the effective display mode for a TTS element. Unlike
// audio, there is no "bar" mode — SpeechSynthesis has no native UI.
func ttsDisplay(c model.TTSContent) string {
	switch c.Display {
	case "icon", "invisible":
		return c.Display
	default:
		return "button"
	}
}

// renderTTS emits a wrapper that the viewer's wireTTSWidgets() picks up.
// The text and all utterance params travel as data attributes; the viewer
// constructs a SpeechSynthesisUtterance from them on play.
func renderTTS(b io.Writer, el model.Element, c model.TTSContent) {
	mode := ttsDisplay(c)

	_, _ = io.WriteString(b, `<div class="el el-tts"`)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` style="`)
	writeElementStyle(b, el)
	if mode == "invisible" {
		_, _ = io.WriteString(b, `display:none;`)
	}
	_, _ = io.WriteString(b, `"><div class="tts-widget tts-widget-`)
	_, _ = io.WriteString(b, mode)
	_, _ = io.WriteString(b, `" data-state="paused" data-tts-text="`)
	writeEsc(b, c.Text)
	_, _ = io.WriteString(b, `"`)
	if c.Voice != "" {
		_, _ = io.WriteString(b, ` data-tts-voice="`)
		writeEsc(b, c.Voice)
		_, _ = io.WriteString(b, `"`)
	}
	if c.Lang != "" {
		_, _ = io.WriteString(b, ` data-tts-lang="`)
		writeEsc(b, c.Lang)
		_, _ = io.WriteString(b, `"`)
	}
	if c.Rate > 0 {
		_, _ = io.WriteString(b, ` data-tts-rate="`)
		writeFloat(b, c.Rate)
		_, _ = io.WriteString(b, `"`)
	}
	if c.Pitch > 0 {
		_, _ = io.WriteString(b, ` data-tts-pitch="`)
		writeFloat(b, c.Pitch)
		_, _ = io.WriteString(b, `"`)
	}
	if c.Volume > 0 {
		_, _ = io.WriteString(b, ` data-tts-volume="`)
		writeFloat(b, c.Volume)
		_, _ = io.WriteString(b, `"`)
	}
	if c.Autoplay {
		if c.AutoplayDelay > 0 {
			_, _ = io.WriteString(b, ` data-tts-autoplay-delay="`)
			writeInt(b, c.AutoplayDelay)
			_, _ = io.WriteString(b, `"`)
		} else {
			_, _ = io.WriteString(b, ` data-tts-autoplay="1"`)
		}
	}
	if c.Loop {
		_, _ = io.WriteString(b, ` data-tts-loop="1"`)
	}
	_, _ = io.WriteString(b, `></div></div>`)
}

// shapePolygons maps a shape name to a viewBox="0 0 100 100" polygon points string.
// Shapes that aren't polygons (rect, ellipse, line, heart) are handled separately.
var shapePolygons = map[string]string{
	"triangle":      "50,0 100,100 0,100",
	"diamond":       "50,0 100,50 50,100 0,50",
	"pentagon":      "50,0 100,38 82,100 18,100 0,38",
	"hexagon":       "25,0 75,0 100,50 75,100 25,100 0,50",
	"octagon":       "30,0 70,0 100,30 100,70 70,100 30,100 0,70 0,30",
	"star":          "50,0 61,35 98,35 68,57 79,91 50,70 21,91 32,57 2,35 39,35",
	"arrow-right":   "0,30 60,30 60,10 100,50 60,90 60,70 0,70",
	"arrow-left":    "100,30 40,30 40,10 0,50 40,90 40,70 100,70",
	"arrow-up":      "30,100 30,40 10,40 50,0 90,40 70,40 70,100",
	"arrow-down":    "30,0 30,60 10,60 50,100 90,60 70,60 70,0",
	"parallelogram": "20,0 100,0 80,100 0,100",
	"trapezoid":     "20,0 80,0 100,100 0,100",
	"cross":         "35,0 65,0 65,35 100,35 100,65 65,65 65,100 35,100 35,65 0,65 0,35 35,35",
	"chevron-right": "0,0 50,0 100,50 50,100 0,100 50,50",
}

// heartPath is a heart shape rendered in viewBox="0 0 100 100".
const heartPath = "M50,90 C50,90 10,60 10,35 C10,18 22,8 35,8 C42,8 47,12 50,18 C53,12 58,8 65,8 C78,8 90,18 90,35 C90,60 50,90 50,90 Z"

// writeLineMarker writes an SVG arrowhead <marker>. Sized in strokeWidth units
// so it scales with the line weight; mirrors fillLine() in editor.js.
func writeLineMarker(b io.Writer, id, orient, stroke string) {
	fmt.Fprintf(b, `<marker id="%s" markerWidth="4" markerHeight="4" refX="3.5" refY="2" orient="%s" markerUnits="strokeWidth"><path d="M0,0 L4,2 L0,4 z" fill="%s"/></marker>`,
		id, orient, html.EscapeString(stroke))
}

//revive:disable-next-line:function-length
func renderShape(b io.Writer, el model.Element, c model.ShapeContent) {
	_, _ = io.WriteString(b, `<div class="el el-shape"`)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` style="`)
	writeElementStyle(b, el)
	_, _ = io.WriteString(b, `">`)
	stroke := orDef(c.Stroke, "none")
	// fillAttr: pattern url for image fill, else solid color. defs holds any pattern.
	fillAttr, defs := shapeFillAttr(el.ID, c)
	// Polygons use viewBox 0 0 100 100; ellipse/rect use pixel dims.
	switch c.Shape {
	case "ellipse":
		_, _ = io.WriteString(b, `<svg width="100%" height="100%" preserveAspectRatio="none">`)
		_, _ = io.WriteString(b, defs)
		_, _ = io.WriteString(b, `<ellipse cx="50%" cy="50%" rx="50%" ry="50%" fill="`)
		writeEsc(b, fillAttr)
		_, _ = io.WriteString(b, `" stroke="`)
		writeEsc(b, stroke)
		_, _ = io.WriteString(b, `" stroke-width="`)
		writeInt(b, c.StrokeWidth)
		_, _ = io.WriteString(b, `"/></svg>`)
	case "line":
		// 1-D line drawn between its two endpoints. Local coords = endpoint −
		// box origin; the editor bakes the padded bounding box into
		// Position/Size and resolves any bindings before saving, so we just
		// draw. Image/fill have no meaning (no interior area).
		if c.From != nil && c.To != nil {
			x1 := c.From.X - float64(el.Position.X)
			y1 := c.From.Y - float64(el.Position.Y)
			x2 := c.To.X - float64(el.Position.X)
			y2 := c.To.Y - float64(el.Position.Y)
			sw := orInt(c.StrokeWidth, 6)
			strokeC := orDef(c.Stroke, "#000")
			mid := html.EscapeString(el.ID)
			fmt.Fprintf(b, `<svg width="100%%" height="100%%" viewBox="0 0 %d %d" preserveAspectRatio="none" style="overflow:visible">`, el.Size.W, el.Size.H)
			if c.StartArrow || c.EndArrow {
				_, _ = io.WriteString(b, `<defs>`)
				if c.StartArrow {
					writeLineMarker(b, "ln-"+mid+"-s", "auto-start-reverse", strokeC)
				}
				if c.EndArrow {
					writeLineMarker(b, "ln-"+mid+"-e", "auto", strokeC)
				}
				_, _ = io.WriteString(b, `</defs>`)
			}
			fmt.Fprintf(b, `<line x1="%g" y1="%g" x2="%g" y2="%g" stroke="%s" stroke-width="%d" stroke-linecap="round"`,
				x1, y1, x2, y2, html.EscapeString(strokeC), sw)
			if c.StartArrow {
				fmt.Fprintf(b, ` marker-start="url(#ln-%s-s)"`, mid)
			}
			if c.EndArrow {
				fmt.Fprintf(b, ` marker-end="url(#ln-%s-e)"`, mid)
			}
			_, _ = io.WriteString(b, `/></svg>`)
		}
	case "heart":
		_, _ = io.WriteString(b, `<svg width="100%" height="100%" viewBox="0 0 100 100" preserveAspectRatio="none">`)
		_, _ = io.WriteString(b, defs)
		_, _ = io.WriteString(b, `<path d="`)
		_, _ = io.WriteString(b, heartPath)
		_, _ = io.WriteString(b, `" fill="`)
		writeEsc(b, fillAttr)
		_, _ = io.WriteString(b, `" stroke="`)
		writeEsc(b, stroke)
		_, _ = io.WriteString(b, `" stroke-width="`)
		writeInt(b, c.StrokeWidth)
		_, _ = io.WriteString(b, `"/></svg>`)
	default:
		if pts, ok := shapePolygons[c.Shape]; ok {
			_, _ = io.WriteString(b, `<svg width="100%" height="100%" viewBox="0 0 100 100" preserveAspectRatio="none">`)
			_, _ = io.WriteString(b, defs)
			_, _ = io.WriteString(b, `<polygon points="`)
			_, _ = io.WriteString(b, pts)
			_, _ = io.WriteString(b, `" fill="`)
			writeEsc(b, fillAttr)
			_, _ = io.WriteString(b, `" stroke="`)
			writeEsc(b, stroke)
			_, _ = io.WriteString(b, `" stroke-width="`)
			writeInt(b, c.StrokeWidth)
			_, _ = io.WriteString(b, `"/></svg>`)
		} else {
			_, _ = io.WriteString(b, `<svg width="100%" height="100%" preserveAspectRatio="none">`)
			_, _ = io.WriteString(b, defs)
			_, _ = io.WriteString(b, `<rect x="0" y="0" width="100%" height="100%" rx="`)
			writeInt(b, c.Radius)
			_, _ = io.WriteString(b, `" ry="`)
			writeInt(b, c.Radius)
			_, _ = io.WriteString(b, `" fill="`)
			writeEsc(b, fillAttr)
			_, _ = io.WriteString(b, `" stroke="`)
			writeEsc(b, stroke)
			_, _ = io.WriteString(b, `" stroke-width="`)
			writeInt(b, c.StrokeWidth)
			_, _ = io.WriteString(b, `"/></svg>`)
		}
	}
	_, _ = io.WriteString(b, `</div>`)
}

// shapeFillAttr returns (fillAttr, defs) for a shape:
//   - if c.Image is non-empty, fillAttr is `url(#pat-<elID>)` and defs is a
//     <defs> block with a <pattern> wrapping an <image>. patternUnits is
//     objectBoundingBox so the pattern fills the bounding box of whatever
//     element it's applied to (works for both pixel and viewBox-relative
//     shapes without per-shape sizing math).
//   - otherwise fillAttr is the escaped solid fill color and defs is empty.
//
// The image's preserveAspectRatio mirrors the ImageContent fit semantics:
// "contain" → xMidYMid meet (letterboxed); anything else (default "cover")
// → xMidYMid slice (cropped). This matches what authors expect when they
// pick a Fit on the inspector.
func shapeFillAttr(elID string, c model.ShapeContent) (fillAttr, defs string) {
	if c.Image == "" {
		return html.EscapeString(orDef(c.Fill, "#cccccc")), ""
	}
	// Process-wide counter prevents pattern ID collisions across slides in print.
	patID := fmt.Sprintf("pat-%s-%d", html.EscapeString(elID), shapePatternSeq.Add(1))
	preserve := "xMidYMid slice"
	if c.ImageFit == "contain" {
		preserve = "xMidYMid meet"
	}
	defs = fmt.Sprintf(
		`<defs><pattern id="%s" patternUnits="objectBoundingBox" patternContentUnits="objectBoundingBox" width="1" height="1">`+
			`<image href="%s" x="0" y="0" width="1" height="1" preserveAspectRatio="%s"/></pattern></defs>`,
		patID, html.EscapeString(assetURL(c.Image)), preserve,
	)
	return "url(#" + patID + ")", defs
}

// sanitizeThemeName trims a theme name to characters that are safe in a CSS
// class and a static-asset filename ([a-zA-Z0-9_-]). Anything else is dropped.
// The resulting class is matched both server-side (HTML) and client-side
// (scoped-loader's regex), so they must agree on the allowed character set.
func sanitizeThemeName(s string) string {
	var out strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '-', r == '_':
			out.WriteRune(r)
		}
	}
	return out.String()
}

//revive:disable-next-line:function-length
func renderCode(b io.Writer, d model.Deck, el model.Element, c model.CodeContent) {
	lang := c.Language
	if lang == "" {
		lang = "plaintext"
	}

	source := c.Source
	if c.Dynamic && c.File != "" {
		if c.FromContext != "" {
			// Bound to a named shared tmp context. Empty pre-run is normal — the
			// terminal that populates the context broadcasts on finish and the
			// client refreshes via /api/code/context-file then.
			if d.TmpContextReader != nil {
				content, err := d.TmpContextReader(c.FromContext, c.File)
				if err == nil {
					source = sliceLineWindow(content, c.StartLine-1, c.Lines)
				} else {
					source = ""
				}
			} else {
				source = ""
			}
		} else if c.FromTerminalID != "" {
			// Bound to a terminal's tmp dir. Empty pre-clone is normal — the
			// client polls /api/code/terminal-file and fills in once a useTmp
			// run has produced the file.
			if d.TmpFileReader != nil {
				content, err := d.TmpFileReader(d.ActiveSlideID, c.FromTerminalID, c.File)
				if err == nil {
					source = sliceLineWindow(content, c.StartLine-1, c.Lines)
				} else {
					source = ""
				}
			} else {
				source = ""
			}
		} else {
			// Reads confined to deck's assets/ via os.Root; kernel rejects escapes.
			content, err := readDynamicAsset(d.Root, c.File)
			if err == nil {
				source = sliceLineWindow(content, c.StartLine-1, c.Lines)
			} else {
				source = fmt.Sprintf("Error reading file %s: %v", c.File, err)
			}
		}
	}
	if c.Placeholders {
		source = model.ExpandDeckVars(source, d.Vars)
	}

	// Local builder: same style fragment is emitted twice when Editable.
	var preStyle strings.Builder
	bg := c.Background
	if bg != "" {
		preStyle.WriteString("background:")
		writeEsc(&preStyle, bg)
		preStyle.WriteString(";")
		if bg == "#f8f9fa" || bg == "#ffffff" || bg == "transparent" {
			preStyle.WriteString("color:#24292e;")
		} else {
			preStyle.WriteString("color:#f0f0f0;")
		}
	}

	preStyle.WriteString("font-size:")
	writeEsc(&preStyle, model.ThemeFontSize(d, c.FontSize))
	preStyle.WriteString(";")
	if c.FontFamily != "" {
		writeFontFamily(&preStyle, c.FontFamily)
	}

	// Override Prism CSS to prevent scrollbars.
	preStyle.WriteString("margin:0;width:100%;height:100%;padding:16px;box-sizing:border-box;overflow:auto;")

	// Re-assert text-align: Prism beats parent inheritance on pre[class*="language-"].
	switch el.Align.H {
	case "center":
		preStyle.WriteString("text-align:center;")
	case "right":
		preStyle.WriteString("text-align:right;")
	default:
		preStyle.WriteString("text-align:left;")
	}

	// Only emit scope class when it differs from deck theme.
	_, _ = io.WriteString(b, `<div class="el el-code`)
	if c.Theme != "" && c.Theme != d.Theme.CodeTheme {
		_, _ = io.WriteString(b, ` code-theme-`)
		_, _ = io.WriteString(b, sanitizeThemeName(c.Theme))
	}
	_, _ = io.WriteString(b, `"`)
	writePlaceholdersAttr(b, c.Placeholders)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` data-file="`)
	writeEsc(b, c.File)
	_, _ = io.WriteString(b, `" data-start-line="`)
	writeInt(b, c.StartLine)
	_, _ = io.WriteString(b, `" data-lines="`)
	writeInt(b, c.Lines)
	_, _ = io.WriteString(b, `"`)
	if c.Dynamic {
		_, _ = io.WriteString(b, ` data-dynamic="1"`)
	}
	if c.Editable {
		_, _ = io.WriteString(b, ` data-editable="1"`)
	}
	if c.Copy {
		_, _ = io.WriteString(b, ` data-copy="1"`)
	}
	if c.ScrollToEnd {
		_, _ = io.WriteString(b, ` data-scroll-end="1"`)
	}
	if c.FromTerminalID != "" {
		_, _ = io.WriteString(b, ` data-from-terminal-id="`)
		writeEsc(b, c.FromTerminalID)
		_, _ = io.WriteString(b, `"`)
	}
	if c.FromContext != "" {
		_, _ = io.WriteString(b, ` data-from-context="`)
		writeEsc(b, c.FromContext)
		_, _ = io.WriteString(b, `"`)
	}
	_, _ = io.WriteString(b, ` style="`)
	writeElementStyle(b, el)
	_, _ = io.WriteString(b, `">`)
	scrollCls := scrollHideClasses(c.HideScrollbarX, c.HideScrollbarY)
	writePreClass := func() {
		if scrollCls == "" {
			return
		}
		_, _ = io.WriteString(b, ` class="`)
		_, _ = io.WriteString(b, strings.TrimSpace(scrollCls))
		_, _ = io.WriteString(b, `"`)
	}
	if c.Editable {
		// Stack pre and textarea, show one at a time to avoid glyph alignment issues.
		_, _ = io.WriteString(b, `<div class="el-code-edit-wrap" style="position:relative;width:100%;height:100%;"><pre`)
		writePreClass()
		_, _ = io.WriteString(b, ` style="`)
		_, _ = io.WriteString(b, preStyle.String())
		_, _ = io.WriteString(b, `position:absolute;inset:0;cursor:text;"><code class="language-`)
		writeEsc(b, lang)
		_, _ = io.WriteString(b, `">`)
		writeEsc(b, source)
		_, _ = io.WriteString(b, `</code></pre><textarea class="el-code-edit language-`)
		writeEsc(b, lang)
		_, _ = io.WriteString(b, scrollCls)
		_, _ = io.WriteString(b, `" spellcheck="false" wrap="off" style="`)
		_, _ = io.WriteString(b, preStyle.String())
		_, _ = io.WriteString(b, `position:absolute;inset:0;border:0;outline:none;resize:none;display:none;white-space:pre;tab-size:4;">`)
		writeEsc(b, source)
		_, _ = io.WriteString(b, `</textarea></div>`)
	} else {
		_, _ = io.WriteString(b, `<pre`)
		writePreClass()
		_, _ = io.WriteString(b, ` style="`)
		_, _ = io.WriteString(b, preStyle.String())
		_, _ = io.WriteString(b, `"><code class="language-`)
		writeEsc(b, lang)
		_, _ = io.WriteString(b, `">`)
		writeEsc(b, source)
		_, _ = io.WriteString(b, `</code></pre>`)
	}
	if c.Copy {
		_, _ = io.WriteString(b, `<button type="button" class="el-code-copy" aria-label="Copy code">Copy</button>`)
	}
	_, _ = io.WriteString(b, `</div>`)
}

//revive:disable-next-line:function-length,cognitive-complexity
func renderTable(b io.Writer, d model.Deck, el model.Element, c model.TableContent) {
	border := model.TableBorder{}
	if c.Border != nil {
		border = *c.Border
	}
	pad := max(c.CellPadding, 0)
	_, _ = io.WriteString(b, `<div class="el el-table"`)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` style="`)
	writeElementStyle(b, el)
	_, _ = io.WriteString(b, `"><table style="width:100%;height:100%;border-collapse:collapse;table-layout:fixed;font-size:`)
	writeEsc(b, model.ThemeFontSize(d, c.FontSize))
	_, _ = io.WriteString(b, `;`)
	if c.FontFamily != "" {
		writeFontFamily(b, c.FontFamily)
	}
	if c.Color != "" {
		_, _ = io.WriteString(b, `color:`)
		writeEsc(b, c.Color)
		_, _ = io.WriteString(b, `;`)
	}
	_, _ = io.WriteString(b, `">`)

	// Column widths via colgroup; nil/zero falls back to auto.
	if len(c.Columns) > 0 {
		_, _ = io.WriteString(b, `<colgroup>`)
		for _, col := range c.Columns {
			if col.Width != nil && *col.Width > 0 {
				_, _ = io.WriteString(b, `<col style="width:`)
				writeInt(b, *col.Width)
				_, _ = io.WriteString(b, `px">`)
			} else {
				_, _ = io.WriteString(b, `<col>`)
			}
		}
		_, _ = io.WriteString(b, `</colgroup>`)
	}

	// Pre-compose border/padding fragments once so per-cell emission is one WriteString.
	var cellBorder, cellPad strings.Builder
	if border.Width > 0 {
		cellBorder.WriteString("border:")
		writeInt(&cellBorder, border.Width)
		cellBorder.WriteString("px solid ")
		writeEsc(&cellBorder, orDef(border.Color, "#cccccc"))
		cellBorder.WriteString(";")
	}
	cellPad.WriteString("padding:")
	writeInt(&cellPad, pad)
	cellPad.WriteString("px;")
	cellBorderStr := cellBorder.String()
	cellPadStr := cellPad.String()

	// Element-level Align is the default; per-cell Align overrides.
	tableHAlign := "left"
	switch el.Align.H {
	case "center":
		tableHAlign = "center"
	case "right":
		tableHAlign = "right"
	}
	tableVAlign := "top"
	switch el.Align.V {
	case "middle":
		tableVAlign = "middle"
	case "bottom":
		tableVAlign = "bottom"
	}

	for ri, row := range c.Rows {
		isHeader := c.HeaderRow && ri == 0
		if row.Height != nil && *row.Height > 0 {
			_, _ = io.WriteString(b, `<tr style="height:`)
			writeInt(b, *row.Height)
			_, _ = io.WriteString(b, `px">`)
		} else {
			_, _ = io.WriteString(b, `<tr>`)
		}
		for _, cell := range row.Cells {
			tag := "td"
			if isHeader {
				tag = "th"
			}

			if cell.IsContainerCell() {
				// Inner div is the positioned ancestor for absolute children
				// (TDs are unreliable for positioning).
				_, _ = io.WriteString(b, `<`)
				_, _ = io.WriteString(b, tag)
				_, _ = io.WriteString(b, ` style="`)
				_, _ = io.WriteString(b, cellBorderStr)
				_, _ = io.WriteString(b, `padding:0;vertical-align:top;overflow:hidden;`)
				if cell.Background != "" {
					_, _ = io.WriteString(b, `background:`)
					writeEsc(b, cell.Background)
					_, _ = io.WriteString(b, `;`)
				}
				clip := true
				if cell.ClipOverflow != nil {
					clip = *cell.ClipOverflow
				}
				innerOverflow := "hidden"
				if !clip {
					innerOverflow = "visible"
				}
				_, _ = io.WriteString(b, `"><div class="el-table-cell-container" style="position:relative;width:100%;height:100%;overflow:`)
				_, _ = io.WriteString(b, innerOverflow)
				_, _ = io.WriteString(b, `;">`)
				for _, child := range cell.Elements {
					if child.Type == "container" || child.Type == "table" {
						continue // defensive: validator should reject these
					}
					renderElement(b, d, prepareElement(child))
				}
				_, _ = io.WriteString(b, `</div></`)
				_, _ = io.WriteString(b, tag)
				_, _ = io.WriteString(b, `>`)
				continue
			}

			// Markdown cell.
			align := cell.Align
			switch align {
			case "left", "center", "right":
			default:
				align = tableHAlign
			}
			vAlign := tableVAlign
			switch cell.VAlign {
			case "top":
				vAlign = "top"
			case "middle":
				vAlign = "middle"
			case "bottom":
				vAlign = "bottom"
			}
			_, _ = io.WriteString(b, `<`)
			_, _ = io.WriteString(b, tag)
			_, _ = io.WriteString(b, ` style="`)
			_, _ = io.WriteString(b, cellBorderStr)
			_, _ = io.WriteString(b, cellPadStr)
			_, _ = io.WriteString(b, `vertical-align:`)
			_, _ = io.WriteString(b, vAlign)
			_, _ = io.WriteString(b, `;text-align:`)
			_, _ = io.WriteString(b, align)
			_, _ = io.WriteString(b, `;overflow:hidden;word-wrap:break-word;`)
			if cell.Color != "" {
				_, _ = io.WriteString(b, `color:`)
				writeEsc(b, cell.Color)
				_, _ = io.WriteString(b, `;`)
			}
			if cell.Background != "" {
				_, _ = io.WriteString(b, `background:`)
				writeEsc(b, cell.Background)
				_, _ = io.WriteString(b, `;`)
			}
			if cell.FontSize != "" {
				_, _ = io.WriteString(b, `font-size:`)
				writeEsc(b, cell.FontSize)
				_, _ = io.WriteString(b, `;`)
			}
			if cell.FontFamily != "" {
				writeFontFamily(b, cell.FontFamily)
			}
			if isHeader {
				_, _ = io.WriteString(b, `font-weight:700;`)
			}
			_, _ = io.WriteString(b, `">`)
			_, _ = io.WriteString(b, renderMarkdown(cell.Markdown))
			_, _ = io.WriteString(b, `</`)
			_, _ = io.WriteString(b, tag)
			_, _ = io.WriteString(b, `>`)
		}
		_, _ = io.WriteString(b, `</tr>`)
	}

	_, _ = io.WriteString(b, `</table></div>`)
}

func renderContainer(b io.Writer, d model.Deck, de decodedElement, c model.ContainerContent) {
	el := de.el
	// Inline style fragments instead of writeElementStyle to avoid flex/text-align
	// inheritance leaking into child text.
	_, _ = io.WriteString(b, `<div class="el el-container"`)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` style="position:absolute;left:`)
	writeInt(b, el.Position.X)
	_, _ = io.WriteString(b, `px;top:`)
	writeInt(b, el.Position.Y)
	_, _ = io.WriteString(b, `px;width:`)
	writeInt(b, el.Size.W)
	_, _ = io.WriteString(b, `px;height:`)
	writeInt(b, el.Size.H)
	_, _ = io.WriteString(b, `px;z-index:`)
	writeInt(b, el.Z)
	_, _ = io.WriteString(b, `;transform:rotate(`)
	writeInt(b, el.Transform.Rotate)
	_, _ = io.WriteString(b, `deg) scale(`)
	sx, sy := el.Transform.Scale.X, el.Transform.Scale.Y
	if sx == 0 {
		sx = 1
	}
	if sy == 0 {
		sy = 1
	}
	writeFloat(b, sx)
	_, _ = io.WriteString(b, `,`)
	writeFloat(b, sy)
	_, _ = io.WriteString(b, `) skew(`)
	writeInt(b, el.Transform.Skew.X)
	_, _ = io.WriteString(b, `deg,`)
	writeInt(b, el.Transform.Skew.Y)
	_, _ = io.WriteString(b, `deg);transform-origin:center center;`)
	if el.Opacity != nil {
		_, _ = io.WriteString(b, `opacity:`)
		writeFloat(b, *el.Opacity)
		_, _ = io.WriteString(b, `;`)
	}
	clip := true
	if c.ClipOverflow != nil {
		clip = *c.ClipOverflow
	}
	if clip {
		_, _ = io.WriteString(b, `overflow:hidden;`)
	}
	if c.Shape == "ellipse" {
		_, _ = io.WriteString(b, `border-radius:50%;`)
	}
	if c.Background != nil {
		if c.Background.Color != "" {
			_, _ = io.WriteString(b, `background-color:`)
			writeEsc(b, c.Background.Color)
			_, _ = io.WriteString(b, `;`)
		}
		if c.Background.Image != "" {
			_, _ = io.WriteString(b, `background-image:url('`)
			writeEsc(b, assetURL(c.Background.Image))
			_, _ = io.WriteString(b, `');background-size:cover;background-position:center;`)
		}
	}
	if css := sanitizeCustomCSS(el.CustomCSS); css != "" {
		_, _ = io.WriteString(b, css)
	}
	_, _ = io.WriteString(b, `">`)
	// Children pre-decoded by prepareElement; nested containers filtered there.
	for _, child := range de.children {
		renderElement(b, d, child)
	}
	_, _ = io.WriteString(b, `</div>`)
}

// renderChart emits a placeholder div carrying the chart's content JSON in a
// data attribute. ui/chart.js (loaded by editor / viewer / print) finds these
// on load and replaces innerHTML with rendered SVG. The Go side never
// produces SVG so there's only one chart implementation.
func renderChart(b io.Writer, el model.Element) {
	raw := el.Content
	if len(raw) == 0 {
		raw = []byte(`{"type":"bar","series":[]}`)
	}
	_, _ = io.WriteString(b, `<div class="el el-chart"`)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` data-chart="`)
	writeEsc(b, string(raw))
	_, _ = io.WriteString(b, `" style="`)
	writeElementStyle(b, el)
	_, _ = io.WriteString(b, `"><div class="el-chart-render" style="width:100%;height:100%;display:block;overflow:hidden;pointer-events:none;"></div></div>`)
}

// defaultIframeSandbox is applied when the author leaves the iframe
// element's Sandbox field empty. Mirrored in editor.js fillIframe — keep
// the two strings identical.
const defaultIframeSandbox = "allow-scripts allow-same-origin allow-forms allow-popups allow-presentation"

// renderIframe writes the new external-URL frame. The three RenderAs
// variants (iframe / object / embed) only differ in tag and which
// attributes apply, so we pick the right shape here. Empty URL emits a
// placeholder div so the editor still shows a visible block while the
// author is mid-edit.
func renderIframe(b io.Writer, el model.Element, c model.IframeContent) {
	_, _ = io.WriteString(b, `<div class="el el-iframe"`)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` style="`)
	writeElementStyle(b, el)
	_, _ = io.WriteString(b, `">`)
	if strings.TrimSpace(c.URL) == "" {
		_, _ = io.WriteString(b, `<div style="width:100%;height:100%;display:flex;align-items:center;justify-content:center;color:#888;background:#1a1a1a;font:14px system-ui;">No URL set</div></div>`)
		return
	}
	const innerStyle = `width:100%;height:100%;border:0;`
	switch strings.ToLower(strings.TrimSpace(c.RenderAs)) {
	case "object":
		// <object> shows inner fallback on load failure.
		_, _ = io.WriteString(b, `<object data="`)
		writeEsc(b, safeFrameURL(c.URL))
		_, _ = io.WriteString(b, `"`)
		if t := strings.TrimSpace(c.Type); t != "" {
			_, _ = io.WriteString(b, ` type="`)
			writeEsc(b, t)
			_, _ = io.WriteString(b, `"`)
		}
		_, _ = io.WriteString(b, ` style="`)
		_, _ = io.WriteString(b, innerStyle)
		_, _ = io.WriteString(b, `"><div style="padding:12px;color:#aaa;">Could not display <a href="`)
		writeEsc(b, safeLinkURL(c.URL))
		_, _ = io.WriteString(b, `" style="color:#7ab;">this content</a></div></object>`)
	case "embed":
		_, _ = io.WriteString(b, `<embed src="`)
		writeEsc(b, safeFrameURL(c.URL))
		_, _ = io.WriteString(b, `"`)
		if t := strings.TrimSpace(c.Type); t != "" {
			_, _ = io.WriteString(b, ` type="`)
			writeEsc(b, t)
			_, _ = io.WriteString(b, `"`)
		}
		_, _ = io.WriteString(b, ` style="`)
		_, _ = io.WriteString(b, innerStyle)
		_, _ = io.WriteString(b, `">`)
	default:
		// iframe: a restrictive-but-compatible sandbox is emitted by default —
		// wide enough that common embeds (YouTube, Google Docs) just work,
		// while blocking top-navigation, downloads, and modal abuse from an
		// author-supplied page (which also renders inside the sandboxless
		// headless export browser). Authors can widen or tighten it with the
		// element's Sandbox field, or set "none" to drop the attribute.
		_, _ = io.WriteString(b, `<iframe src="`)
		writeEsc(b, safeFrameURL(c.URL))
		_, _ = io.WriteString(b, `"`)
		sb := strings.TrimSpace(c.Sandbox)
		if sb == "" {
			sb = defaultIframeSandbox
		}
		if !strings.EqualFold(sb, "none") {
			_, _ = io.WriteString(b, ` sandbox="`)
			writeEsc(b, sb)
			_, _ = io.WriteString(b, `"`)
		}
		if c.AllowFullscreen {
			_, _ = io.WriteString(b, ` allowfullscreen`)
		}
		if rp := strings.TrimSpace(c.ReferrerPolicy); rp != "" {
			_, _ = io.WriteString(b, ` referrerpolicy="`)
			writeEsc(b, rp)
			_, _ = io.WriteString(b, `"`)
		}
		_, _ = io.WriteString(b, ` style="`)
		_, _ = io.WriteString(b, innerStyle)
		_, _ = io.WriteString(b, `"></iframe>`)
	}
	_, _ = io.WriteString(b, `</div>`)
}

// renderMath emits a placeholder div the client populates with KaTeX.
// The TeX source lives in a hidden inner div so it survives a copy/
// paste of the rendered output and is reachable by the client renderer
// without an extra dataset attribute (matches the mermaid pattern). The
// data-display-mode flag tells the client whether to call katex.render
// with displayMode:true (block) or false (inline).
//
// Honors the element-level Align.H (via text-align inherited from the
// wrapper) and Align.V (via justify-content on the column flex), so
// the math sits where the author placed it. FontSize / Color / Background
// from MathContent cascade through CSS — KaTeX's own glyphs pick up
// font-size and color from their container.
func renderMath(b io.Writer, d model.Deck, el model.Element, c model.MathContent) {
	_, _ = io.WriteString(b, `<div class="el el-math"`)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` data-engine-version="`)
	writeEsc(b, c.EngineVersion)
	_, _ = io.WriteString(b, `" data-display-mode="`)
	if c.DisplayMode {
		_, _ = io.WriteString(b, `1`)
	} else {
		_, _ = io.WriteString(b, `0`)
	}
	_, _ = io.WriteString(b, `" style="`)
	writeElementStyle(b, el)
	// KaTeX inherits font-size; single declaration sizes whole equation.
	_, _ = io.WriteString(b, `font-size:`)
	writeEsc(b, model.ThemeFontSize(d, c.FontSize))
	_, _ = io.WriteString(b, `;`)
	if c.Color != "" {
		_, _ = io.WriteString(b, `color:`)
		writeEsc(b, c.Color)
		_, _ = io.WriteString(b, `;`)
	}
	if c.Background != "" {
		_, _ = io.WriteString(b, `background:`)
		writeEsc(b, c.Background)
		_, _ = io.WriteString(b, `;`)
	}
	_, _ = io.WriteString(b, `justify-content:`)
	_, _ = io.WriteString(b, vJustify(el.Align.V))
	_, _ = io.WriteString(b, `;"><div class="el-math-source" style="display:none">`)
	writeEsc(b, c.LaTeX)
	_, _ = io.WriteString(b, `</div><div class="el-math-render" style="width:100%;overflow:hidden;"></div></div>`)
}

func renderEmbed(b io.Writer, el model.Element, c model.EmbedContent) {
	_, _ = io.WriteString(b, `<div class="el el-embed"`)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` style="`)
	writeElementStyle(b, el)
	_, _ = io.WriteString(b, `"><iframe sandbox srcdoc="`)
	writeEsc(b, c.HTML)
	_, _ = io.WriteString(b, `" style="width:100%;height:100%;border:0;"></iframe></div>`)
}

func renderMermaid(b io.Writer, d model.Deck, el model.Element, c model.MermaidContent) {
	theme, look, layout := model.MermaidOptions(d, c)
	_, _ = io.WriteString(b, `<div class="el el-mermaid"`)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` data-mermaid-theme="`)
	writeEsc(b, theme)
	if look != "" {
		_, _ = io.WriteString(b, `" data-mermaid-look="`)
		writeEsc(b, look)
	}
	if layout != "" {
		_, _ = io.WriteString(b, `" data-mermaid-layout="`)
		writeEsc(b, layout)
	}
	// The engine version the source was written for ("" = before tracking),
	// so after a mermaid bump the page says what each diagram targeted.
	_, _ = io.WriteString(b, `" data-engine-version="`)
	writeEsc(b, c.EngineVersion)
	_, _ = io.WriteString(b, `" style="`)
	writeElementStyle(b, el)
	if c.Background != "" {
		_, _ = io.WriteString(b, `background:`)
		writeEsc(b, c.Background)
		_, _ = io.WriteString(b, `;`)
	}
	_, _ = io.WriteString(b, `"><div class="el-mermaid-source" style="display:none">`)
	writeEsc(b, c.Source)
	_, _ = io.WriteString(b, `</div><div class="el-mermaid-render" style="width:100%;height:100%;display:flex;align-items:center;justify-content:center;overflow:hidden;"></div></div>`)
}

func renderQRCode(b io.Writer, el model.Element, c model.QRCodeContent) {
	ec := c.ErrorCorrection
	switch ec {
	case "L", "M", "Q", "H":
	default:
		ec = "M"
	}
	bg := orDef(c.Background, "#ffffff")
	fg := orDef(c.Foreground, "#000000")
	margin := c.Margin
	if margin <= 0 {
		margin = 1
	}
	_, _ = io.WriteString(b, `<div class="el el-qrcode"`)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` data-text="`)
	writeEsc(b, c.Text)
	_, _ = io.WriteString(b, `" data-ec="`)
	_, _ = io.WriteString(b, ec)
	_, _ = io.WriteString(b, `" data-bg="`)
	writeEsc(b, bg)
	_, _ = io.WriteString(b, `" data-fg="`)
	writeEsc(b, fg)
	_, _ = io.WriteString(b, `" data-margin="`)
	writeInt(b, margin)
	_, _ = io.WriteString(b, `" style="`)
	writeElementStyle(b, el)
	_, _ = io.WriteString(b, `background:`)
	writeEsc(b, bg)
	_, _ = io.WriteString(b, `;"><div class="el-qrcode-render" style="width:100%;height:100%;display:flex;align-items:center;justify-content:center;overflow:hidden;"></div></div>`)
}

func renderURL(b io.Writer, d model.Deck, el model.Element, c model.URLContent) {
	_, _ = io.WriteString(b, `<div class="el el-url"`)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` style="`)
	writeElementStyle(b, el)
	_, _ = io.WriteString(b, `justify-content:`)
	_, _ = io.WriteString(b, vJustify(el.Align.V))
	_, _ = io.WriteString(b, `;"><a href="`)
	writeEsc(b, safeLinkURL(c.URL))
	_, _ = io.WriteString(b, `" target="_blank" rel="noopener noreferrer" class="el-text-inner" style="font-size:`)
	writeEsc(b, model.ThemeFontSize(d, c.FontSize))
	_, _ = io.WriteString(b, `;`)
	if c.Color != "" {
		_, _ = io.WriteString(b, `color:`)
		writeEsc(b, c.Color)
		_, _ = io.WriteString(b, `;`)
	}
	if c.FontFamily != "" {
		writeFontFamily(b, c.FontFamily)
	}
	if c.Bold {
		_, _ = io.WriteString(b, `font-weight:700;`)
	}
	if c.Italic {
		_, _ = io.WriteString(b, `font-style:italic;`)
	}
	_, _ = io.WriteString(b, `text-decoration:underline;">`)
	_, _ = io.WriteString(b, renderInlineMarkdown(c.Text))
	_, _ = io.WriteString(b, `</a></div>`)
}

// renderInput writes the field with its initial value: print and export show
// that. The viewer swaps in the stored session value (placeholders.js).
func renderInput(b io.Writer, d model.Deck, el model.Element, c model.InputContent) {
	_, _ = io.WriteString(b, `<div class="el el-input"`)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` style="`)
	writeElementStyle(b, el)
	_, _ = io.WriteString(b, `"><input type="text" class="el-input-field" maxlength="4096" autocomplete="off" data-var="`)
	writeEsc(b, c.Var)
	if c.Remember {
		_, _ = io.WriteString(b, `" data-remember="1`)
	}
	_, _ = io.WriteString(b, `" value="`)
	writeEsc(b, c.Value)
	_, _ = io.WriteString(b, `" placeholder="`)
	writeEsc(b, c.Placeholder)
	_, _ = io.WriteString(b, `" style="width:100%;height:100%;box-sizing:border-box;padding:0 0.5em;border:1px solid currentColor;border-radius:6px;font-family:inherit;font-size:`)
	writeEsc(b, model.ThemeFontSize(d, c.FontSize))
	_, _ = io.WriteString(b, `;color:`)
	writeEsc(b, orDef(c.Color, "inherit"))
	_, _ = io.WriteString(b, `;background:`)
	writeEsc(b, orDef(c.Background, "transparent"))
	_, _ = io.WriteString(b, `;"></div>`)
}

//revive:disable-next-line:function-length
func renderTerminal(b io.Writer, d model.Deck, el model.Element, c model.TerminalContent) {
	bg := orDef(c.Background, "#1e1e1e")
	color := orDef(c.Color, "#f0f0f0")
	font := model.TerminalFontFamily(d, c.FontFamily)
	fontSize := model.TerminalFontSize(d, c.FontSize)
	prompt := orDef(c.Prompt, "$ ")

	runH := c.RunButtonH
	switch runH {
	case "left", "center", "right":
	default:
		runH = "right"
	}

	_, _ = io.WriteString(b, `<div class="el el-terminal"`)
	writePlaceholdersAttr(b, c.Placeholders)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` style="`)
	writeElementStyle(b, el)
	_, _ = io.WriteString(b, `"><div class="el-terminal-box`)
	_, _ = io.WriteString(b, scrollHideClasses(c.HideScrollbarX, c.HideScrollbarY))
	_, _ = io.WriteString(b, `" data-el-id="`)
	writeEsc(b, el.ID)
	_, _ = io.WriteString(b, `" data-cmd="`)
	writeEsc(b, c.Command)
	_, _ = io.WriteString(b, `" data-cwd="`)
	writeEsc(b, c.Cwd)
	_, _ = io.WriteString(b, `" data-run-h="`)
	_, _ = io.WriteString(b, runH)
	if c.RunButtonV == "bottom" {
		_, _ = io.WriteString(b, `" data-run-v="bottom`)
	}
	if c.RunButtonOnCode && c.CommandFromCodeID != "" {
		_, _ = io.WriteString(b, `" data-run-on-code="1`)
	}
	if d.Theme.RunLabel != "" {
		_, _ = io.WriteString(b, `" data-run-label="`)
		writeEsc(b, d.Theme.RunLabel)
	}
	if d.Theme.StopLabel != "" {
		_, _ = io.WriteString(b, `" data-stop-label="`)
		writeEsc(b, d.Theme.StopLabel)
	}
	_, _ = io.WriteString(b, `" data-run-font-family="`)
	writeEsc(b, c.RunFontFamily)
	_, _ = io.WriteString(b, `" data-run-font-size="`)
	writeEsc(b, c.RunFontSize)
	_, _ = io.WriteString(b, `" data-use-code-id="`)
	writeEsc(b, c.UseCodeID)
	_, _ = io.WriteString(b, `" data-target-file="`)
	writeEsc(b, c.TargetFile)
	_, _ = io.WriteString(b, `" data-command-from-code-id="`)
	writeEsc(b, c.CommandFromCodeID)
	_, _ = io.WriteString(b, `" data-prepare="`)
	writeEsc(b, c.Prepare)
	_, _ = io.WriteString(b, `" data-cleanup="`)
	writeEsc(b, c.Cleanup)
	_, _ = io.WriteString(b, `"`)
	if len(c.Capture) > 0 {
		writeJSONAttr(b, "data-capture", c.Capture)
	}
	if c.AutoRun {
		_, _ = io.WriteString(b, ` data-autorun="1"`)
	}
	if c.ShowExitCode {
		_, _ = io.WriteString(b, ` data-show-exit="1"`)
	}
	if c.HideRunButton {
		_, _ = io.WriteString(b, ` data-hide-run="1"`)
	}
	if c.UseTmp {
		_, _ = io.WriteString(b, ` data-use-tmp="1"`)
	}
	if c.Context != "" {
		_, _ = io.WriteString(b, ` data-tmp-context="`)
		writeEsc(b, c.Context)
		_, _ = io.WriteString(b, `"`)
	}
	_, _ = io.WriteString(b, ` style="width:100%;height:100%;box-sizing:border-box;padding:16px;background:`)
	writeEsc(b, bg)
	_, _ = io.WriteString(b, `;color:`)
	writeEsc(b, color)
	_, _ = io.WriteString(b, `;`)
	writeFontFamily(b, font)
	_, _ = io.WriteString(b, `font-size:`)
	writeEsc(b, fontSize)
	_, _ = io.WriteString(b, `;overflow:auto;white-space:pre-wrap;word-break:break-all;position:relative;">`)
	// Suppress duplicate prompt when command is sourced from linked code element.
	if !c.HideCommand && c.CommandFromCodeID == "" {
		_, _ = io.WriteString(b, `<div class="el-terminal-prompt" style="opacity:.85;">`)
		writeEsc(b, prompt)
		writeEsc(b, c.Command)
		_, _ = io.WriteString(b, `</div>`)
	}
	_, _ = io.WriteString(b, `<div class="el-terminal-out">`)
	// Bake the most recent run into the HTML so print and the initial viewer
	// render show output without waiting on a client-side fetch. The viewer's
	// JS replay still overwrites this once /api/terminal/output answers, so
	// later runs of the same element keep updating live.
	if d.TerminalRunReader != nil {
		if run, ok := d.TerminalRunReader(d.ActiveSlideID, el.ID); ok {
			for _, ln := range run.Lines {
				_, _ = io.WriteString(b, `<div`)
				switch ln.Stream {
				case "stderr":
					_, _ = io.WriteString(b, ` style="color:#ff8888;"`)
				case "status":
					col := ln.Color
					if col == "" {
						col = "#bbb"
					}
					_, _ = io.WriteString(b, ` style="color:`)
					writeEsc(b, col)
					_, _ = io.WriteString(b, `;opacity:.85;"`)
				}
				_, _ = io.WriteString(b, `>`)
				writeEsc(b, ln.Text)
				_, _ = io.WriteString(b, `</div>`)
			}
			if c.ShowExitCode {
				col := "#88ff88"
				if run.Exit != 0 {
					col = "#ff8888"
				}
				_, _ = io.WriteString(b, `<div style="color:`)
				_, _ = io.WriteString(b, col)
				_, _ = io.WriteString(b, `;opacity:.85;">[exit `)
				writeInt(b, run.Exit)
				_, _ = io.WriteString(b, `]</div>`)
			}
		}
	}
	_, _ = io.WriteString(b, `</div></div></div>`)
}

func orDef(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func orInt(n, def int) int {
	if n == 0 {
		return def
	}
	return n
}

// sliceLineWindow returns lines [start, start+count) of buf, joined with `\n`,
// without allocating an intermediate []string. count==0 means "everything from
// start to EOF". start is 0-indexed and clamped to >= 0; if it lands past the
// last line the result is "". Output matches strings.Join(strings.Split(buf,
// "\n")[start:end], "\n") with end = min(start+count, len(lines)) when count > 0.
func sliceLineWindow(buf []byte, start, count int) string {
	if start < 0 {
		start = 0
	}
	i := 0
	for n := 0; n < start; n++ {
		nl := bytes.IndexByte(buf[i:], '\n')
		if nl < 0 {
			return ""
		}
		i += nl + 1
	}
	if count <= 0 {
		return string(buf[i:])
	}
	j := i
	for range count {
		nl := bytes.IndexByte(buf[j:], '\n')
		if nl < 0 {
			return string(buf[i:])
		}
		j += nl + 1
	}
	// j is past the count-th newline; drop it so trailing line has no separator.
	return string(buf[i : j-1])
}

// readDynamicAsset opens the deck's <deckRoot>/assets directory as an os.Root
// and reads `file` from inside it. The kernel rejects "..", absolute paths,
// and symlinks that point outside the root, so a slide author cannot smuggle
// `/etc/passwd` or `../../secrets.json` into a dynamic code element.
//
// `file` is a bare assets-relative path (e.g. `code/main.go`) — the same
// shape stored in slide JSON. No tolerance for an `assets/` prefix; the
// editor strips it on input and the renderer never emits it.
func readDynamicAsset(deckRoot, file string) ([]byte, error) {
	if deckRoot == "" {
		return nil, errors.New("deck root not set")
	}
	rel := filepath.ToSlash(filepath.Clean(file))
	if rel == "" || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) {
		return nil, errors.New("invalid path")
	}
	root, err := cachedAssetsRoot(deckRoot)
	if err != nil {
		return nil, err
	}
	b, err := root.ReadFile(rel)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return b, err
	}
	// Not found through the cached handle: either the file really doesn't
	// exist yet (normal for a dynamic element) or the assets directory was
	// replaced under the fd. A fresh open tells them apart; the cache moves
	// to it only in the second case, so "missing file" never churns fds.
	fresh, ferr := os.OpenRoot(filepath.Join(deckRoot, "assets"))
	if ferr != nil {
		return nil, err
	}
	b2, err2 := fresh.ReadFile(rel)
	if err2 != nil {
		_ = fresh.Close()
		return nil, err2
	}
	// The stale handle may be mid-read in another render; leave it open
	// (a directory swap is rare) rather than racing a Close.
	assetRoots.Store(deckRoot, fresh)
	return b2, nil
}

// assetRoots caches one open os.Root per deck's assets directory
// (deckRoot → *os.Root): dynamic code elements read through it on every
// render, and an open/close pair per element per render is pure overhead.
// Bounded by the number of decks a process renders (normally one).
var assetRoots sync.Map

func cachedAssetsRoot(deckRoot string) (*os.Root, error) {
	if r, ok := assetRoots.Load(deckRoot); ok {
		if root, isRoot := r.(*os.Root); isRoot {
			return root, nil
		}
	}
	r, err := os.OpenRoot(filepath.Join(deckRoot, "assets"))
	if err != nil {
		return nil, err
	}
	if prev, loaded := assetRoots.LoadOrStore(deckRoot, r); loaded {
		if root, isRoot := prev.(*os.Root); isRoot {
			_ = r.Close()
			return root, nil
		}
	}
	return r, nil
}
