package model

import (
	"bytes"
	"encoding/json"
)

// SlideAction is one step in a slide's animation timeline. Each entry targets
// exactly one element on the slide via Target (which holds the element's ID).
//
// The trigger of each action determines when it starts:
//
//   - "init":           applied instantly to the target's base state before
//                       the playable timeline runs. Never enters the click-step
//                       queue. To must be set; canned-type entries are ignored.
//   - "auto":           on slide load (chained with the previous auto action
//                       on the same target).
//   - "click":          on the next presenter advance (adds to the step queue).
//   - "after-previous": immediately after the previous action on this target
//                       finishes; lets a single click run a cluster of actions.
//   - "with-previous":  starts at the same time as the previous action on this
//                       target (runs in parallel with it).
//
// The element's existing Position/Size/Transform/Opacity fields are the
// *base* state at slide start. Init actions are applied first, then the
// timeline transitions from the post-previous-action state to each action's
// To values; values not set in To are inherited from the post-previous-action
// state.
type SlideAction struct {
	// Target is the ID of the element this action affects. Required for
	// element-targeted actions. Empty string is reserved for slide-level
	// effects (background, etc.) and currently has no behavior.
	Target string `json:"target"`

	Trigger string `json:"trigger"` // init | auto | click | after-previous | with-previous

	// Duration is in ms. Stored without omitempty so an explicit 0 (snap to
	// the target instantly) round-trips through JSON.
	Duration int    `json:"duration"`
	Delay    int    `json:"delay,omitempty"`  // ms before this action starts
	Easing   string `json:"easing,omitempty"` // CSS easing; default "ease"

	// (a) Canned entrance/exit. Mutually exclusive with To.
	//
	// "move-start" is the exception: it carries a To (To.Position), but that
	// position is always the target's start position (its base Position after
	// init actions). ResolveMoveStart rewrites it before rendering, so the
	// runtime and print treat it as an ordinary move and an element moved in
	// the editor never leaves a stale destination behind.
	Type string `json:"type,omitempty"` // fade-in | fly-in | zoom-in | wipe | spin | fade-out | zoom-out | wait | move-start
	// Direction is overloaded:
	//   - For canned fly-in / wipe: "left" | "right" | "up" | "down".
	//   - For a rotate property-delta action (To.Transform.Rotate set):
	//     "" or "shortest" (default — browser picks shortest path),
	//     "cw" (clockwise), "ccw" (counter-clockwise). When the start and
	//     target angles are equal and the direction is cw/ccw, the runtime
	//     inserts a full revolution so the element actually spins.
	Direction string `json:"direction,omitempty"`
	Loop      bool   `json:"loop,omitempty"` // for spin

	// (b) Property delta. Animate to these absolute values. Fields left nil
	// or empty are not animated and keep their post-previous-action value.
	To *ActionTo `json:"to,omitempty"`

	// LockRatio is editor-only metadata for resize actions: when set it forces
	// the ghost (future-state) resize handles to preserve aspect ratio. nil
	// means "inherit the target element's lockRatio". The runtime and renderer
	// ignore it; it only shapes the editor's drag behavior. Pointer so an
	// explicit false (author un-locked a ratio-locked element's resize) is
	// distinct from "unset / inherit".
	LockRatio *bool `json:"lockRatio,omitempty"`
}

type ActionTo struct {
	Position   *Position        `json:"position,omitempty"`
	Size       *Size            `json:"size,omitempty"`
	Transform  *ActionTransform `json:"transform,omitempty"`
	Opacity    *float64         `json:"opacity,omitempty"`
	Color      string           `json:"color,omitempty"`      // text/url color
	Background string           `json:"background,omitempty"` // shape fill / code+terminal bg
}

// ActionTransform is the partial-transform spec used inside ActionTo.
//
// Each component is a pointer so JSON round-trips preserve "missing"
// vs. "explicitly set to zero". Sharing model.Transform here used to
// silently bake zero-valued Scale/Skew/Rotate into saved actions: an
// editor authored a rotate-only action {transform:{rotate:35}}, the
// server unmarshalled it into a Transform with Scale={0,0} (zero
// values), then re-marshalled and wrote the explicit zeros back to
// disk. On replay, the runtime then animated scale to (0,0), making
// the element disappear.
//
// With pointer fields, an action that only sets rotate marshals to
// `{"rotate":35}` and unmarshals back the same way; Scale/Skew remain
// nil and the runtime correctly inherits them from the element's
// current state.
type ActionTransform struct {
	Scale  *Scale `json:"scale,omitempty"`
	Rotate *int   `json:"rotate,omitempty"`
	Skew   *Skew  `json:"skew,omitempty"`
}

