package model

import "encoding/json"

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
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Position  Position        `json:"position"`
	Size      Size            `json:"size"`
	Transform Transform       `json:"transform"`
	Align     Align           `json:"align"`
	Z         int             `json:"z"`
	Opacity   *float64        `json:"opacity,omitempty"`
	GroupID   string          `json:"groupId,omitempty"`
	Animation   *Animation      `json:"animation,omitempty"` // legacy; preserved for read-compat
	Actions     []Action        `json:"actions,omitempty"`
	InitActions []ActionTo      `json:"initActions,omitempty"` // applied at load time as instant property writes; logically part of the element's base state
	CustomCSS   string          `json:"customCSS,omitempty"`
	Content     json.RawMessage `json:"content"`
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
