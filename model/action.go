package model

import "encoding/json"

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
	Type string `json:"type,omitempty"` // fade-in | fly-in | zoom-in | wipe | spin | fade-out | zoom-out | wait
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

	out := sl
	out.Elements = make([]Element, len(sl.Elements))
	for i, el := range sl.Elements {
		out.Elements[i] = cloneMutable(el)
	}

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

	out := sl
	out.Elements = make([]Element, len(sl.Elements))
	for i, el := range sl.Elements {
		out.Elements[i] = cloneMutable(el)
	}

	for _, a := range sl.Actions {
		idx, ok := byID[a.Target]
		if !ok {
			continue
		}
		el := &out.Elements[idx]

		if a.To != nil {
			applyTo(el, *a.To)
			continue
		}
		// Canned: end state is "fully visible" for entrances, "invisible" for
		// fade-out. spin/wait have no end state; skip.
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

// setContentString rewrites a single top-level string field on the JSON
// Content payload. Returns the original payload unchanged on parse error
// so a malformed element doesn't blow up rendering.
func setContentString(raw []byte, key, value string) []byte {
	if len(raw) == 0 {
		return raw
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return raw
	}
	m[key] = value
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}