// applyTo writes the fields of `to` onto `out` in place: position, size,
// transform, opacity update the element's base fields; color and background
// flow into the element's Content payload (key depends on the element type).
//
// Transform merges per-axis: a `to.Transform` carrying only `Rotate`
// preserves the element's existing Scale and Skew rather than resetting
// them to defaults.
func applyTo(out *Element, to ActionTo) {
	if to.Position != nil {
		out.Position = *to.Position
	}
	if to.Size != nil {
		out.Size = *to.Size
	}
	if to.Transform != nil {
		t := to.Transform
		if t.Rotate != nil {
			out.Transform.Rotate = *t.Rotate
		}
		if t.Scale != nil {
			out.Transform.Scale = *t.Scale
		}
		if t.Skew != nil {
			out.Transform.Skew = *t.Skew
		}
	}
	if to.Opacity != nil {
		v := *to.Opacity
		out.Opacity = &v
	}
	if to.Color != "" {
		out.Content = setContentString(out.Content, "color", to.Color)
	}
	if to.Background != "" {
		if out.Type == "shape" {
			out.Content = setContentString(out.Content, "fill", to.Background)
		} else {
			out.Content = setContentString(out.Content, "background", to.Background)
		}
	}
}

// cloneMutable returns a copy of el with its mutable fields (Opacity ptr,
// Content bytes) deep-copied so callers can apply* / collapse* operations
// without aliasing the input.
func cloneMutable(el Element) Element {
	out := el
	if el.Opacity != nil {
		v := *el.Opacity
		out.Opacity = &v
	}
	if len(el.Content) > 0 {
		c := make([]byte, len(el.Content))
		copy(c, el.Content)
		out.Content = c
	}
	return out
}

// ActionMoveStart is the SlideAction.Type of a move back to the target's
// start position (see SlideAction.Type).
const ActionMoveStart = "move-start"

// ResolveMoveStart returns sl with every "move-start" action's To.Position
// set to its target's start position: the element's Position after the
// slide's init actions (declaration order, last wins). Only top-level
// elements are resolved, like ApplySlideInits; for others the stored
// To.Position (kept in sync by the editor) is left as is. Returns sl
// unchanged, without copying, when it has no move-start action.
func ResolveMoveStart(sl Slide) Slide {
	has := false
	for _, a := range sl.Actions {
		if a.Type == ActionMoveStart {
			has = true
			break
		}
	}
	if !has {
		return sl
	}
	start := make(map[string]Position, len(sl.Elements))
	for _, el := range sl.Elements {
		start[el.ID] = el.Position
	}
	for _, a := range sl.Actions {
		if a.Trigger == "init" && a.To != nil && a.To.Position != nil {
			if _, ok := start[a.Target]; ok {
				start[a.Target] = *a.To.Position
			}
		}
	}
	out := sl
	out.Actions = make([]SlideAction, len(sl.Actions))
	copy(out.Actions, sl.Actions)
	for i, a := range out.Actions {
		if a.Type != ActionMoveStart {
			continue
		}
		p, ok := start[a.Target]
		if !ok {
			continue
		}
		to := ActionTo{}
		if a.To != nil {
			to = *a.To
		}
		to.Position = &p
		out.Actions[i].To = &to
	}
	out.ActionsRaw = nil // stale: re-marshal from the resolved actions
	return out
}

// ApplySlideInits returns a copy of sl with every "init"-trigger action in
// sl.Actions folded into the matching element's base state. Init actions
// must carry a To payload; canned-type init entries are ignored. The
// returned slide's Actions slice has init entries removed.
//
// Use this in the editor preview / viewer warm-up paths so elements appear
// at their post-init resting state without going through the runtime.
func ApplySlideInits(sl Slide) Slide {
	if len(sl.Actions) == 0 {
		return sl
	}
	hasInit := false
	for _, a := range sl.Actions {
		if a.Trigger == "init" {
			hasInit = true
			break
		}
	}
	if !hasInit {
		return sl
	}

	byID := make(map[string]int, len(sl.Elements))
	for i, el := range sl.Elements {
		byID[el.ID] = i
	}

	// Copy-on-write: only deep-clone elements that init actions actually touch.
	out := sl
	out.Elements = make([]Element, len(sl.Elements))
	copy(out.Elements, sl.Elements)
	cloned := make([]bool, len(sl.Elements))

	rest := make([]SlideAction, 0, len(sl.Actions))
	for _, a := range sl.Actions {
		if a.Trigger != "init" {
			rest = append(rest, a)
			continue
		}
		if a.To == nil {
			continue
		}
		idx, ok := byID[a.Target]
		if !ok {
			continue
		}
		if !cloned[idx] {
			out.Elements[idx] = cloneMutable(out.Elements[idx])
			cloned[idx] = true
		}
		applyTo(&out.Elements[idx], *a.To)
	}
	out.Actions = rest
	return out
}

