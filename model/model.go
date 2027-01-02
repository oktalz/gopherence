package model

import (
	"encoding/json"
	"fmt"
	"slices"
)

const (
	CanvasWidth  = 1920
	CanvasHeight = 1080
)

type Deck struct {
	// Version comes first deliberately. The store's readDeckVersion path
	// peeks the version field through a streaming json.Decoder; with the
	// field at JSON-position 1, the probe reads ~30 bytes instead of the
	// whole file. Bumped by the store on every write; clients echo it on
	// If-Match PUTs so concurrent edits are caught.
	Version int64 `json:"version,omitempty"`

	Title            string   `json:"title"`
	Author           string   `json:"author,omitempty"`
	Canvas           Canvas   `json:"canvas"`
	Slides           []string `json:"slides"`
	Theme            Theme    `json:"theme"`
	ShowSlideNumbers bool     `json:"showSlideNumbers,omitempty"`
	// Vars are deck-wide values for {{deck.<name>}} placeholders (see vars.go).
	Vars map[string]string `json:"vars,omitempty"`
	// Transition is the deck-wide default applied to slides that don't define
	// their own. Per-slide Transition still overrides it.
	Transition *Transition `json:"transition,omitempty"`

	// ViewerAuth gates the public viewer (/, /view, /print) behind a login
	// when set. Zero value (nil or Mode=="" / "off") means no gate — the
	// pre-feature behavior is preserved for every existing deck.
	ViewerAuth *ViewerAuth `json:"viewerAuth,omitempty"`

	// TempContext controls the shared /tmp/slides-<ID> root used by named
	// useTmp+context terminal runs. Zero value (nil) is the default: persistent
	// across server restarts so named contexts survive a stop/start cycle.
	// Setting Persistent=false makes each process boot allocate a fresh
	// ephemeral root (pre-feature behavior).
	TempContext *TempContext `json:"tempContext,omitempty"`

	// UniqueSession, when Enabled, gives every identity its own private
	// workspace: a copy of assets/ plus its own named tmp contexts. All
	// terminal runs then happen in the caller's workspace and stay private
	// (no broadcast, no replay). Nil / disabled keeps the shared behaviour.
	UniqueSession *UniqueSession `json:"uniqueSession,omitempty"`

	// Root is the local filesystem path to the deck directory. It is populated
	// at runtime and never persisted to JSON.
	Root string `json:"-"`

	// ActiveSlideID is set by the renderer before each slide is processed so
	// element renderers (notably code elements linked to a terminal's tmp dir)
	// can identify which slide they're being rendered for. Not persisted.
	ActiveSlideID string `json:"-"`

	// TmpFileReader, when non-nil, reads a file from the most recent useTmp
	// run for the (slideID, terminalElID) pair. Used by renderCode when a code
	// element sets FromTerminalID. Returns (nil, error) when there's no tmp
	// dir yet (e.g. first render before any run). Not persisted.
	TmpFileReader func(slideID, terminalElID, path string) ([]byte, error) `json:"-"`
	// TmpContextReader, when non-nil, reads a file from a named shared tmp
	// context. Used by renderCode when a code element sets FromContext. Returns
	// (nil, error) when the context dir doesn't exist yet. Not persisted.
	TmpContextReader func(context, path string) ([]byte, error) `json:"-"`
	// TerminalRunReader, when non-nil, returns the persisted output of the
	// most recent run for a (slideID, terminalElID) pair. Used by
	// renderTerminal so print and the initial viewer render include the run
	// output without waiting for client-side JS. Returns (_, false) when no
	// run has been recorded yet. Not persisted.
	TerminalRunReader func(slideID, terminalElID string) (TerminalRunOutput, bool) `json:"-"`
	// TakePoster, when non-nil, renders the poster frame of a terminal
	// recording element as SVG. Used by renderTake so the editor, print and
	// the viewer's first paint show the recording without the player.
	// Returns (nil, false) when the recording can't be read. Not persisted.
	TakePoster func(c TakeContent) ([]byte, bool) `json:"-"`
}

// Clone returns a copy of the deck the caller can mutate freely: the Slides
// slice and every pointer-valued config section are duplicated. The
// runtime-only function fields are shared — they're stateless readers.
func (d Deck) Clone() Deck {
	out := d
	out.Slides = slices.Clone(d.Slides)
	if d.Transition != nil {
		out.Transition = new(*d.Transition)
	}
	if d.ViewerAuth != nil {
		va := *d.ViewerAuth
		va.Fields = slices.Clone(d.ViewerAuth.Fields)
		out.ViewerAuth = &va
	}
	if d.TempContext != nil {
		out.TempContext = new(*d.TempContext)
	}
	if d.UniqueSession != nil {
		out.UniqueSession = new(*d.UniqueSession)
	}
	return out
}

// TerminalRunLine is one captured line of a previously-run terminal element.
// Mirrors the handler-side TerminalLine so render/ can stay free of the
// handlers package dependency.
type TerminalRunLine struct {
	Stream string // "stdout" | "stderr" | "status"
	Text   string
	Color  string // only set for "status" lines
}

// TerminalRunOutput is the result of the most recent run for a terminal
// element. ShowExit follows the element's content setting and is applied by
// the renderer (not stored here).
type TerminalRunOutput struct {
	Lines []TerminalRunLine
	Exit  int
}

type Canvas struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// ViewerAuth controls the public-viewer login gate.
//
//   - "off" (or zero value): no gate. Anyone with the URL can view.
//   - "shared": one passcode for everyone. The user picks any username on
//     login (used for presence/audit). Secret lives in .viewer-passcode.json.
//   - "users": per-user accounts in .viewer-users.json. Each user has their
//     own bcrypt-hashed password.
//
// The mode is on-disk in deck.json; secrets are sidecars so the manifest
// stays safe to commit.
//
// Fields is the list of extra inputs the login page renders below the
// passcode (e.g. phone, employee ID). Captured per session — values live
// in the auth token and ride along on presence so /admin can see them.
// They are NOT persisted past the session.
type ViewerAuth struct {
	Mode   string            `json:"mode"`
	Fields []ViewerAuthField `json:"fields,omitempty"`
}

