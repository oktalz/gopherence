package model

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
)

// CanvasPreset is a named (width, height) the editor offers as a one-click
// canvas size. The deck still stores raw width/height in deck.json — presets
// are just a UI affordance and a sanity check for known sizes.
type CanvasPreset struct {
	ID     string // stable key, e.g. "fhd", "2k"
	Label  string // human label shown in the UI
	Width  int
	Height int
}

// CanvasPresets is the canonical list. Order matters: the editor renders the
// dropdown in this order and 16:9 sizes lead.
var CanvasPresets = []CanvasPreset{
	{ID: "fhd", Label: "FHD / 16:9 (1920×1080)", Width: 1920, Height: 1080},
	{ID: "qhd", Label: "2K / 16:9 (2560×1440)", Width: 2560, Height: 1440},
	{ID: "uhd", Label: "4K / 16:9 (3840×2160)", Width: 3840, Height: 2160},
	{ID: "uxga", Label: "4:3 (1600×1200)", Width: 1600, Height: 1200},
	{ID: "three2", Label: "3:2 (1620×1080)", Width: 1620, Height: 1080},
	{ID: "uw", Label: "Ultrawide / 21:9 (2560×1080)", Width: 2560, Height: 1080},
	{ID: "wuxga", Label: "16:10 (1920×1200)", Width: 1920, Height: 1200},
	{ID: "a4p", Label: "A4 Portrait (2100×2970)", Width: 2100, Height: 2970},
	{ID: "a4l", Label: "A4 Landscape (2970×2100)", Width: 2970, Height: 2100},
}

// RescaleSlide rewrites every pixel-valued field on the slide so a deck
// canvas resize from oldCanvas to newCanvas leaves the visual layout
// equivalent at the new resolution. Operates in place and returns the slide
// for caller convenience. fontSize and other 1-D px values use the X factor
// (which equals Y when the aspect ratio is preserved, e.g. FHD↔2K↔4K).
//
// Caller is responsible for guarding against zero or equal sizes — no-ops
// here would still hit json round-tripping.
func RescaleSlide(sl Slide, oldCanvas, newCanvas Canvas) Slide {
	if oldCanvas.Width == 0 || oldCanvas.Height == 0 {
		return sl
	}
	sx := float64(newCanvas.Width) / float64(oldCanvas.Width)
	sy := float64(newCanvas.Height) / float64(oldCanvas.Height)
	for i := range sl.Elements {
		rescaleElement(&sl.Elements[i], sx, sy)
	}
	return sl
}

func rescaleElement(el *Element, sx, sy float64) {
	el.Position.X = scaleI(el.Position.X, sx)
	el.Position.Y = scaleI(el.Position.Y, sy)
	el.Size.W = scaleI(el.Size.W, sx)
	el.Size.H = scaleI(el.Size.H, sy)

	switch el.Type {
	case "text":
		var c TextContent
		if json.Unmarshal(el.Content, &c) == nil {
			c.FontSize = scalePxString(c.FontSize, sx)
			el.Content = remarshal(c, el.Content)
		}
	case "code":
		var c CodeContent
		if json.Unmarshal(el.Content, &c) == nil {
			c.FontSize = scalePxString(c.FontSize, sx)
			el.Content = remarshal(c, el.Content)
		}
	case "url":
		var c URLContent
		if json.Unmarshal(el.Content, &c) == nil {
			c.FontSize = scalePxString(c.FontSize, sx)
			el.Content = remarshal(c, el.Content)
		}
	case "input":
		var c InputContent
		if json.Unmarshal(el.Content, &c) == nil {
			c.FontSize = scalePxString(c.FontSize, sx)
			el.Content = remarshal(c, el.Content)
		}
	case "terminal":
		var c TerminalContent
		if json.Unmarshal(el.Content, &c) == nil {
			c.FontSize = scalePxString(c.FontSize, sx)
			c.RunFontSize = scalePxString(c.RunFontSize, sx)
			el.Content = remarshal(c, el.Content)
		}
	case "shape":
		var c ShapeContent
		if json.Unmarshal(el.Content, &c) == nil {
			c.StrokeWidth = scaleI(c.StrokeWidth, sx)
			c.Radius = scaleI(c.Radius, sx)
			el.Content = remarshal(c, el.Content)
		}
	case "container":
		var c ContainerContent
		if json.Unmarshal(el.Content, &c) == nil {
			for i := range c.Children {
				rescaleElement(&c.Children[i], sx, sy)
			}
			el.Content = remarshal(c, el.Content)
		}
	case "table":
		var c TableContent
		if json.Unmarshal(el.Content, &c) == nil {
			c.FontSize = scalePxString(c.FontSize, sx)
			c.CellPadding = scaleI(c.CellPadding, sx)
			if c.Border != nil {
				c.Border.Width = scaleI(c.Border.Width, sx)
			}
			for ri := range c.Rows {
				if c.Rows[ri].Height != nil {
					h := scaleI(*c.Rows[ri].Height, sy)
					c.Rows[ri].Height = &h
				}
				for ci := range c.Rows[ri].Cells {
					rescaleCell(&c.Rows[ri].Cells[ci], sx, sy)
				}
			}
			for ci := range c.Columns {
				if c.Columns[ci].Width != nil {
					w := scaleI(*c.Columns[ci].Width, sx)
					c.Columns[ci].Width = &w
				}
			}
			el.Content = remarshal(c, el.Content)
		}
	}
}

func rescaleCell(cell *TableCell, sx, sy float64) {
	cell.FontSize = scalePxString(cell.FontSize, sx)
	if !cell.IsContainerCell() {
		return
	}
	for ei := range cell.Elements {
		rescaleElement(&cell.Elements[ei], sx, sy)
	}
}

func scaleI(v int, factor float64) int {
	if v == 0 {
		return 0
	}
	return int(math.Round(float64(v) * factor))
}

var pxRe = regexp.MustCompile(`^\s*(-?\d+(?:\.\d+)?)\s*px\s*$`)

// scalePxString multiplies a CSS length expressed in px (e.g. "64px") by
// factor and re-emits "<int>px". Non-px units (em/rem/%) and empty strings
// are returned unchanged — they're already aspect-independent.
func scalePxString(s string, factor float64) string {
	m := pxRe.FindStringSubmatch(s)
	if m == nil {
		return s
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return s
	}
	return strconv.Itoa(int(math.Round(n*factor))) + "px"
}

// remarshal returns the JSON encoding of v, or fallback if marshaling fails
// (which it shouldn't for our content structs). Keeps the call sites tidy.
func remarshal(v any, fallback json.RawMessage) json.RawMessage {
	out, err := json.Marshal(v)
	if err != nil {
		return fallback
	}
	return out
}