// CollapseSlideForPrint returns a copy of sl with every action in sl.Actions
// applied in declaration order, so each element appears at its post-animation
// final state. Init actions are applied first, then the playable timeline.
// Canned entrances (fade-in, zoom-in, fly-in, wipe) collapse to "fully
// visible" — opacity 1 with no offset. fade-out / zoom-out collapse to
// opacity 0. spin and wait have no meaningful end state and are ignored.
//
// Color and Background `to` values are written back into the target's
// Content payload (text/url Color; shape Fill; code/terminal Background).
// The returned slide has no Actions; it's safe to feed straight to the
// renderer's print path.
func CollapseSlideForPrint(sl Slide) Slide {
	if len(sl.Actions) == 0 {
		return sl
	}

	byID := make(map[string]int, len(sl.Elements))
	for i, el := range sl.Elements {
		byID[el.ID] = i
	}

	// Copy-on-write; see ApplySlideInits.
	out := sl
	out.Elements = make([]Element, len(sl.Elements))
	copy(out.Elements, sl.Elements)
	cloned := make([]bool, len(sl.Elements))

	for _, a := range sl.Actions {
		idx, ok := byID[a.Target]
		if !ok {
			continue
		}
		// Skip no-op canned types before paying for the clone.
		mutates := a.To != nil
		if !mutates {
			switch a.Type {
			case "fade-in", "fly-in", "zoom-in", "wipe", "fade-out":
				mutates = true
			}
		}
		if !mutates {
			continue
		}
		if !cloned[idx] {
			out.Elements[idx] = cloneMutable(out.Elements[idx])
			cloned[idx] = true
		}
		el := &out.Elements[idx]

		if a.To != nil {
			applyTo(el, *a.To)
			continue
		}
		// Canned end states: entrances → visible, fade-out → invisible.
		switch a.Type {
		case "fade-in", "fly-in", "zoom-in", "wipe":
			one := 1.0
			el.Opacity = &one
		case "fade-out":
			zero := 0.0
			el.Opacity = &zero
		}
	}
	out.Actions = nil
	return out
}

// NonInitActionsJSON returns the JSON encoding of the non-init subset of
// actions — exactly what ApplySlideInits's `rest` slice would marshal to,
// since the viewer/editor renderer embeds it in data-slide-actions on the
// canvas root. Returns nil when the slide has no non-init actions (no
// data attribute to emit) so the caller can skip the work.
//
// Used by the store to pre-compute the blob at slide-load time so each
// subsequent render doesn't pay the json.Marshal cost.
func NonInitActionsJSON(actions []SlideAction) []byte {
	count := 0
	for _, a := range actions {
		if a.Trigger != "init" {
			count++
		}
	}
	if count == 0 {
		return nil
	}
	rest := make([]SlideAction, 0, count)
	for _, a := range actions {
		if a.Trigger != "init" {
			rest = append(rest, a)
		}
	}
	raw, err := json.Marshal(rest)
	if err != nil {
		return nil
	}
	return raw
}

// setContentString rewrites a single top-level string field on the JSON
// Content payload. Returns the original payload unchanged on parse error
// so a malformed element doesn't blow up rendering.
//
// Implementation walks the bytes once to locate (or append) the key
// rather than `json.Unmarshal` → map → mutate → `json.Marshal`. The
// callers (applyTo for color / fill / background) hit this per action
// per render, and the map round-trip allocs ~8 objects each call;
// byte-splicing cuts that to two (the JSON-encoded replacement value
// and the new output slice).
func setContentString(raw []byte, key, value string) []byte {
	if len(raw) == 0 {
		return raw
	}
	openBrace := skipJSONSpace(raw, 0)
	if openBrace >= len(raw) || raw[openBrace] != '{' {
		return raw
	}
	encValue, err := json.Marshal(value)
	if err != nil {
		return raw
	}
	if valStart, valEnd, found := findTopLevelStringField(raw, key, openBrace); found {
		out := make([]byte, 0, len(raw)-(valEnd-valStart)+len(encValue))
		out = append(out, raw[:valStart]...)
		out = append(out, encValue...)
		out = append(out, raw[valEnd:]...)
		return out
	}
	objEnd, ok := scanJSONStructure(raw, openBrace)
	if !ok {
		return raw
	}
	closeBrace := objEnd - 1
	isEmpty := true
	for i := openBrace + 1; i < closeBrace; i++ {
		if !isJSONSpace(raw[i]) {
			isEmpty = false
			break
		}
	}
	insertLen := 1 + len(key) + 2 + len(encValue) // "key":value
	if !isEmpty {
		insertLen++ // leading ,
	}
	out := make([]byte, 0, len(raw)+insertLen)
	out = append(out, raw[:closeBrace]...)
	if !isEmpty {
		out = append(out, ',')
	}
	out = append(out, '"')
	out = append(out, key...)
	out = append(out, '"', ':')
	out = append(out, encValue...)
	out = append(out, raw[closeBrace:]...)
	return out
}

