package model

import (
	"encoding/json"
	"fmt"
)

const (
	CanvasWidth  = 1920
	CanvasHeight = 1080
)

type Deck struct {
	Title            string   `json:"title"`
	Author           string   `json:"author,omitempty"`
	Canvas           Canvas   `json:"canvas"`
	Slides           []string `json:"slides"`
	Theme            Theme    `json:"theme,omitempty"`
	ShowSlideNumbers bool     `json:"showSlideNumbers,omitempty"`
	// Transition is the deck-wide default applied to slides that don't define
	// their own. Per-slide Transition still overrides it.
	Transition *Transition `json:"transition,omitempty"`

	// Version is bumped by the store on every write. Clients pass it back via
	// If-Match on PUT to detect concurrent edits; older files default to 0.
	Version int64 `json:"version,omitempty"`

	// Root is the local filesystem path to the deck directory. It is populated
	// at runtime and never persisted to JSON.
	Root string `json:"-"`
}

type Canvas struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

func DefaultCanvas() Canvas {
	return Canvas{Width: CanvasWidth, Height: CanvasHeight}
}

type Theme struct {
	Background string `json:"background,omitempty"`
	FontFamily string `json:"fontFamily,omitempty"`
	Color      string `json:"color,omitempty"`
	CodeTheme  string `json:"codeTheme,omitempty"`
}

type Slide struct {
	ID         string      `json:"id"`
	Title      string      `json:"title,omitempty"`
	Background *Background `json:"background,omitempty"`
	Elements   []Element   `json:"elements"`
	Notes      string      `json:"notes,omitempty"`
	Transition *Transition `json:"transition,omitempty"`
	// Hidden: when true, the slide is excluded from the viewer and print
	// output but remains visible in the editor. Useful for drafts and
	// speaker-only material.
	Hidden bool `json:"hidden,omitempty"`
	// Version is bumped by the store on every write. Clients pass it back via
	// If-Match on PUT to detect concurrent edits; older files default to 0.
	Version int64 `json:"version,omitempty"`
}

type Transition struct {
	Type     string `json:"type"`               // none | fade | slide-left | slide-right | zoom-in | zoom-out
	Duration int    `json:"duration,omitempty"` // ms; default 400
	Easing   string `json:"easing,omitempty"`   // CSS easing; default "ease"
}

type Background struct {
	Color string `json:"color,omitempty"`
	Image string `json:"image,omitempty"`
}

type Element struct {
	ID           string          `json:"id"`
	Type         string          `json:"type"`
	Position     Position        `json:"position"`
	Size         Size            `json:"size"`
	Transform    Transform       `json:"transform"`
	Align        Align           `json:"align"`
	Z            int             `json:"z"`
	Opacity      *float64        `json:"opacity,omitempty"`
	GroupID      string          `json:"groupId,omitempty"`
	LockRatio    bool            `json:"lockRatio,omitempty"`    // when true, user resize preserves w/h ratio. Actions/init actions still set sizes freely.
	LockPosition bool            `json:"lockPosition,omitempty"` // when true, user drag/arrow-nudge can't move the element. Actions/init actions still write position freely.
	Animation    *Animation      `json:"animation,omitempty"`    // legacy; preserved for read-compat
	Actions      []Action        `json:"actions,omitempty"`
	InitActions  []ActionTo      `json:"initActions,omitempty"` // applied at load time as instant property writes; logically part of the element's base state
	CustomCSS    string          `json:"customCSS,omitempty"`
	Content      json.RawMessage `json:"content"`
}

type Animation struct {
	Trigger   string `json:"trigger"`             // "auto" | "click"
	Type      string `json:"type"`                // "fade-in" | "fly-in" | "zoom-in" | "wipe" | "spin"
	Duration  int    `json:"duration,omitempty"`  // ms; default 500
	Delay     int    `json:"delay,omitempty"`     // ms; default 0
	Direction string `json:"direction,omitempty"` // "left" | "right" | "up" | "down" (fly-in, wipe)
	Loop      bool   `json:"loop,omitempty"`      // true = infinite (spin)
}

type Position struct {
	X int `json:"x"`
	Y int `json:"y"`
}

type Size struct {
	W int `json:"w"`
	H int `json:"h"`
}

type Transform struct {
	Scale  Scale `json:"scale"`
	Rotate int   `json:"rotate"`
	Skew   Skew  `json:"skew"`
}

type Scale struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type Skew struct {
	X int `json:"x"`
	Y int `json:"y"`
}

type Align struct {
	H string `json:"h"`
	V string `json:"v"`
}

type TextContent struct {
	Markdown    string `json:"markdown"`
	FontSize    string `json:"fontSize,omitempty"`
	Color       string `json:"color,omitempty"`
	FontFamily  string `json:"fontFamily,omitempty"`
	Bold        bool   `json:"bold,omitempty"`
	Italic      bool   `json:"italic,omitempty"`
	IsPlaintext bool   `json:"isPlaintext,omitempty"`
}

