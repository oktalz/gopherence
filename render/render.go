package render

import (
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/oktalz/slides/model"
)

// shapePatternSeq is a process-wide counter used to suffix shape image-fill
// pattern IDs. Element IDs are short random strings (not always globally
// unique across slides) and the print page renders every slide into the same
// document, so a counter is the simplest way to guarantee no `<pattern>` ID
// clashes within a document. The cost is non-deterministic HTML output —
// acceptable since the renderer's output isn't hashed or diffed anywhere.
var shapePatternSeq atomic.Uint64

// Slide renders one slide as an HTML fragment positioned inside a 1920x1080 canvas root.
// The returned string is a <div class="slide-canvas"> ... </div> with absolutely-positioned
// element children. Caller is responsible for the outer scaling wrapper.
func Slide(d model.Deck, sl model.Slide) string {
	return slideHTML(d, sl, false)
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

// SlideForPrint renders the slide with all property-delta actions
// pre-applied, so each element appears at its post-animation end state.
// Animation data attributes are omitted because nothing should animate
// (or be hidden) in print output.
func SlideForPrint(d model.Deck, sl model.Slide) string {
	return slideHTML(d, sl, true)
}

func slideHTML(d model.Deck, sl model.Slide, forPrint bool) string {
	var b strings.Builder
	bg := slideBackground(d, sl)

	// Print path: collapse every action (init + timeline) into the elements'
	// final visible state and emit no action data — print never animates.
	// Viewer/editor path: pre-apply inits so elements appear at their resting
	// state on first paint, then hand the remaining (non-init) actions to the
	// runtime via data-slide-actions on the canvas root.
	var actionsAttr string
	if forPrint {
		sl = model.CollapseSlideForPrint(sl)
	} else {
		sl = model.ApplySlideInits(sl)
		if len(sl.Actions) > 0 {
			if raw, err := json.Marshal(sl.Actions); err == nil {
				actionsAttr = ` data-slide-actions="` + html.EscapeString(string(raw)) + `"`
			}
		}
	}

	fmt.Fprintf(&b, `<div class="slide-canvas" data-slide-id="%s"%s style="width:%dpx;height:%dpx;%s">`,
		html.EscapeString(sl.ID), actionsAttr, d.Canvas.Width, d.Canvas.Height, bg)
	for _, el := range sl.Elements {
		renderElement(&b, d, el)
	}
	b.WriteString(`</div>`)
	return b.String()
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
		fmt.Fprintf(&s, "font-family:%s;", html.EscapeString(d.Theme.FontFamily))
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

func renderElement(b *strings.Builder, d model.Deck, el model.Element) {
	style := elementStyle(el)
	switch el.Type {
	case "text":
		var c model.TextContent
		_ = json.Unmarshal(el.Content, &c)
		renderText(b, d, el, style, c)
	case "image":
		var c model.ImageContent
		_ = json.Unmarshal(el.Content, &c)
		renderImage(b, el, style, c)
	case "gif":
		var c model.GIFContent
		_ = json.Unmarshal(el.Content, &c)
		renderGIF(b, el, style, c)
	case "video":
		var c model.VideoContent
		_ = json.Unmarshal(el.Content, &c)
		renderVideo(b, el, style, c)
	case "audio":
		var c model.AudioContent
		_ = json.Unmarshal(el.Content, &c)
		renderAudio(b, el, style, c)
	case "tts":
		var c model.TTSContent
		_ = json.Unmarshal(el.Content, &c)
		renderTTS(b, el, style, c)
	case "shape":
		var c model.ShapeContent
		_ = json.Unmarshal(el.Content, &c)
		renderShape(b, el, style, c)
	case "code":
		var c model.CodeContent
		_ = json.Unmarshal(el.Content, &c)
		renderCode(b, d, el, style, c)
	case "embed":
		var c model.EmbedContent
		_ = json.Unmarshal(el.Content, &c)
		renderEmbed(b, el, style, c)
	case "iframe":
		var c model.IframeContent
		_ = json.Unmarshal(el.Content, &c)
		renderIframe(b, el, style, c)
	case "math":
		var c model.MathContent
		_ = json.Unmarshal(el.Content, &c)
		renderMath(b, d, el, style, c)
	case "url":
		var c model.URLContent
		_ = json.Unmarshal(el.Content, &c)
		renderURL(b, d, el, style, c)
	case "terminal":
		var c model.TerminalContent
		_ = json.Unmarshal(el.Content, &c)
		renderTerminal(b, d, el, style, c)
	case "mermaid":
		var c model.MermaidContent
		_ = json.Unmarshal(el.Content, &c)
		renderMermaid(b, el, style, c)
	case "qrcode":
		var c model.QRCodeContent
		_ = json.Unmarshal(el.Content, &c)
		renderQRCode(b, el, style, c)
	case "container":
		var c model.ContainerContent
		_ = json.Unmarshal(el.Content, &c)
		renderContainer(b, d, el, c)
	case "table":
		var c model.TableContent
		_ = json.Unmarshal(el.Content, &c)
		renderTable(b, d, el, style, c)
	case "chart":
		renderChart(b, el, style)
	default:
		fmt.Fprintf(b, `<div class="el el-unknown" style="%s">[unknown:%s]</div>`,
			style, html.EscapeString(el.Type))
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
func animAttrs(el model.Element) string {
	out := ` data-el-id="` + html.EscapeString(el.ID) + `"`
	if ca := el.ClickAction; ca != nil && ca.Kind != "" {
		out += ` data-click-action="` + html.EscapeString(ca.Kind) + `"`
		if ca.SlideID != "" {
			out += ` data-click-slide-id="` + html.EscapeString(ca.SlideID) + `"`
		}
		if ca.SlideIndex > 0 {
			out += fmt.Sprintf(` data-click-slide-index="%d"`, ca.SlideIndex)
		}
	}
	return out
}

func elementStyle(el model.Element) string {
	var s strings.Builder
	fmt.Fprintf(&s, "position:absolute;left:%dpx;top:%dpx;width:%dpx;height:%dpx;z-index:%d;",
		el.Position.X, el.Position.Y, el.Size.W, el.Size.H, el.Z)

	sx, sy := el.Transform.Scale.X, el.Transform.Scale.Y
	if sx == 0 {
		sx = 1
	}
	if sy == 0 {
		sy = 1
	}
	tf := fmt.Sprintf("rotate(%ddeg) scale(%g,%g) skew(%ddeg,%ddeg)",
		el.Transform.Rotate, sx, sy, el.Transform.Skew.X, el.Transform.Skew.Y)
	fmt.Fprintf(&s, "transform:%s;transform-origin:center center;", tf)

	s.WriteString("display:flex;flex-direction:column;box-sizing:border-box;overflow:hidden;")
	if el.Opacity != nil {
		fmt.Fprintf(&s, "opacity:%g;", *el.Opacity)
	}
	switch el.Align.H {
	case "center":
		s.WriteString("text-align:center;align-items:center;")
	case "right":
		s.WriteString("text-align:right;align-items:flex-end;")
	default:
		s.WriteString("text-align:left;align-items:flex-start;")
	}
	// Padding emitted before CustomCSS so customCSS can still override on a
	// case-by-case basis. box-sizing:border-box is already set above, so
	// padding shrinks the inner content area without growing the box.
	if p := el.Padding; p != nil && (p.Top|p.Right|p.Bottom|p.Left) != 0 {
		fmt.Fprintf(&s, "padding:%dpx %dpx %dpx %dpx;", p.Top, p.Right, p.Bottom, p.Left)
	}
	// Click-action elements get a pointer cursor so authors and viewers can
	// see the affordance. Emitted before CustomCSS so authors can override.
	if ca := el.ClickAction; ca != nil && ca.Kind != "" {
		s.WriteString("cursor:pointer;")
	}
	if css := sanitizeCustomCSS(el.CustomCSS); css != "" {
		s.WriteString(css)
	}
	return s.String()
}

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
	r := strings.NewReplacer(`"`, "", `<`, "", `>`, "")
	s = r.Replace(s)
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

func renderText(b *strings.Builder, d model.Deck, el model.Element, style string, c model.TextContent) {
	inner := strings.Builder{}
	fs := model.ThemeFontSize(d, c.FontSize)
	fmt.Fprintf(&inner, "font-size:%s;", html.EscapeString(fs))
	if c.Color != "" {
		fmt.Fprintf(&inner, "color:%s;", html.EscapeString(c.Color))
	}
	if c.FontFamily != "" {
		fmt.Fprintf(&inner, "font-family:%s;", html.EscapeString(c.FontFamily))
	}
	if c.Bold {
		inner.WriteString("font-weight:700;")
	}
	if c.Italic {
		inner.WriteString("font-style:italic;")
	}
	fmt.Fprintf(b, `<div class="el el-text"%s style="%sjustify-content:%s;">`,
		animAttrs(el), style, vJustify(el.Align.V))
	if c.IsPlaintext {
		fmt.Fprintf(b, `<div class="el-text-inner" style="%s">%s</div>`,
			inner.String(), strings.ReplaceAll(html.EscapeString(c.Markdown), "\n", "<br>"))
	} else {
		fmt.Fprintf(b, `<div class="el-text-inner" style="%s">%s</div>`,
			inner.String(), renderMarkdown(c.Markdown))
	}
	b.WriteString(`</div>`)
}

func renderImage(b *strings.Builder, el model.Element, style string, c model.ImageContent) {
	fit := c.Fit
	if fit == "" {
		fit = "contain"
	}
	// Shape prefix (border-radius for ellipse) goes BEFORE elementStyle's
	// output so user-authored CustomCSS (which is appended inside style) still
	// wins per-property if they want to override.
	style = imageShapePrefix(c.Shape) + style
	fmt.Fprintf(b, `<div class="el el-image"%s style="%s"><img src="%s" style="width:100%%;height:100%%;object-fit:%s;display:block;"></div>`,
		animAttrs(el), style, html.EscapeString(assetURL(c.Src)), html.EscapeString(fit))
}

// renderGIF renders the same <img> tag as renderImage but tagged with the
// el-gif class so styling can differentiate (and the editor knows the source
// element type when round-tripping).
func renderGIF(b *strings.Builder, el model.Element, style string, c model.GIFContent) {
	fit := c.Fit
	if fit == "" {
		fit = "contain"
	}
	style = imageShapePrefix(c.Shape) + style
	fmt.Fprintf(b, `<div class="el el-gif"%s style="%s"><img src="%s" style="width:100%%;height:100%%;object-fit:%s;display:block;"></div>`,
		animAttrs(el), style, html.EscapeString(assetURL(c.Src)), html.EscapeString(fit))
}

// imageShapePrefix returns the inline-style fragment that clips an image
// element to the requested shape. Returned string ends with `;` (or is empty).
func imageShapePrefix(shape string) string {
	if shape == "ellipse" {
		return "border-radius:50%;"
	}
	return ""
}

func renderVideo(b *strings.Builder, el model.Element, style string, c model.VideoContent) {
	fit := c.Fit
	if fit == "" {
		fit = "contain"
	}
	var attrs strings.Builder
	if c.Controls {
		attrs.WriteString(" controls")
	}
	// Delayed autoplay: omit the autoplay attribute and let the viewer's
	// JS scheduler start playback after the delay. Without delay, emit the
	// attribute so the browser handles it natively.
	if c.Autoplay && c.AutoplayDelay <= 0 {
		attrs.WriteString(" autoplay")
	}
	if c.Autoplay && c.AutoplayDelay > 0 {
		fmt.Fprintf(&attrs, ` data-autoplay-delay="%d"`, c.AutoplayDelay)
	}
	if c.Loop {
		attrs.WriteString(" loop")
	}
	if c.Muted {
		attrs.WriteString(" muted")
	}
	if c.Autoplay {
		attrs.WriteString(" playsinline")
	}
	if c.Poster != "" {
		fmt.Fprintf(&attrs, ` poster="%s"`, html.EscapeString(assetURL(c.Poster)))
	}
	fmt.Fprintf(b, `<div class="el el-video"%s style="%s"><video src="%s"%s style="width:100%%;height:100%%;object-fit:%s;display:block;background:#000"></video></div>`,
		animAttrs(el), style, html.EscapeString(assetURL(c.Src)), attrs.String(), html.EscapeString(fit))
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

func renderAudio(b *strings.Builder, el model.Element, style string, c model.AudioContent) {
	mode := audioDisplay(c)
	var attrs strings.Builder
	// Native control bar only for "bar" mode; button/icon use custom widgets
	// and invisible has nothing to click on.
	if mode == "bar" {
		// Audio without controls and without autoplay would be invisible & silent;
		// default the rendered tag to controls=on if neither is set.
		showControls := c.Controls || (!c.Autoplay && !c.Loop)
		if showControls {
			attrs.WriteString(" controls")
		}
	}
	// Delayed autoplay: see renderVideo for the rationale.
	if c.Autoplay && c.AutoplayDelay <= 0 {
		attrs.WriteString(" autoplay")
	}
	if c.Autoplay && c.AutoplayDelay > 0 {
		fmt.Fprintf(&attrs, ` data-autoplay-delay="%d"`, c.AutoplayDelay)
	}
	if c.Loop {
		attrs.WriteString(" loop")
	}
	if c.Muted {
		attrs.WriteString(" muted")
	}

	wrapStyle := style
	if mode == "invisible" {
		wrapStyle += "display:none;"
	}
	src := html.EscapeString(assetURL(c.Src))

	switch mode {
	case "button", "icon":
		// Wrap a custom click target around an audio tag that has no native
		// controls. Viewer JS toggles play/pause via the .audio-widget class.
		// The audio element itself stays 0×0 but in the DOM so actions and
		// the autoplay scheduler can still reach it.
		fmt.Fprintf(b, `<div class="el el-audio"%s style="%s"><div class="audio-widget audio-widget-%s" data-state="paused"><audio src="%s"%s style="width:0;height:0;display:none"></audio></div></div>`,
			animAttrs(el), wrapStyle, mode, src, attrs.String())
	default: // "bar" and "invisible"
		fmt.Fprintf(b, `<div class="el el-audio"%s style="%s"><audio src="%s"%s style="width:100%%;height:100%%;display:block"></audio></div>`,
			animAttrs(el), wrapStyle, src, attrs.String())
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
func renderTTS(b *strings.Builder, el model.Element, style string, c model.TTSContent) {
	mode := ttsDisplay(c)

	var data strings.Builder
	fmt.Fprintf(&data, ` data-tts-text="%s"`, html.EscapeString(c.Text))
	if c.Voice != "" {
		fmt.Fprintf(&data, ` data-tts-voice="%s"`, html.EscapeString(c.Voice))
	}
	if c.Lang != "" {
		fmt.Fprintf(&data, ` data-tts-lang="%s"`, html.EscapeString(c.Lang))
	}
	if c.Rate > 0 {
		fmt.Fprintf(&data, ` data-tts-rate="%g"`, c.Rate)
	}
	if c.Pitch > 0 {
		fmt.Fprintf(&data, ` data-tts-pitch="%g"`, c.Pitch)
	}
	if c.Volume > 0 {
		fmt.Fprintf(&data, ` data-tts-volume="%g"`, c.Volume)
	}
	if c.Autoplay {
		if c.AutoplayDelay > 0 {
			fmt.Fprintf(&data, ` data-tts-autoplay-delay="%d"`, c.AutoplayDelay)
		} else {
			data.WriteString(` data-tts-autoplay="1"`)
		}
	}
	if c.Loop {
		data.WriteString(` data-tts-loop="1"`)
	}

	wrapStyle := style
	if mode == "invisible" {
		wrapStyle += "display:none;"
	}

	fmt.Fprintf(b, `<div class="el el-tts"%s style="%s"><div class="tts-widget tts-widget-%s" data-state="paused"%s></div></div>`,
		animAttrs(el), wrapStyle, mode, data.String())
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

func renderShape(b *strings.Builder, el model.Element, style string, c model.ShapeContent) {
	fmt.Fprintf(b, `<div class="el el-shape"%s style="%s">`, animAttrs(el), style)
	stroke := html.EscapeString(orDef(c.Stroke, "none"))
	// fillAttr is the SVG `fill="..."` value: an image-pattern reference when
	// c.Image is set, otherwise the solid Fill color. defs is the <defs>
	// fragment that defines that pattern (empty when there is no image).
	fillAttr, defs := shapeFillAttr(el.ID, c)
	// Heart and polygons use viewBox="0 0 100 100"; ellipse and rect use the
	// element's own pixel dimensions. The pattern uses objectBoundingBox so
	// it works in either coordinate system without changes.
	switch c.Shape {
	case "ellipse":
		fmt.Fprintf(b, `<svg width="100%%" height="100%%" preserveAspectRatio="none">%s<ellipse cx="50%%" cy="50%%" rx="50%%" ry="50%%" fill="%s" stroke="%s" stroke-width="%d"/></svg>`,
			defs, fillAttr, stroke, c.StrokeWidth)
	case "line":
		// Lines have no fill area, so the image (if any) is ignored.
		fmt.Fprintf(b, `<svg width="100%%" height="100%%" preserveAspectRatio="none"><line x1="0" y1="50%%" x2="100%%" y2="50%%" stroke="%s" stroke-width="%d"/></svg>`,
			html.EscapeString(orDef(c.Stroke, "#000")), orInt(c.StrokeWidth, 2))
	case "heart":
		fmt.Fprintf(b, `<svg width="100%%" height="100%%" viewBox="0 0 100 100" preserveAspectRatio="none">%s<path d="%s" fill="%s" stroke="%s" stroke-width="%d"/></svg>`,
			defs, heartPath, fillAttr, stroke, c.StrokeWidth)
	default:
		if pts, ok := shapePolygons[c.Shape]; ok {
			fmt.Fprintf(b, `<svg width="100%%" height="100%%" viewBox="0 0 100 100" preserveAspectRatio="none">%s<polygon points="%s" fill="%s" stroke="%s" stroke-width="%d"/></svg>`,
				defs, pts, fillAttr, stroke, c.StrokeWidth)
		} else {
			fmt.Fprintf(b, `<svg width="100%%" height="100%%" preserveAspectRatio="none">%s<rect x="0" y="0" width="100%%" height="100%%" rx="%d" ry="%d" fill="%s" stroke="%s" stroke-width="%d"/></svg>`,
				defs, c.Radius, c.Radius, fillAttr, stroke, c.StrokeWidth)
		}
	}
	b.WriteString(`</div>`)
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
func shapeFillAttr(elID string, c model.ShapeContent) (string, string) {
	if c.Image == "" {
		return html.EscapeString(orDef(c.Fill, "#cccccc")), ""
	}
	// Suffix with a process-wide counter so two shapes can't collide on the
	// pattern ID even when they share an element ID across slides in the
	// print document.
	patID := fmt.Sprintf("pat-%s-%d", html.EscapeString(elID), shapePatternSeq.Add(1))
	preserve := "xMidYMid slice"
	if c.ImageFit == "contain" {
		preserve = "xMidYMid meet"
	}
	defs := fmt.Sprintf(
		`<defs><pattern id="%s" patternUnits="objectBoundingBox" patternContentUnits="objectBoundingBox" width="1" height="1"><image href="%s" x="0" y="0" width="1" height="1" preserveAspectRatio="%s"/></pattern></defs>`,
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

func renderCode(b *strings.Builder, d model.Deck, el model.Element, style string, c model.CodeContent) {
	lang := c.Language
	if lang == "" {
		lang = "plaintext"
	}

	source := c.Source
	if c.Dynamic && c.File != "" {
		// Dynamic file reads are confined to the deck's assets/ directory via
		// os.Root: anything that walks out (..  /etc/passwd) or is a symlink
		// pointing outside is rejected by the kernel, not by string checks.
		// The deck.Root field is server-supplied (from the store), never user
		// content, so it's safe to base the root open on it.
		content, err := readDynamicAsset(d.Root, c.File)
		if err == nil {
			lines := strings.Split(string(content), "\n")
			start := c.StartLine - 1
			if start < 0 {
				start = 0
			}
			if start < len(lines) {
				end := len(lines)
				if c.Lines > 0 && start+c.Lines < end {
					end = start + c.Lines
				}
				source = strings.Join(lines[start:end], "\n")
			} else {
				source = ""
			}
		} else {
			source = fmt.Sprintf("Error reading file %s: %v", c.File, err)
		}
	}

	var preStyle strings.Builder
	bg := c.Background
	if bg != "" {
		fmt.Fprintf(&preStyle, "background:%s;", html.EscapeString(bg))
		if bg == "#f8f9fa" || bg == "#ffffff" || bg == "transparent" {
			preStyle.WriteString("color:#24292e;")
		} else {
			preStyle.WriteString("color:#f0f0f0;")
		}
	}

	codeFS := model.ThemeFontSize(d, c.FontSize)
	fmt.Fprintf(&preStyle, "font-size:%s;", html.EscapeString(codeFS))
	if c.FontFamily != "" {
		fmt.Fprintf(&preStyle, "font-family:%s;", html.EscapeString(c.FontFamily))
	}

	// Add structural inline styles to prevent Prism CSS from overriding and causing scrollbars
	preStyle.WriteString("margin:0;width:100%;height:100%;padding:16px;box-sizing:border-box;overflow:auto;")

	// Horizontal alignment: Prism stylesheets set `text-align:left` on
	// `pre[class*="language-"]`, which beats inheritance from the parent
	// element style. Re-assert text-align on the pre so align.h center/right
	// actually shows up. Vertical centering is intentionally not applied —
	// the pre fills 100% height, so v-align of a single child block has no
	// visual effect (and doing so would require shrink-wrapping the pre).
	switch el.Align.H {
	case "center":
		preStyle.WriteString("text-align:center;")
	case "right":
		preStyle.WriteString("text-align:right;")
	default:
		preStyle.WriteString("text-align:left;")
	}

	dynAttr := ""
	if c.Dynamic {
		dynAttr = ` data-dynamic="1"`
	}
	editAttr := ""
	if c.Editable {
		editAttr = ` data-editable="1"`
	}
	// Per-element theme override: only emit the scope class when it actually
	// differs from the deck-wide theme, so a deck whose default is "okaidia"
	// doesn't load a redundant scoped copy of the same stylesheet.
	classAttr := "el el-code"
	if c.Theme != "" && c.Theme != d.Theme.CodeTheme {
		classAttr += " code-theme-" + sanitizeThemeName(c.Theme)
	}
	fmt.Fprintf(b,
		`<div class="%s"%s data-file="%s" data-start-line="%d" data-lines="%d"%s%s style="%s">`,
		classAttr, animAttrs(el), html.EscapeString(c.File), c.StartLine, c.Lines,
		dynAttr, editAttr, style)
	if c.Editable {
		// Stack a Prism-highlighted <pre> and a <textarea> in the same spot but
		// only show one at a time: <pre> when not focused, <textarea> when the
		// user clicks to edit. This avoids any glyph-alignment problems between
		// the two element types — they never need to overlay pixel-for-pixel.
		wrapStyle := "position:relative;width:100%;height:100%;"
		fmt.Fprintf(b, `<div class="el-code-edit-wrap" style="%s">`, wrapStyle)
		preInline := preStyle.String() + "position:absolute;inset:0;cursor:text;"
		fmt.Fprintf(b, `<pre style="%s"><code class="language-%s">%s</code></pre>`,
			preInline, html.EscapeString(lang), html.EscapeString(source))
		taStyle := preStyle.String() +
			"position:absolute;inset:0;border:0;outline:none;resize:none;" +
			"display:none;white-space:pre;tab-size:4;"
		fmt.Fprintf(b,
			`<textarea class="el-code-edit language-%s" spellcheck="false" wrap="off" style="%s">%s</textarea>`,
			html.EscapeString(lang), taStyle, html.EscapeString(source))
		b.WriteString(`</div>`)
	} else {
		fmt.Fprintf(b, `<pre style="%s"><code class="language-%s">%s</code></pre>`,
			preStyle.String(), html.EscapeString(lang), html.EscapeString(source))
	}
	b.WriteString(`</div>`)
}

func renderTable(b *strings.Builder, d model.Deck, el model.Element, style string, c model.TableContent) {
	border := model.TableBorder{}
	if c.Border != nil {
		border = *c.Border
	}
	pad := c.CellPadding
	if pad < 0 {
		pad = 0
	}
	// Outer wrapper inherits absolute positioning + transform from elementStyle.
	fmt.Fprintf(b, `<div class="el el-table"%s style="%s">`, animAttrs(el), style)

	var inner strings.Builder
	inner.WriteString(`width:100%;height:100%;border-collapse:collapse;table-layout:fixed;`)
	tableFS := model.ThemeFontSize(d, c.FontSize)
	fmt.Fprintf(&inner, "font-size:%s;", html.EscapeString(tableFS))
	if c.FontFamily != "" {
		fmt.Fprintf(&inner, "font-family:%s;", html.EscapeString(c.FontFamily))
	}
	if c.Color != "" {
		fmt.Fprintf(&inner, "color:%s;", html.EscapeString(c.Color))
	}
	fmt.Fprintf(b, `<table style="%s">`, inner.String())

	// Column widths via <colgroup>; nil/zero/missing widths fall back to auto.
	if len(c.Columns) > 0 {
		b.WriteString(`<colgroup>`)
		for _, col := range c.Columns {
			if col.Width != nil && *col.Width > 0 {
				fmt.Fprintf(b, `<col style="width:%dpx">`, *col.Width)
			} else {
				b.WriteString(`<col>`)
			}
		}
		b.WriteString(`</colgroup>`)
	}

	cellBorder := ""
	if border.Width > 0 {
		col := orDef(border.Color, "#cccccc")
		cellBorder = fmt.Sprintf("border:%dpx solid %s;", border.Width, html.EscapeString(col))
	}
	cellPad := fmt.Sprintf("padding:%dpx;", pad)

	// Element-level Align is applied as the table-wide default for cell
	// content. Per-cell align overrides it (cell.Align takes precedence).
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
			fmt.Fprintf(b, `<tr style="height:%dpx">`, *row.Height)
		} else {
			b.WriteString(`<tr>`)
		}
		for _, cell := range row.Cells {
			tag := "td"
			if isHeader {
				tag = "th"
			}

			if cell.IsContainerCell() {
				// Container-mode cell: act as a positioned ancestor so its
				// child elements (absolute positions in cell-local coords)
				// resolve against this cell's content box. We use an inner
				// <div> for the relative-positioning frame because the
				// browser may collapse padding-box semantics on a TD; the
				// inner div is a clean block that absolute children can
				// resolve to.
				cellStyle := cellBorder + "padding:0;vertical-align:top;overflow:hidden;"
				if cell.Background != "" {
					cellStyle += "background:" + html.EscapeString(cell.Background) + ";"
				}
				clip := true
				if cell.ClipOverflow != nil {
					clip = *cell.ClipOverflow
				}
				innerOverflow := "hidden"
				if !clip {
					innerOverflow = "visible"
				}
				innerStyle := fmt.Sprintf(
					"position:relative;width:100%%;height:100%%;overflow:%s;",
					innerOverflow,
				)
				fmt.Fprintf(b, `<%s style="%s"><div class="el-table-cell-container" style="%s">`,
					tag, cellStyle, innerStyle)
				for _, child := range cell.Elements {
					if child.Type == "container" || child.Type == "table" {
						continue // defensive: write-time validator should reject these
					}
					renderElement(b, d, child)
				}
				fmt.Fprintf(b, `</div></%s>`, tag)
				continue
			}

			// Markdown cell — current behavior.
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
			cellStyle := cellBorder + cellPad +
				"vertical-align:" + vAlign + ";text-align:" + align + ";" +
				"overflow:hidden;word-wrap:break-word;"
			if cell.Color != "" {
				cellStyle += "color:" + html.EscapeString(cell.Color) + ";"
			}
			if cell.Background != "" {
				cellStyle += "background:" + html.EscapeString(cell.Background) + ";"
			}
			if cell.FontSize != "" {
				cellStyle += "font-size:" + html.EscapeString(cell.FontSize) + ";"
			}
			if cell.FontFamily != "" {
				cellStyle += "font-family:" + html.EscapeString(cell.FontFamily) + ";"
			}
			if isHeader {
				cellStyle += "font-weight:700;"
			}
			fmt.Fprintf(b, `<%s style="%s">%s</%s>`, tag, cellStyle, renderMarkdown(cell.Markdown), tag)
		}
		b.WriteString(`</tr>`)
	}

	b.WriteString(`</table></div>`)
}

func renderContainer(b *strings.Builder, d model.Deck, el model.Element, c model.ContainerContent) {
	// Containers want their own positioning + transform from elementStyle, but
	// not the flex/text-align inheritance that would leak into child text — so
	// build a minimal style block here instead of reusing elementStyle.
	var s strings.Builder
	fmt.Fprintf(&s, "position:absolute;left:%dpx;top:%dpx;width:%dpx;height:%dpx;z-index:%d;",
		el.Position.X, el.Position.Y, el.Size.W, el.Size.H, el.Z)
	sx, sy := el.Transform.Scale.X, el.Transform.Scale.Y
	if sx == 0 {
		sx = 1
	}
	if sy == 0 {
		sy = 1
	}
	fmt.Fprintf(&s, "transform:rotate(%ddeg) scale(%g,%g) skew(%ddeg,%ddeg);transform-origin:center center;",
		el.Transform.Rotate, sx, sy, el.Transform.Skew.X, el.Transform.Skew.Y)
	if el.Opacity != nil {
		fmt.Fprintf(&s, "opacity:%g;", *el.Opacity)
	}
	clip := true
	if c.ClipOverflow != nil {
		clip = *c.ClipOverflow
	}
	if clip {
		s.WriteString("overflow:hidden;")
	}
	if c.Shape == "ellipse" {
		s.WriteString("border-radius:50%;")
	}
	if c.Background != nil {
		if c.Background.Color != "" {
			fmt.Fprintf(&s, "background-color:%s;", html.EscapeString(c.Background.Color))
		}
		if c.Background.Image != "" {
			fmt.Fprintf(&s, "background-image:url('%s');background-size:cover;background-position:center;",
				html.EscapeString(assetURL(c.Background.Image)))
		}
	}
	if css := sanitizeCustomCSS(el.CustomCSS); css != "" {
		s.WriteString(css)
	}
	fmt.Fprintf(b, `<div class="el el-container"%s style="%s">`, animAttrs(el), s.String())
	for _, child := range c.Children {
		if child.Type == "container" {
			// Defensive: should be blocked at write time; skip silently.
			continue
		}
		renderElement(b, d, child)
	}
	b.WriteString(`</div>`)
}

// renderChart emits a placeholder div carrying the chart's content JSON in a
// data attribute. ui/chart.js (loaded by editor / viewer / print) finds these
// on load and replaces innerHTML with rendered SVG. The Go side never
// produces SVG so there's only one chart implementation.
func renderChart(b *strings.Builder, el model.Element, style string) {
	raw := el.Content
	if len(raw) == 0 {
		raw = []byte(`{"type":"bar","series":[]}`)
	}
	fmt.Fprintf(b,
		`<div class="el el-chart"%s data-chart="%s" style="%s">`+
			`<div class="el-chart-render" style="width:100%%;height:100%%;display:block;overflow:hidden;pointer-events:none;"></div>`+
			`</div>`,
		animAttrs(el), html.EscapeString(string(raw)), style)
}

// renderIframe writes the new external-URL frame. The three RenderAs
// variants (iframe / object / embed) only differ in tag and which
// attributes apply, so we pick the right shape here. Empty URL emits a
// placeholder div so the editor still shows a visible block while the
// author is mid-edit.
func renderIframe(b *strings.Builder, el model.Element, style string, c model.IframeContent) {
	fmt.Fprintf(b, `<div class="el el-iframe"%s style="%sposition:relative;">`, animAttrs(el), style)
	if strings.TrimSpace(c.URL) == "" {
		b.WriteString(`<div style="width:100%;height:100%;display:flex;align-items:center;justify-content:center;color:#888;background:#1a1a1a;font:14px system-ui;">No URL set</div></div>`)
		return
	}
	innerStyle := `width:100%;height:100%;border:0;`
	switch strings.ToLower(strings.TrimSpace(c.RenderAs)) {
	case "object":
		// <object> emits fallback content inside the tag when the URL
		// fails to load. We use a thin error label.
		fmt.Fprintf(b, `<object data="%s"`, html.EscapeString(c.URL))
		if t := strings.TrimSpace(c.Type); t != "" {
			fmt.Fprintf(b, ` type="%s"`, html.EscapeString(t))
		}
		fmt.Fprintf(b, ` style="%s">`, innerStyle)
		fmt.Fprintf(b, `<div style="padding:12px;color:#aaa;">Could not display <a href="%s" style="color:#7ab;">this content</a></div>`,
			html.EscapeString(c.URL))
		b.WriteString(`</object>`)
	case "embed":
		fmt.Fprintf(b, `<embed src="%s"`, html.EscapeString(c.URL))
		if t := strings.TrimSpace(c.Type); t != "" {
			fmt.Fprintf(b, ` type="%s"`, html.EscapeString(t))
		}
		fmt.Fprintf(b, ` style="%s">`, innerStyle)
	default:
		// iframe — most flexible, supports sandbox + allowfullscreen +
		// referrerpolicy. Sandbox is intentionally not emitted by
		// default; an empty value disables sandboxing and lets common
		// embeds (YouTube, Google Docs) work without per-author fuss.
		fmt.Fprintf(b, `<iframe src="%s"`, html.EscapeString(c.URL))
		if sb := strings.TrimSpace(c.Sandbox); sb != "" {
			fmt.Fprintf(b, ` sandbox="%s"`, html.EscapeString(sb))
		}
		if c.AllowFullscreen {
			b.WriteString(` allowfullscreen`)
		}
		if rp := strings.TrimSpace(c.ReferrerPolicy); rp != "" {
			fmt.Fprintf(b, ` referrerpolicy="%s"`, html.EscapeString(rp))
		}
		fmt.Fprintf(b, ` style="%s"></iframe>`, innerStyle)
	}
	b.WriteString(`</div>`)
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
func renderMath(b *strings.Builder, d model.Deck, el model.Element, style string, c model.MathContent) {
	disp := "0"
	if c.DisplayMode {
		disp = "1"
	}
	// Cascade matches text: element-local > deck theme > built-in 64px.
	// KaTeX inherits font-size from this wrapper, so a single declaration
	// sizes the whole equation including big operators / fractions.
	fs := model.ThemeFontSize(d, c.FontSize)
	extra := strings.Builder{}
	fmt.Fprintf(&extra, "font-size:%s;", html.EscapeString(fs))
	if c.Color != "" {
		fmt.Fprintf(&extra, "color:%s;", html.EscapeString(c.Color))
	}
	if c.Background != "" {
		fmt.Fprintf(&extra, "background:%s;", html.EscapeString(c.Background))
	}
	fmt.Fprintf(b,
		`<div class="el el-math"%s data-display-mode="%s" style="%s%sjustify-content:%s;">`+
			`<div class="el-math-source" style="display:none">%s</div>`+
			`<div class="el-math-render" style="width:100%%;overflow:hidden;"></div>`+
			`</div>`,
		animAttrs(el), disp, style, extra.String(), vJustify(el.Align.V),
		html.EscapeString(c.LaTeX))
}

func renderEmbed(b *strings.Builder, el model.Element, style string, c model.EmbedContent) {
	fmt.Fprintf(b, `<div class="el el-embed"%s style="%s"><iframe sandbox srcdoc="%s" style="width:100%%;height:100%%;border:0;"></iframe></div>`,
		animAttrs(el), style, html.EscapeString(c.HTML))
}

func renderMermaid(b *strings.Builder, el model.Element, style string, c model.MermaidContent) {
	bg := ""
	if c.Background != "" {
		bg = "background:" + html.EscapeString(c.Background) + ";"
	}
	theme := c.Theme
	if theme == "" {
		theme = "default"
	}
	fmt.Fprintf(b,
		`<div class="el el-mermaid"%s data-mermaid-theme="%s" style="%s%s">`+
			`<div class="el-mermaid-source" style="display:none">%s</div>`+
			`<div class="el-mermaid-render" style="width:100%%;height:100%%;display:flex;align-items:center;justify-content:center;overflow:hidden;"></div>`+
			`</div>`,
		animAttrs(el), html.EscapeString(theme), style, bg, html.EscapeString(c.Source))
}

func renderQRCode(b *strings.Builder, el model.Element, style string, c model.QRCodeContent) {
	ec := c.ErrorCorrection
	switch ec {
	case "L", "M", "Q", "H":
	default:
		ec = "M"
	}
	bg := orDef(c.Background, "#ffffff")
	fg := orDef(c.Foreground, "#000000")
	margin := c.Margin
	if margin < 0 {
		margin = 0
	}
	fmt.Fprintf(b,
		`<div class="el el-qrcode"%s data-text="%s" data-ec="%s" data-bg="%s" data-fg="%s" data-margin="%d" `+
			`style="%sbackground:%s;">`+
			`<div class="el-qrcode-render" style="width:100%%;height:100%%;display:flex;align-items:center;justify-content:center;overflow:hidden;"></div>`+
			`</div>`,
		animAttrs(el), html.EscapeString(c.Text), ec, html.EscapeString(bg), html.EscapeString(fg), margin,
		style, html.EscapeString(bg))
}

func renderURL(b *strings.Builder, d model.Deck, el model.Element, style string, c model.URLContent) {
	inner := strings.Builder{}
	fs := model.ThemeFontSize(d, c.FontSize)
	fmt.Fprintf(&inner, "font-size:%s;", html.EscapeString(fs))
	if c.Color != "" {
		fmt.Fprintf(&inner, "color:%s;", html.EscapeString(c.Color))
	}
	if c.FontFamily != "" {
		fmt.Fprintf(&inner, "font-family:%s;", html.EscapeString(c.FontFamily))
	}
	if c.Bold {
		inner.WriteString("font-weight:700;")
	}
	if c.Italic {
		inner.WriteString("font-style:italic;")
	}
	inner.WriteString("text-decoration:underline;")
	fmt.Fprintf(b, `<div class="el el-url"%s style="%sjustify-content:%s;">`,
		animAttrs(el), style, vJustify(el.Align.V))
	fmt.Fprintf(b, `<a href="%s" target="_blank" rel="noopener noreferrer" class="el-text-inner" style="%s">%s</a>`,
		html.EscapeString(c.URL), inner.String(), renderInlineMarkdown(c.Text))
	b.WriteString(`</div>`)
}

func renderTerminal(b *strings.Builder, d model.Deck, el model.Element, style string, c model.TerminalContent) {
	bg := orDef(c.Background, "#1e1e1e")
	color := orDef(c.Color, "#f0f0f0")
	font := orDef(c.FontFamily, "ui-monospace, SFMono-Regular, Menlo, monospace")
	fontSize := orDef(c.FontSize, orDef(d.Theme.FontSize, model.DefaultThemeFontSize))
	prompt := orDef(c.Prompt, "$ ")

	autoAttr := ""
	if c.AutoRun {
		autoAttr = ` data-autorun="1"`
	}
	if c.ShowExitCode {
		autoAttr += ` data-show-exit="1"`
	}
	runH := c.RunButtonH
	switch runH {
	case "left", "center", "right":
	default:
		runH = "right"
	}

	fmt.Fprintf(b, `<div class="el el-terminal"%s style="%sposition:relative;">`, animAttrs(el), style)
	fmt.Fprintf(b,
		`<div class="el-terminal-box" data-el-id="%s" data-cmd="%s" data-cwd="%s" data-run-h="%s" `+
			`data-run-font-family="%s" data-run-font-size="%s" `+
			`data-use-code-id="%s" data-target-file="%s" `+
			`data-command-from-code-id="%s"%s `+
			`style="width:100%%;height:100%%;box-sizing:border-box;padding:16px;`+
			`background:%s;color:%s;font-family:%s;font-size:%s;`+
			`overflow:auto;white-space:pre-wrap;word-break:break-all;position:relative;">`,
		html.EscapeString(el.ID),
		html.EscapeString(c.Command), html.EscapeString(c.Cwd), runH,
		html.EscapeString(c.RunFontFamily), html.EscapeString(c.RunFontSize),
		html.EscapeString(c.UseCodeID), html.EscapeString(c.TargetFile),
		html.EscapeString(c.CommandFromCodeID), autoAttr,
		html.EscapeString(bg), html.EscapeString(color),
		html.EscapeString(font), html.EscapeString(fontSize))
	// When the command is sourced from a code element, the linked code element
	// is the source of truth and visually shows the command — suppress the
	// duplicate prompt line here regardless of HideCommand.
	if !c.HideCommand && c.CommandFromCodeID == "" {
		fmt.Fprintf(b,
			`<div class="el-terminal-prompt" style="opacity:.85;">%s%s</div>`,
			html.EscapeString(prompt), html.EscapeString(c.Command))
	}
	b.WriteString(`<div class="el-terminal-out"></div>`)
	b.WriteString(`</div></div>`)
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
		return nil, fmt.Errorf("deck root not set")
	}
	rel := filepath.ToSlash(filepath.Clean(file))
	if rel == "" || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) {
		return nil, fmt.Errorf("invalid path")
	}
	root, err := os.OpenRoot(filepath.Join(deckRoot, "assets"))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(rel)
}