// findTopLevelStringField scans the JSON object starting at openBrace
// (which must be '{') for a top-level field named key whose value is a
// JSON string. Returns the value's byte range [valStart, valEnd) — the
// range covers the opening and closing quotes — and ok=true on a match.
// String tracking + nested-structure tracking ensures a `"<key>":`
// substring buried inside a nested object or a string value can't be
// mistaken for a real top-level entry.
func findTopLevelStringField(raw []byte, key string, openBrace int) (valStart, valEnd int, ok bool) {
	keyBytes := []byte(key)
	i := openBrace + 1
	n := len(raw)
	for {
		i = skipJSONSpaceAndComma(raw, i)
		if i >= n || raw[i] == '}' {
			return 0, 0, false
		}
		if raw[i] != '"' {
			return 0, 0, false
		}
		kContentStart := i + 1
		kEnd, kok := scanJSONString(raw, i)
		if !kok {
			return 0, 0, false
		}
		isMatch := bytes.Equal(raw[kContentStart:kEnd-1], keyBytes)
		i = skipJSONSpace(raw, kEnd)
		if i >= n || raw[i] != ':' {
			return 0, 0, false
		}
		i = skipJSONSpace(raw, i+1)
		if i >= n {
			return 0, 0, false
		}
		vStart := i
		vEnd, vok := scanJSONValue(raw, i)
		if !vok {
			return 0, 0, false
		}
		if isMatch {
			if raw[vStart] != '"' {
				// Non-string value: report not-found so caller appends (matches map-based behavior).
				return 0, 0, false
			}
			return vStart, vEnd, true
		}
		i = vEnd
	}
}

// scanJSONValue returns the offset just past the JSON value starting at
// `start`. Strings, objects, arrays use precise scanners; primitives
// (numbers, true/false/null) are read until the next separator.
func scanJSONValue(raw []byte, start int) (end int, ok bool) {
	if start >= len(raw) {
		return 0, false
	}
	switch raw[start] {
	case '"':
		return scanJSONString(raw, start)
	case '{', '[':
		return scanJSONStructure(raw, start)
	}
	i := start
	for i < len(raw) && raw[i] != ',' && raw[i] != '}' && raw[i] != ']' && !isJSONSpace(raw[i]) {
		i++
	}
	if i == start {
		return 0, false
	}
	return i, true
}

// scanJSONString consumes a JSON string starting at `start` (which must
// point to the opening '"') and returns the offset one past the closing
// quote. Handles backslash-escape pairs but does not validate them.
func scanJSONString(raw []byte, start int) (end int, ok bool) {
	if start >= len(raw) || raw[start] != '"' {
		return 0, false
	}
	for i := start + 1; i < len(raw); i++ {
		switch raw[i] {
		case '\\':
			if i+1 >= len(raw) {
				return 0, false
			}
			i++ // skip the escaped byte
		case '"':
			return i + 1, true
		}
	}
	return 0, false
}

// scanJSONStructure handles '{' / '[' nested values. Tracks string
// state so braces inside strings don't confuse the depth counter.
func scanJSONStructure(raw []byte, start int) (end int, ok bool) {
	if start >= len(raw) {
		return 0, false
	}
	openCh := raw[start]
	var closeCh byte
	switch openCh {
	case '{':
		closeCh = '}'
	case '[':
		closeCh = ']'
	default:
		return 0, false
	}
	depth := 1
	inString := false
	for i := start + 1; i < len(raw); i++ {
		c := raw[i]
		if inString {
			if c == '\\' {
				if i+1 >= len(raw) {
					return 0, false
				}
				i++
				continue
			}
			if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case openCh:
			depth++
		case closeCh:
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return 0, false
}

func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func skipJSONSpace(raw []byte, i int) int {
	for i < len(raw) && isJSONSpace(raw[i]) {
		i++
	}
	return i
}

func skipJSONSpaceAndComma(raw []byte, i int) int {
	for i < len(raw) && (isJSONSpace(raw[i]) || raw[i] == ',') {
		i++
	}
	return i
}