// ViewerAuthField defines one extra input on the viewer-login form.
//
//   - Name is the machine key used in the wire payload and in CSV
//     headers; lowercase, no spaces.
//   - Label is shown next to the input.
//   - Type drives the HTML input type (text|email|tel|number); on phone
//     keyboards "tel" and "number" pop the numeric pad.
//   - Required, when true, rejects empty submissions on the server.
//   - Placeholder is the grey hint text rendered inside the input.
type ViewerAuthField struct {
	Name        string `json:"name"`
	Label       string `json:"label"`
	Type        string `json:"type"`
	Required    bool   `json:"required,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
}

const (
	ViewerAuthOff    = "off"
	ViewerAuthShared = "shared"
	ViewerAuthUsers  = "users"
)

// ViewerAuthMode returns the configured mode, treating nil/empty as "off".
func (d Deck) ViewerAuthMode() string {
	if d.ViewerAuth == nil || d.ViewerAuth.Mode == "" {
		return ViewerAuthOff
	}
	return d.ViewerAuth.Mode
}

// TempContext is the deck-level setting that controls the shared tmp root for
// named-context terminal runs (useTmp + context). When Persistent is true the
// server reuses /tmp/slides-<ID> across restarts, so named contexts keep their
// files. When false, every process boot picks a fresh throwaway ID and the
// dir is wiped on shutdown.
//
// ID is the ULID slug used in the directory name. It is generated lazily by
// the server on first use under persistent mode and written back into deck.json
// so subsequent boots find the same dir. Empty when no persistent root has
// been allocated yet.
// UniqueSession configures per-identity workspaces (see Deck.UniqueSession).
//
//   - Header empty: one workspace per user — the logged-in username, or in
//     --no-admin mode the email the browser sends.
//   - Header set (e.g. "X-Remote-User"): one workspace per distinct value of
//     that request header, for decks behind an authenticating proxy.
//
// Workspaces live until the server process exits.
type UniqueSession struct {
	Enabled bool   `json:"enabled"`
	Header  string `json:"header,omitempty"`
}

// UniqueSessionEnabled reports whether per-identity workspaces are on.
func (d Deck) UniqueSessionEnabled() bool {
	return d.UniqueSession != nil && d.UniqueSession.Enabled
}

type TempContext struct {
	Persistent bool   `json:"persistent"`
	ID         string `json:"id,omitempty"`
}

// TempContextPersistent reports whether the deck wants the shared tmp root to
// survive server restarts. Defaults to true so existing decks (no field set)
// and freshly-created decks both get the more useful behavior; flip the field
// off explicitly to opt out.
func (d Deck) TempContextPersistent() bool {
	return d.TempContext == nil || d.TempContext.Persistent
}

func DefaultCanvas() Canvas {
	return Canvas{Width: CanvasWidth, Height: CanvasHeight}
}

type Theme struct {
	Background string `json:"background,omitempty"`
	FontFamily string `json:"fontFamily,omitempty"`
	FontSize   string `json:"fontSize,omitempty"`
	Color      string `json:"color,omitempty"`
	CodeTheme  string `json:"codeTheme,omitempty"`
	// MermaidTheme / MermaidLook / MermaidLayout are the deck-wide defaults
	// for mermaid elements that don't set their own (see MermaidOptions).
	MermaidTheme  string `json:"mermaidTheme,omitempty"`
	MermaidLook   string `json:"mermaidLook,omitempty"`
	MermaidLayout string `json:"mermaidLayout,omitempty"`
	// TerminalFontFamily / TerminalFontSize are the deck-wide defaults for
	// terminal elements that don't set their own. Empty means "use the built-in
	// default" (DefaultTerminalFontFamily / DefaultThemeFontSize). Terminals are
	// given their own deck-level knobs — separate from Theme.FontFamily/FontSize,
	// which target plain text — because a deck's body font and its monospace
	// terminal font are almost never the same.
	TerminalFontFamily string `json:"terminalFontFamily,omitempty"`
	TerminalFontSize   string `json:"terminalFontSize,omitempty"`
	// RunLabel / StopLabel replace the terminal button texts deck-wide
	// (translation, or a bare symbol). Empty keeps the built-in texts.
	RunLabel  string `json:"runLabel,omitempty"`
	StopLabel string `json:"stopLabel,omitempty"`
	// OutsideColor paints the letterbox area shown by the viewer and print
	// pages when the viewport doesn't match the canvas aspect ratio. Empty
	// keeps the built-in defaults (#111 viewer, #555 print).
	OutsideColor string `json:"outsideColor,omitempty"`
	// OutsideCustomCSS is a freeform CSS declaration list applied to the
	// letterbox area (body/page background) on viewer and print. Mirrors
	// CustomCSS but for the area outside the slide canvas — useful for
	// gradients or background-image escape hatches.
	OutsideCustomCSS string `json:"outsideCustomCSS,omitempty"`
	// CustomCSS is a freeform CSS declaration list applied to every slide's
	// canvas root after the structured background fields. Useful for
	// background-image gradients and other escape-hatch styling. A per-slide
	// CustomCSS is appended afterwards and overrides this.
	CustomCSS string `json:"customCSS,omitempty"`
}

// DefaultThemeFontSize is the deck-wide default applied to text/url elements
// when neither the element nor the deck theme specify a font size. Code,
// terminal, table, and chart elements have their own type-appropriate
// defaults and do NOT fall through to this value.
const DefaultThemeFontSize = "64px"

// ThemeFontSize returns the cascade for plain text-like elements:
// element-local override > deck Theme.FontSize > built-in default.
// elFontSize may be an empty string when the element has no override.
func ThemeFontSize(deck Deck, elFontSize string) string {
	if elFontSize != "" {
		return elFontSize
	}
	if deck.Theme.FontSize != "" {
		return deck.Theme.FontSize
	}
	return DefaultThemeFontSize
}

// DefaultTerminalFontFamily is the built-in monospace stack used by terminal
// elements when neither the element nor the deck theme sets one. Liberation
// Mono ships embedded (ui/static/fonts.css) so editor, viewer and PDF/PNG
// export render it with identical metrics on every OS; the rest are system
// fallbacks. Keep this in sync with DEFAULT_TERMINAL_FONT in ui/static/editor.js.
const DefaultTerminalFontFamily = `"Liberation Mono", ui-monospace, SFMono-Regular, Menlo, monospace`

// TerminalFontFamily returns the cascade for a terminal element's font:
// element override > deck Theme.TerminalFontFamily > built-in default.
func TerminalFontFamily(deck Deck, elFontFamily string) string {
	if elFontFamily != "" {
		return elFontFamily
	}
	if deck.Theme.TerminalFontFamily != "" {
		return deck.Theme.TerminalFontFamily
	}
	return DefaultTerminalFontFamily
}

// TerminalFontSize returns the cascade for a terminal element's font size:
// element override > deck Theme.TerminalFontSize > deck Theme.FontSize >
// built-in default. The Theme.FontSize tier is retained for backward-compat
// with decks authored before a terminal-specific default existed.
func TerminalFontSize(deck Deck, elFontSize string) string {
	if elFontSize != "" {
		return elFontSize
	}
	if deck.Theme.TerminalFontSize != "" {
		return deck.Theme.TerminalFontSize
	}
	if deck.Theme.FontSize != "" {
		return deck.Theme.FontSize
	}
	return DefaultThemeFontSize
}

type Slide struct {
	// Version comes first deliberately. The store's readSlideVersion path
	// peeks the version field through a streaming json.Decoder; with the
	// field at JSON-position 1, the probe reads ~30 bytes instead of the
	// whole slide. Bumped by the store on every write; clients echo it on
	// If-Match PUTs so concurrent edits are caught.
	Version int64 `json:"version,omitempty"`

	ID         string      `json:"id"`
	Title      string      `json:"title,omitempty"`
	Background *Background `json:"background,omitempty"`
	// CustomCSS is a freeform CSS declaration list appended to this slide's
	// canvas root style after the structured background fields and the deck
	// Theme.CustomCSS. Use this for things the structured fields can't
	// express, e.g. `background-image: radial-gradient(...);`.
	CustomCSS string `json:"customCSS,omitempty"`
	// OutsideColor overrides the deck Theme.OutsideColor (the letterbox area the
	// viewer paints around the scaled canvas) for this slide only. Empty falls
	// back to the deck default, then the viewer's built-in #111.
	OutsideColor string    `json:"outsideColor,omitempty"`
	Elements     []Element `json:"elements"`
	// Actions is the slide-level animation timeline. Each entry targets one
	// element by ID via SlideAction.Target. Trigger="init" entries are applied
	// instantly to the target's base state before the playable timeline runs.
	Actions []SlideAction `json:"actions,omitempty"`
	// LoopActions: in the viewer/presenter the slide's on-load timeline (auto
	// actions and the after/with-previous chains hanging off them) restarts
	// from the base state each time it finishes. The first advance stops the
	// loop (it counts as one click step, so presenter and audience stay in
	// sync); leaving the slide stops it too. Print ignores it.
	LoopActions bool        `json:"loopActions,omitempty"`
	Notes       string      `json:"notes,omitempty"`
	Transition  *Transition `json:"transition,omitempty"`
	// Hidden: when true, the slide is excluded from the viewer and print
	// output but remains visible in the editor. Useful for drafts and
	// speaker-only material.
	Hidden bool `json:"hidden,omitempty"`
	// HideInPrint: the slide shows in the viewer/presenter but is left out of
	// print and every print-derived export (PDF, PNG). For live-only
	// material: demos, "questions?" slides, interactive bits.
	HideInPrint bool `json:"hideInPrint,omitempty"`
	// HideInView: the slide is left out of the viewer/presenter (and the
	// offline HTML bundle) but is printed. For handout-only material:
	// references, appendices, dense detail you don't present.
	HideInView bool `json:"hideInView,omitempty"`
	// OnlyIf leaves the slide out unless a deck value matches: "name=value",
	// "name!=value" or "name" (any value). See Slide.Excluded.
	OnlyIf string `json:"onlyIf,omitempty"`

	// Template: when true, this slide is offered as a starting point in the
	// editor's "add slide" picker (the new slide is a copy of it). Editor-only
	// affordance; the viewer/print ignore it.
	Template bool `json:"template,omitempty"`

	// ActionsRaw is the pre-marshalled JSON of the non-init actions
	// timeline (what the renderer embeds in data-slide-actions on the
	// canvas root). Populated by the store at load time so the per-render
	// json.Marshal in slideHTML becomes a no-op. `json:"-"` keeps it out
	// of on-disk serialization and HTTP responses. May be nil if the
	// slide has no non-init actions or if it was constructed outside the
	// store (tests / direct model use) — render.slideHTML falls back to
	// marshalling on demand in that case.
	ActionsRaw []byte `json:"-"`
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
	ID string `json:"id"`
	// Name is an optional author-facing label shown in the inspector, action
	// target lists, etc. so an element is easy to recognise. It is NOT an
	// identifier: references (action targets, group ids, click-action gotos)
	// all key off ID, so renaming never has to cascade.
	Name         string    `json:"name,omitempty"`
	Type         string    `json:"type"`
	Position     Position  `json:"position"`
	Size         Size      `json:"size"`
	Transform    Transform `json:"transform"`
	Align        Align     `json:"align"`
	Z            int       `json:"z"`
	Opacity      *float64  `json:"opacity,omitempty"`
	GroupID      string    `json:"groupId,omitempty"`
	LockRatio    bool      `json:"lockRatio,omitempty"`    // when true, user resize preserves w/h ratio. Slide actions still set sizes freely.
	LockPosition bool      `json:"lockPosition,omitempty"` // when true, user drag/arrow-nudge can't move the element. Slide actions still write position freely.
	// Padding is the inner padding on the element box; rendered with box-sizing:border-box so it eats into the visible content area without changing position/size
	Padding     *Padding        `json:"padding,omitempty"`
	CustomCSS   string          `json:"customCSS,omitempty"`
	ClickAction *ClickAction    `json:"clickAction,omitempty"` // viewer-side click handler; nil = no action
	Content     json.RawMessage `json:"content"`
}

// ClickAction makes an element act as a navigation control in the viewer.
// The editor never invokes it (selection-on-click still wins); only the
// viewer wires it up. Kind is one of:
//
//   - "next":   advance one click-step / one slide (same as the next-slide key)
//   - "prev":   go back one click-step / one slide
//   - "menu":   open the slide-picker overlay
//   - "ask":    open a dialog with Fields and store the answers as
//     {{session.<name>}} values in the viewer's browser
//   - "goto":   jump to the slide whose ID is SlideID; falls back to the
//     1-based index in SlideIndex when SlideID is empty.
//   - "toggle": switch {{session.<Var>}} between Value and empty in the
//     viewer's browser.
//
// An unknown Kind renders as no-op (cursor still becomes pointer in the
// editor preview but the viewer ignores the click). New kinds can be added
// without a migration since this is a discriminated union by string.
type ClickAction struct {
	Kind       string `json:"kind"`
	SlideID    string `json:"slideId,omitempty"`    // for kind="goto"
	SlideIndex int    `json:"slideIndex,omitempty"` // 1-based fallback for kind="goto" when SlideID is empty
	// OnlyIf makes the action apply only when a deck value matches (the
	// forms of Slide.OnlyIf); otherwise Else applies, which may carry its
	// own OnlyIf. The server decides, so every viewer gets the same action.
	OnlyIf string       `json:"onlyIf,omitempty"`
	Else   *ClickAction `json:"else,omitempty"`
	// Fields are the inputs of the kind="ask" dialog; each answer becomes
	// the {{session.<name>}} value in the viewer's own browser.
	Fields []AskField `json:"fields,omitempty"`
	// Remember keeps the answers in the browser's local storage (kind="ask",
	// kind="toggle"). Off: they last as long as the browser tab.
	Remember bool `json:"remember,omitempty"`
	// Var and Value are the session variable of kind="toggle" and its "on"
	// value ("on" when empty).
	Var   string `json:"var,omitempty"`
	Value string `json:"value,omitempty"`
}

// AskField is one input of an "ask" dialog.
type AskField struct {
	Name     string `json:"name"`
	Label    string `json:"label,omitempty"`
	Required bool   `json:"required,omitempty"`
}

// TerminalCapture saves a successful run's output as {{session.<Var>}} in the
// viewer's browser: the whole output, or with Path one value of JSON output
// (dot path, e.g. "status.podIP" or "items.0.metadata.name").
type TerminalCapture struct {
	Var  string `json:"var"`
	Path string `json:"path,omitempty"`
}

// Padding is the per-side inner padding (in canvas px) applied to an element's
// outer box. All fields default to 0 when nil/zero. The struct is a pointer on
// Element so omitting it round-trips as no field at all rather than four
// explicit zeros — keeps existing slide JSON noise-free.
type Padding struct {
	Top    int `json:"top,omitempty"`
	Right  int `json:"right,omitempty"`
	Bottom int `json:"bottom,omitempty"`
	Left   int `json:"left,omitempty"`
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
	// Placeholders opts this element into session placeholders
	// ({{user.name}}, {{header.X-Foo}}, ...; see handlers/placeholders.go).
	// Off by default so literal braces (Go templates, Helm, Mustache) are
	// shown as written.
	Placeholders bool `json:"placeholders,omitempty"`
}

type ImageContent struct {
	Src string `json:"src"`
	Fit string `json:"fit,omitempty"`
	// Shape clips the rendered image to a non-rectangular outline.
	// "" / "rect" leave the image as a rectangle; "ellipse" clips to a
	// circle/ellipse via border-radius:50% on the wrapper. Mirrors the
	// container's Shape field for consistency.
	Shape string `json:"shape,omitempty"`
}

// GIFContent is identical to an image but the editor surfaces it as a
// distinct element type so animated GIF/PNG/WEBP files are easy to find
// in the toolbar. Renders the same <img> tag as ImageContent.
type GIFContent struct {
	Src   string `json:"src"`
	Fit   string `json:"fit,omitempty"`
	Shape string `json:"shape,omitempty"` // see ImageContent.Shape
}

type VideoContent struct {
	Src      string `json:"src"`
	Fit      string `json:"fit,omitempty"`      // contain | cover
	Controls bool   `json:"controls,omitempty"` // show native controls
	Autoplay bool   `json:"autoplay,omitempty"`
	// AutoplayDelay delays autoplay by this many milliseconds after the slide
	// renders. Renderer emits data-autoplay-delay; the viewer schedules .play()
	// instead of relying on the browser's autoplay attribute.
	AutoplayDelay int    `json:"autoplayDelay,omitempty"`
	Loop          bool   `json:"loop,omitempty"`
	Muted         bool   `json:"muted,omitempty"`
	Poster        string `json:"poster,omitempty"`
}

// TakeContent is a terminal recording played by the gotake player
// (github.com/oktalz/go-take). Src is a .take or asciicast (.cast) asset.
// StartAt, StopAt and Poster take seconds ("12.5") or a marker label from
// the recording, the same values the player's data attributes accept.
// Poster is the frame shown before playback, in the editor and in
// print/PDF; empty falls back to StopAt, then to the end of the recording.
type TakeContent struct {
	Src      string `json:"src"`
	Autoplay bool   `json:"autoplay,omitempty"`
	// AutoplayDelay — see VideoContent.AutoplayDelay.
	AutoplayDelay int     `json:"autoplayDelay,omitempty"`
	Loop          bool    `json:"loop,omitempty"`
	HideControls  bool    `json:"hideControls,omitempty"`
	Speed         float64 `json:"speed,omitempty"`         // 0 = 1x
	IdleTimeLimit float64 `json:"idleTimeLimit,omitempty"` // cap pauses (s); 0 = the recording's own limit
	StartAt       string  `json:"startAt,omitempty"`
	StopAt        string  `json:"stopAt,omitempty"`
	Poster        string  `json:"poster,omitempty"`
}

type AudioContent struct {
	Src      string `json:"src"`
	Controls bool   `json:"controls,omitempty"`
	Autoplay bool   `json:"autoplay,omitempty"`
	// AutoplayDelay — see VideoContent.AutoplayDelay.
	AutoplayDelay int  `json:"autoplayDelay,omitempty"`
	Loop          bool `json:"loop,omitempty"`
	Muted         bool `json:"muted,omitempty"`
	// Display selects the audio widget style:
	//   "" / "bar"    — native browser control bar (default)
	//   "button"      — a single round play/pause button
	//   "icon"        — small speaker icon (click to play/pause)
	//   "invisible"   — no visible UI; audio stays in DOM for actions
	Display string `json:"display,omitempty"`
	// Hidden is the legacy invisible flag; superseded by Display="invisible"
	// but still honored when loading older decks.
	Hidden bool `json:"hidden,omitempty"`
	// Restart starts the track at 0 on every visit of its slide.
	Restart bool `json:"restart,omitempty"`
	// AutoplayVar: the track plays on slide enter while the viewer's
	// {{session.<name>}} is set. The viewer decides, not the author.
	AutoplayVar string `json:"autoplayVar,omitempty"`
}

// HiddenInView reports whether the slide is skipped by the viewer/presenter.
func (s *Slide) HiddenInView() bool { return s.Hidden || s.HideInView }

// HiddenInPrint reports whether the slide is skipped by print and the
// print-derived exports (PDF, PNG).
func (s *Slide) HiddenInPrint() bool { return s.Hidden || s.HideInPrint }

// TTSContent speaks Text via the browser's Web Speech API (SpeechSynthesis).
// Shape mirrors AudioContent: same Display modes, Autoplay/AutoplayDelay/Loop
// semantics, and the same "invisible in viewer but in DOM" trick so the
// run-all-media action can reach it.
//
// Voice is matched by display name (e.g. "Google US English"); Lang is a
// BCP-47 hint ("en-US") used when the named voice isn't available. Rate
// (0.1–10), Pitch (0–2), Volume (0–1) match SpeechSynthesisUtterance.
type TTSContent struct {
	Text          string  `json:"text"`
	Voice         string  `json:"voice,omitempty"`
	Lang          string  `json:"lang,omitempty"`
	Rate          float64 `json:"rate,omitempty"`
	Pitch         float64 `json:"pitch,omitempty"`
	Volume        float64 `json:"volume,omitempty"`
	Autoplay      bool    `json:"autoplay,omitempty"`
	AutoplayDelay int     `json:"autoplayDelay,omitempty"`
	Loop          bool    `json:"loop,omitempty"`
	// Display: "" / "button" (default) | "icon" | "invisible".
	// No "bar" mode — SpeechSynthesis has no native UI to expose.
	Display string `json:"display,omitempty"`
}

type ShapeContent struct {
	Shape       string `json:"shape"`
	Fill        string `json:"fill,omitempty"`
	Stroke      string `json:"stroke,omitempty"`
	StrokeWidth int    `json:"strokeWidth,omitempty"`
	Radius      int    `json:"radius,omitempty"`
	// Image, when non-empty, fills the shape with an SVG <pattern> sourced
	// from this asset path or URL instead of the solid Fill color. Stroke is
	// still drawn on top. Ignored for shape="line" (no fill area).
	Image    string `json:"image,omitempty"`
	ImageFit string `json:"imageFit,omitempty"` // "" / "cover" / "contain" — defaults to cover

	// Line-only geometry (shape="line"). A line is a 1-D primitive defined by
	// two endpoints in owner-local coordinates (same space as Element.Position).
	// The editor keeps Element.Position/Size in sync as the padded bounding box
	// of From/To, so the rest of the system treats a line like any other box.
	// An endpoint may be bound to an anchor on a sibling element; the editor
	// resolves bindings and persists the resolved coordinates, so the renderer
	// only needs From/To.
	From       *LinePoint `json:"from,omitempty"`
	To         *LinePoint `json:"to,omitempty"`
	StartArrow bool       `json:"startArrow,omitempty"`
	EndArrow   bool       `json:"endArrow,omitempty"`
}

// LinePoint is one endpoint of a line shape, in owner-local canvas pixels.
type LinePoint struct {
	X    float64   `json:"x"`
	Y    float64   `json:"y"`
	Bind *LineBind `json:"bind,omitempty"`
}

// LineBind attaches a line endpoint to an anchor on a sibling element. Anchor
// is one of: c, n, e, s, w, ne, nw, se, sw.
type LineBind struct {
	ElementID string `json:"elementId"`
	Anchor    string `json:"anchor"`
}

type CodeContent struct {
	Language   string `json:"language,omitempty"`
	Source     string `json:"source"`
	Theme      string `json:"theme,omitempty"`
	FontSize   string `json:"fontSize,omitempty"`
	FontFamily string `json:"fontFamily,omitempty"`
	Background string `json:"background,omitempty"`
	Editable   bool   `json:"editable,omitempty"`
	Dynamic    bool   `json:"dynamic,omitempty"`
	// Copy, when true, renders a "copy to clipboard" button in the top-right
	// corner of the code box (viewer + editor preview). Clicking it copies the
	// element's current source text.
	Copy bool `json:"copy,omitempty"`
	// ScrollToEnd, when true, scrolls the rendered code box to its bottom on
	// load so the tail of a long snippet (e.g. the interesting part of a big
	// Go example) is visible without manual scrolling. The box still scrolls
	// freely afterwards.
	ScrollToEnd bool `json:"scrollToEnd,omitempty"`
	// HideScrollbarX / HideScrollbarY hide the horizontal / vertical scrollbar
	// chrome of the code box while keeping it scrollable. Handy on slides where
	// a scrollbar is visual noise. Honored in editor, viewer and PDF/PNG export
	// (all Chrome-based); Firefox can only hide both axes at once.
	HideScrollbarX bool   `json:"hideScrollbarX,omitempty"`
	HideScrollbarY bool   `json:"hideScrollbarY,omitempty"`
	File           string `json:"file,omitempty"`
	StartLine      int    `json:"startLine,omitempty"`
	Lines          int    `json:"lines,omitempty"`
	SaveFile       string `json:"saveFile,omitempty"`
	// FromTerminalID, when set, makes File resolve under the per-(slide,
	// terminal) tmp dir created by that terminal's most recent useTmp run,
	// instead of <deck>/assets. The content is empty until the linked terminal
	// has produced files (e.g. via `git clone`). Requires Dynamic=true.
	FromTerminalID string `json:"fromTerminalId,omitempty"`
	// FromContext, when set, makes File resolve under the named shared tmp
	// context dir (the same name a terminal element uses with useTmp). Lets
	// one slide's terminal clone or generate files and another slide's code
	// element display them. Takes precedence over FromTerminalID. Requires
	// Dynamic=true.
	FromContext string `json:"fromContext,omitempty"`
	// Placeholders opts this code element into session placeholders
	// ({{user.name}}, {{header.X-Foo}}, ...; see handlers/placeholders.go).
	// When set, a run that splices this code fills them from the admin's
	// session (and is private). Off by default so literal braces (Go templates, Helm, Mustache) are
	// shown as written.
	Placeholders bool `json:"placeholders,omitempty"`
}

type EmbedContent struct {
	HTML string `json:"html"`
}

// MathContent is a LaTeX equation rendered with KaTeX on the client.
// Sources live as plain TeX in the slide JSON; the client wires KaTeX
// to render into the placeholder div on every page load.
//
//   - LaTeX is the source string (e.g. "E = mc^2").
//   - DisplayMode true renders as a block (\displaystyle); false
//     renders inline-style, smaller, less vertical room. Both still
//     occupy the full element box — DisplayMode only changes how
//     KaTeX renders fractions, sums, big operators etc.
//   - FontSize controls the rendered size by CSS-cascading to the
//     KaTeX output (KaTeX inherits font-size from its container).
//     Empty falls back to the deck/theme cascade.
//   - Color likewise cascades; KaTeX renders glyphs in currentColor.
//   - Background is painted on the element wrapper for emphasis
//     (e.g. a highlight box around a key equation).
//
// FontFamily is deliberately omitted: KaTeX ships its own math fonts
// and overriding font-family on the wrapper breaks math glyph
// substitution. Authors who want bold or italic math should use
// \mathbf{...} / \mathit{...} in the LaTeX itself.
type MathContent struct {
	LaTeX       string `json:"latex"`
	DisplayMode bool   `json:"displayMode,omitempty"`
	FontSize    string `json:"fontSize,omitempty"`
	Color       string `json:"color,omitempty"`
	Background  string `json:"background,omitempty"`
	// EngineVersion is the KaTeX version the LaTeX was written for,
	// stamped by the store (see Engines).
	EngineVersion string `json:"engineVersion,omitempty"`
}

// IframeContent points at an external URL and renders it as one of the
// three browser frame-style tags. The three only differ in fine print
// (sandbox support, fallback content, plugin handling), so we expose
// them as a single element with a "render-as" picker rather than three
// separate types — the author's mental model is "drop a URL on a slide."
//
//   - RenderAs: "iframe" (default), "object", or "embed". iframe is the
//     most flexible and the only one that supports sandbox.
//   - Sandbox: the iframe sandbox attribute when RenderAs="iframe".
//     Empty applies the renderer's default ("allow-scripts
//     allow-same-origin allow-forms allow-popups allow-presentation" —
//     wide enough for YouTube/Google Docs, but blocks top-navigation and
//     downloads). Any other value is passed verbatim; the literal "none"
//     drops the attribute entirely (unsandboxed).
//   - Type: MIME type hint for <object>/<embed>, e.g. "application/pdf".
//     Ignored for iframe.
//   - AllowFullscreen: emits the allowfullscreen attribute on iframe so
//     embedded YouTube/Vimeo can go fullscreen. Ignored on object/embed.
//   - ReferrerPolicy: per-element referrerpolicy on iframe (e.g.
//     "no-referrer", "origin"). Empty falls back to browser default.
type IframeContent struct {
	URL             string `json:"url"`
	RenderAs        string `json:"renderAs,omitempty"`
	Sandbox         string `json:"sandbox,omitempty"`
	Type            string `json:"type,omitempty"`
	AllowFullscreen bool   `json:"allowFullscreen,omitempty"`
	ReferrerPolicy  string `json:"referrerPolicy,omitempty"`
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

// ValidateSlide runs every per-slide invariant in a single walk over
// the Elements tree. Each container/table element's Content is
// json.Unmarshal-led at most once even though both the nesting check
// and the chart-content check need to inspect children — share the
// decoded children slice between the two within this function.
func ValidateSlide(sl Slide) error {
	return validateElements(sl.Elements)
}

func validateElements(elements []Element) error {
	for _, el := range elements {
		if el.Type == "chart" {
			if err := ValidateChartContent(el.ID, el.Content); err != nil {
				return err
			}
		}
		switch el.Type {
		case "container":
			children := ContainerChildren(el)
			for _, ch := range children {
				if ch.Type == "container" {
					return fmt.Errorf("container %s contains nested container %s", el.ID, ch.ID)
				}
				if ch.Type == "table" {
					return fmt.Errorf("container %s contains table %s; tables can't be nested inside containers", el.ID, ch.ID)
				}
			}
			if err := validateElements(children); err != nil {
				return err
			}
		case "table":
			cells := TableCells(el)
			for _, cell := range cells {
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
				if err := validateElements(cell.Elements); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// ValidateNoNestedContainers enforces flatness across both Container
// elements and container-mode table cells:
//   - A Container's children may not include another Container.
//   - A container-cell's elements may not include a Container or a Table.
//   - A Container's children may not include a Table (mirrors the cell rule
//     so users can't smuggle a table inside a container that the editor
//     would later refuse to nest).
//
// Deprecated: use ValidateSlide, which folds this check together with
// chart validation in a single walk. Kept for tests / third-party
// callers that only want the nesting check.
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
	Source string `json:"source"`
	// Theme, Look and Layout override the deck's Theme.Mermaid* defaults;
	// empty inherits. Look is mermaid's "classic" | "neo" | "handDrawn";
	// Layout is "dagre" | "elk" | "elk.<algorithm>" and only affects the
	// graph types (flowchart, class, state, ER, ...). A frontmatter config
	// block in Source overrides all three.
	Theme      string `json:"theme,omitempty"`
	Look       string `json:"look,omitempty"`
	Layout     string `json:"layout,omitempty"`
	Background string `json:"background,omitempty"`
	// EngineVersion is the mermaid version the source was written for,
	// stamped by the store (see Engines).
	EngineVersion string `json:"engineVersion,omitempty"`
}

// MermaidOptions resolves a mermaid element's theme, look and layout:
// element value > deck Theme.Mermaid* > built-in. The built-in theme is
// "default"; an empty look/layout is left for the client renderer, which
// keeps the pre-mermaid-12 defaults (classic look, dagre for the diagram
// types that moved to ELK, each type's own layout otherwise).
func MermaidOptions(deck Deck, c MermaidContent) (theme, look, layout string) {
	theme = firstNonEmpty(c.Theme, deck.Theme.MermaidTheme, "default")
	look = firstNonEmpty(c.Look, deck.Theme.MermaidLook)
	layout = firstNonEmpty(c.Layout, deck.Theme.MermaidLayout)
	return theme, look, layout
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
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

// InputContent is a text field on the slide. What the viewer types becomes
// {{session.<Var>}} in their own browser, like an answer of the "ask" dialog.
type InputContent struct {
	Var         string `json:"var"`
	Placeholder string `json:"placeholder,omitempty"`
	// Value fills the field, and the variable, until the viewer types.
	Value string `json:"value,omitempty"`
	// Remember keeps the value in the browser's local storage. Off: it lasts
	// as long as the browser tab.
	Remember   bool   `json:"remember,omitempty"`
	FontSize   string `json:"fontSize,omitempty"`
	Color      string `json:"color,omitempty"`
	Background string `json:"background,omitempty"`
}

type QRCodeContent struct {
	Text            string `json:"text"`
	ErrorCorrection string `json:"errorCorrection,omitempty"` // L | M | Q | H (default M)
	Background      string `json:"background,omitempty"`      // default #ffffff
	Foreground      string `json:"foreground,omitempty"`      // default #000000
	Margin          int    `json:"margin,omitempty"`          // module-count margin; default 1
}

// ChartContent is a data-driven graph rendered as inline SVG by ui/chart.js.
// The Go side never produces SVG; the renderer emits a placeholder div with
// data-chart=<JSON> and the browser does the drawing.
//
// Type is a closed enum: bar | line | pie | doughnut | area | scatter.
// Each series carries either Values (categorical types) or Points (scatter).
type ChartContent struct {
	Type       string        `json:"type"`
	Title      string        `json:"title,omitempty"`
	Subtitle   string        `json:"subtitle,omitempty"`
	Categories []string      `json:"categories,omitempty"`
	Series     []ChartSeries `json:"series"`
	XAxis      ChartAxis     `json:"xAxis"`
	YAxis      ChartAxis     `json:"yAxis"`
	Style      *ChartStyle   `json:"style,omitempty"`
	Legend     ChartLegend   `json:"legend"`
}

type ChartSeries struct {
	Name   string       `json:"name,omitempty"`
	Values []float64    `json:"values,omitempty"` // bar/line/area/pie/doughnut
	Points []ChartPoint `json:"points,omitempty"` // scatter only
	Color  string       `json:"color,omitempty"`
	Smooth bool         `json:"smooth,omitempty"` // line/area: cubic vs straight
}

type ChartPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type ChartAxis struct {
	Label  string   `json:"label,omitempty"`
	Min    *float64 `json:"min,omitempty"`
	Max    *float64 `json:"max,omitempty"`
	Format string   `json:"format,omitempty"` // "" | "%" | "$" | "k" | "M"
	Grid   bool     `json:"grid,omitempty"`
}

type ChartStyle struct {
	Palette    []string `json:"palette,omitempty"`
	Background string   `json:"background,omitempty"`
	FontSize   string   `json:"fontSize,omitempty"`
	FontFamily string   `json:"fontFamily,omitempty"`
	Color      string   `json:"color,omitempty"`
}

type ChartLegend struct {
	Show     bool   `json:"show,omitempty"`
	Position string `json:"position,omitempty"` // top | bottom | left | right
}

// chartTypes is the closed set accepted by the validator. v1 ships bar+line
// in the renderer; the rest pass validation but render as placeholders until
// their renderer lands.
var chartTypes = map[string]bool{
	"bar": true, "line": true, "pie": true,
	"doughnut": true, "area": true, "scatter": true,
}

// ValidateChartContent checks the content blob of a chart element. Returns a
// nil error on success and a descriptive error otherwise. Called by the store
// at write time.
func ValidateChartContent(elID string, raw json.RawMessage) error {
	if len(raw) == 0 {
		return fmt.Errorf("chart %s has empty content", elID)
	}
	var c ChartContent
	if err := json.Unmarshal(raw, &c); err != nil {
		return fmt.Errorf("chart %s: invalid content: %w", elID, err)
	}
	if !chartTypes[c.Type] {
		return fmt.Errorf("chart %s: unknown type %q", elID, c.Type)
	}
	if len(c.Series) == 0 {
		return fmt.Errorf("chart %s: needs at least one series", elID)
	}
	scatter := c.Type == "scatter"
	pieish := c.Type == "pie" || c.Type == "doughnut"
	if pieish && len(c.Series) != 1 {
		return fmt.Errorf("chart %s: %s charts take exactly one series, got %d",
			elID, c.Type, len(c.Series))
	}
	for i, s := range c.Series {
		hasVals := len(s.Values) > 0
		hasPts := len(s.Points) > 0
		if scatter {
			if hasVals {
				return fmt.Errorf("chart %s: scatter series %d uses points, not values", elID, i)
			}
			if !hasPts {
				return fmt.Errorf("chart %s: scatter series %d has no points", elID, i)
			}
		} else {
			if hasPts {
				return fmt.Errorf("chart %s: %s series %d uses values, not points",
					elID, c.Type, i)
			}
			if !hasVals {
				return fmt.Errorf("chart %s: series %d has no values", elID, i)
			}
			if pieish {
				for j, v := range s.Values {
					if v < 0 {
						return fmt.Errorf("chart %s: %s value [%d] is negative (%g); pie/doughnut requires non-negative",
							elID, c.Type, j, v)
					}
				}
			}
			if len(c.Categories) > 0 && len(s.Values) != len(c.Categories) {
				return fmt.Errorf("chart %s: series %d has %d values but %d categories",
					elID, i, len(s.Values), len(c.Categories))
			}
		}
	}
	if c.XAxis.Min != nil && c.XAxis.Max != nil && *c.XAxis.Min >= *c.XAxis.Max {
		return fmt.Errorf("chart %s: xAxis min (%g) must be less than max (%g)",
			elID, *c.XAxis.Min, *c.XAxis.Max)
	}
	if c.YAxis.Min != nil && c.YAxis.Max != nil && *c.YAxis.Min >= *c.YAxis.Max {
		return fmt.Errorf("chart %s: yAxis min (%g) must be less than max (%g)",
			elID, *c.YAxis.Min, *c.YAxis.Max)
	}
	return nil
}

// ValidateCharts walks slide elements (including container and table-cell
// children) and runs ValidateChartContent on every chart it finds.
//
// Deprecated: use ValidateSlide, which folds this check together with
// the nesting rules so each container/table is unmarshalled once
// instead of twice per write.
func ValidateCharts(elements []Element) error {
	for _, el := range elements {
		if el.Type == "chart" {
			if err := ValidateChartContent(el.ID, el.Content); err != nil {
				return err
			}
		}
		switch el.Type {
		case "container":
			if err := ValidateCharts(ContainerChildren(el)); err != nil {
				return err
			}
		case "table":
			for _, cell := range TableCells(el) {
				if cell.IsContainerCell() {
					if err := ValidateCharts(cell.Elements); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

type TerminalContent struct {
	Command string `json:"command"`
	// Prepare runs once before Command, on the same shell session (same working
	// dir, environment, FS root / tmp context — a `cd` or `export` here is
	// visible to Command). Its output is NOT streamed to the client nor
	// persisted; use it for setup (write fixtures, clone a repo, seed a context).
	Prepare string `json:"prepare,omitempty"`
	// Cleanup runs after Command on the same shell session, even when Command
	// failed or the client disconnected mid-run. Its output is NOT streamed nor
	// persisted; use it for teardown. It is bounded by a timeout and cancelled on
	// server shutdown.
	Cleanup     string `json:"cleanup,omitempty"`
	Cwd         string `json:"cwd,omitempty"`
	AutoRun     bool   `json:"autoRun,omitempty"`
	HideCommand bool   `json:"hideCommand,omitempty"`
	RunButtonH  string `json:"runButtonH,omitempty"` // left | center | right (default: right)
	RunButtonV  string `json:"runButtonV,omitempty"` // top | bottom (default: top)
	// RunButtonOnCode draws the button on the CommandFromCodeID element:
	// the reader presses Run next to the command it runs.
	RunButtonOnCode bool   `json:"runButtonOnCode,omitempty"`
	RunFontSize     string `json:"runFontSize,omitempty"`
	RunFontFamily   string `json:"runFontFamily,omitempty"`
	Prompt          string `json:"prompt,omitempty"`
	FontSize        string `json:"fontSize,omitempty"`
	FontFamily      string `json:"fontFamily,omitempty"`
	Background      string `json:"background,omitempty"`
	Color           string `json:"color,omitempty"`
	UseCodeID       string `json:"useCodeId,omitempty"` // id of code element to splice before run
	// Placeholders opts this terminal into session placeholders
	// ({{user.name}}, {{header.X-Foo}}, ...; see handlers/placeholders.go).
	// Expands them in command/prepare/cleanup from the admin's session at
	// run time (and keeps that run private). Off by default so literal braces (Go templates, Helm, Mustache) are
	// shown as written.
	Placeholders bool `json:"placeholders,omitempty"`
	// Capture saves the run's result as session variables (see TerminalCapture).
	Capture []TerminalCapture `json:"capture,omitempty"`

	TargetFile string `json:"targetFile,omitempty"` // override file path (relative to deck); falls back to code's file when dynamic
	// CommandFromCodeID, when set, makes the terminal read its command at run
	// time from the current source of the referenced code element (looked up on
	// the same slide). The static Command field is ignored, and the visible
	// prompt line is suppressed — the linked code element already shows it.
	CommandFromCodeID string `json:"commandFromCodeId,omitempty"`
	ShowExitCode      bool   `json:"showExitCode,omitempty"`
	// HideRunButton keeps the Run button out of sight, for a terminal that
	// runs on open. The run itself and its output are unchanged.
	HideRunButton bool `json:"hideRunButton,omitempty"`
	// HideScrollbarX / HideScrollbarY hide the horizontal / vertical scrollbar
	// chrome of the terminal box while keeping it scrollable. Same behavior and
	// browser support as the identically-named CodeContent fields.
	HideScrollbarX bool `json:"hideScrollbarX,omitempty"`
	HideScrollbarY bool `json:"hideScrollbarY,omitempty"`
	// UseTmp routes the run into a fresh /tmp/slides-<ULID> directory created
	// per invocation, rooted via os.Root the same way assets-mode is. The
	// directory is removed on server shutdown. Cwd, when set, is then
	// interpreted relative to that tmp dir.
	UseTmp bool `json:"useTmp,omitempty"`
	// Context, when non-empty and combined with UseTmp, makes the run share a
	// named directory with every other terminal using the same name. All named
	// contexts live inside one process-global /tmp/slides-<ULID>, so slides
	// can hand state to each other (e.g. one slide clones a repo, the next
	// inspects it). Without a context, UseTmp still creates a fresh per-run
	// dir.
	Context string `json:"context,omitempty"`
}