type ImageContent struct {
	Src string `json:"src"`
	Fit string `json:"fit,omitempty"`
}

// GIFContent is identical to an image but the editor surfaces it as a
// distinct element type so animated GIF/PNG/WEBP files are easy to find
// in the toolbar. Renders the same <img> tag as ImageContent.
type GIFContent struct {
	Src string `json:"src"`
	Fit string `json:"fit,omitempty"`
}

type VideoContent struct {
	Src      string `json:"src"`
	Fit      string `json:"fit,omitempty"`      // contain | cover
	Controls bool   `json:"controls,omitempty"` // show native controls
	Autoplay bool   `json:"autoplay,omitempty"`
	Loop     bool   `json:"loop,omitempty"`
	Muted    bool   `json:"muted,omitempty"`
	Poster   string `json:"poster,omitempty"`
}

type AudioContent struct {
	Src      string `json:"src"`
	Controls bool   `json:"controls,omitempty"`
	Autoplay bool   `json:"autoplay,omitempty"`
	Loop     bool   `json:"loop,omitempty"`
	Muted    bool   `json:"muted,omitempty"`
}

type ShapeContent struct {
	Shape       string `json:"shape"`
	Fill        string `json:"fill,omitempty"`
	Stroke      string `json:"stroke,omitempty"`
	StrokeWidth int    `json:"strokeWidth,omitempty"`
	Radius      int    `json:"radius,omitempty"`
}

type CodeContent struct {
	Name       string `json:"name,omitempty"`
	Language   string `json:"language,omitempty"`
	Source     string `json:"source"`
	Theme      string `json:"theme,omitempty"`
	FontSize   string `json:"fontSize,omitempty"`
	FontFamily string `json:"fontFamily,omitempty"`
	Background string `json:"background,omitempty"`
	Editable   bool   `json:"editable,omitempty"`
	Dynamic    bool   `json:"dynamic,omitempty"`
	File       string `json:"file,omitempty"`
	StartLine  int    `json:"startLine,omitempty"`
	Lines      int    `json:"lines,omitempty"`
	SaveFile   string `json:"saveFile,omitempty"`
}

type EmbedContent struct {
	HTML string `json:"html"`
}

// TableContent is a data-table grid of cells. v1 cells hold markdown only;
// the cell shape is reserved (TableCell.Elements is unused in v1) so a
// future "layout grid" feature can put arbitrary elements in a cell without
// migrating existing decks.
type TableContent struct {
	Rows        []TableRow    `json:"rows"`
	Columns     []TableColumn `json:"columns,omitempty"`
	HeaderRow   bool          `json:"headerRow,omitempty"`
	Border      *TableBorder  `json:"border,omitempty"`
	CellPadding int           `json:"cellPadding,omitempty"`
	FontSize    string        `json:"fontSize,omitempty"`
	FontFamily  string        `json:"fontFamily,omitempty"`
	Color       string        `json:"color,omitempty"`
}

type TableRow struct {
	Cells  []TableCell `json:"cells"`
	Height *int        `json:"height,omitempty"` // nil = auto-fit; pixels = pinned
}

type TableCell struct {
	// Mode selects how the cell renders. Empty / "markdown" → Markdown is
	// rendered (default). "container" → cell behaves like a Container
	// element: children live in cell.Elements with positions relative to
	// the cell's content box.
	Mode       string `json:"mode,omitempty"`
	Markdown   string `json:"markdown,omitempty"`
	Align      string `json:"align,omitempty"`      // left | center | right (overrides table default)
	VAlign     string `json:"vAlign,omitempty"`     // top | middle | bottom (overrides table default)
	Color      string `json:"color,omitempty"`      // text color override
	Background string `json:"background,omitempty"` // cell fill
	FontSize   string `json:"fontSize,omitempty"`   // overrides table fontSize
	FontFamily string `json:"fontFamily,omitempty"` // overrides table fontFamily
	// Elements: only consulted when Mode == "container". Children with
	// positions relative to the cell's content box (top-left after padding).
	// Containers and tables are rejected as children at write time.
	Elements     []Element `json:"elements,omitempty"`
	ClipOverflow *bool     `json:"clipOverflow,omitempty"` // container mode; default true
}

// IsContainerCell reports whether the cell renders child Elements instead
// of Markdown. Centralised so renderers and validators stay consistent.
func (c TableCell) IsContainerCell() bool {
	return c.Mode == "container"
}

type TableColumn struct {
	Width *int `json:"width,omitempty"` // nil = auto/equal share
}

type TableBorder struct {
	Color string `json:"color,omitempty"`
	Width int    `json:"width,omitempty"`
}

// ContainerContent groups other elements. Children's Position is interpreted
// relative to the container's top-left in canvas pixels. Children outside the
// container box are clipped (overflow:hidden). Containers may not be nested.
//
// Shape controls the container's visual bounds. "" / "rect" (default) is the
// rectangular container box; "ellipse" rounds the box into an ellipse (full
// circle when W==H), affecting both background painting and child clipping.
type ContainerContent struct {
	Children     []Element   `json:"children"`
	Background   *Background `json:"background,omitempty"`
	ClipOverflow *bool       `json:"clipOverflow,omitempty"` // default true
	Shape        string      `json:"shape,omitempty"`        // "" | "rect" | "ellipse"
}

// ContainerChildren returns the parsed children of a container element, or
// nil for non-container elements / parse errors. The returned slice is
// freshly allocated; mutating it does not affect el.Content.
func ContainerChildren(el Element) []Element {
	if el.Type != "container" || len(el.Content) == 0 {
		return nil
	}
	var c ContainerContent
	if err := json.Unmarshal(el.Content, &c); err != nil {
		return nil
	}
	return c.Children
}

// TableCells parses a table element's cells into a flat slice of
// (rowIndex, colIndex, cell) tuples. Returns nil for non-table elements
// or parse failures.
func TableCells(el Element) []TableCell {
	if el.Type != "table" || len(el.Content) == 0 {
		return nil
	}
	var c TableContent
	if err := json.Unmarshal(el.Content, &c); err != nil {
		return nil
	}
	out := make([]TableCell, 0)
	for _, row := range c.Rows {
		out = append(out, row.Cells...)
	}
	return out
}

// ValidateNoNestedContainers enforces flatness across both Container
// elements and container-mode table cells:
//   - A Container's children may not include another Container.
//   - A container-cell's elements may not include a Container or a Table.
//   - A Container's children may not include a Table (mirrors the cell rule
//     so users can't smuggle a table inside a container that the editor
//     would later refuse to nest).
func ValidateNoNestedContainers(elements []Element) error {
	for _, el := range elements {
		switch el.Type {
		case "container":
			for _, ch := range ContainerChildren(el) {
				if ch.Type == "container" {
					return fmt.Errorf("container %s contains nested container %s", el.ID, ch.ID)
				}
				if ch.Type == "table" {
					return fmt.Errorf("container %s contains table %s; tables can't be nested inside containers", el.ID, ch.ID)
				}
			}
		case "table":
			for _, cell := range TableCells(el) {
				if !cell.IsContainerCell() {
					continue
				}
				for _, ch := range cell.Elements {
					if ch.Type == "container" {
						return fmt.Errorf("table %s contains container cell with nested container %s", el.ID, ch.ID)
					}
					if ch.Type == "table" {
						return fmt.Errorf("table %s contains container cell with nested table %s", el.ID, ch.ID)
					}
				}
			}
		}
	}
	return nil
}

type MermaidContent struct {
	Source     string `json:"source"`
	Theme      string `json:"theme,omitempty"`
	Background string `json:"background,omitempty"`
}

type URLContent struct {
	Text       string `json:"text"`
	URL        string `json:"url"`
	FontSize   string `json:"fontSize,omitempty"`
	Color      string `json:"color,omitempty"`
	FontFamily string `json:"fontFamily,omitempty"`
	Bold       bool   `json:"bold,omitempty"`
	Italic     bool   `json:"italic,omitempty"`
}

type QRCodeContent struct {
	Text            string `json:"text"`
	ErrorCorrection string `json:"errorCorrection,omitempty"` // L | M | Q | H (default M)
	Background      string `json:"background,omitempty"`      // default #ffffff
	Foreground      string `json:"foreground,omitempty"`      // default #000000
	Margin          int    `json:"margin,omitempty"`          // module-count margin; default 4
}

type TerminalContent struct {
	Command       string `json:"command"`
	Cwd           string `json:"cwd,omitempty"`
	AutoRun       bool   `json:"autoRun,omitempty"`
	HideCommand   bool   `json:"hideCommand,omitempty"`
	RunButtonH    string `json:"runButtonH,omitempty"` // left | center | right (default: right)
	RunFontSize   string `json:"runFontSize,omitempty"`
	RunFontFamily string `json:"runFontFamily,omitempty"`
	Prompt        string `json:"prompt,omitempty"`
	FontSize      string `json:"fontSize,omitempty"`
	FontFamily    string `json:"fontFamily,omitempty"`
	Background    string `json:"background,omitempty"`
	Color         string `json:"color,omitempty"`
	UseCode       string `json:"useCode,omitempty"`    // name of code element to splice before run
	TargetFile    string `json:"targetFile,omitempty"` // override file path (relative to deck); falls back to code's file when dynamic
	ShowExitCode  bool   `json:"showExitCode,omitempty"`
}
