package model

import "encoding/json"

// Action is one step in an element's animation timeline. An action either
// plays a canned entrance/exit (Type set, To nil) or animates element
// properties to absolute target values (To set, Type empty).
//
// Multiple actions on the same element fire in declaration order. The
// trigger of each action determines when it starts:
//
//   - "auto":           on slide load (chained with the previous auto action).
//   - "click":          on the next presenter advance (adds to the step queue).
//   - "after-previous": immediately after the previous action on this element
//                       finishes; lets a single click run a cluster of actions.
//   - "with-previous":  starts at the same time as the previous action on this
//                       element (runs in parallel with it).
//
// The element's existing Position/Size/Transform/Opacity fields are the
// *base* state at slide start. Each action transitions from the
// post-previous-action state to its To values; values not set in To are
// inherited from the post-previous-action state.
type Action struct {
	Trigger  string `json:"trigger"` // auto | click | after-previous
	// Duration is in ms. Stored without omitempty so an explicit 0 (snap to
	// the target instantly — useful for setting an initial state before
	// later actions move the element) round-trips through JSON.
	Duration int    `json:"duration"`
	Delay    int    `json:"delay,omitempty"`    // ms before this action starts
	Easing   string `json:"easing,omitempty"`   // CSS easing; default "ease"

	// (a) Canned entrance/exit. Mutually exclusive with To.
	Type string `json:"type,omitempty"` // fade-in | fly-in | zoom-in | wipe | spin | fade-out | zoom-out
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
// silently bake zero-valued Scale/Skew/Rotate into saved actions: the
// editor authored a rotate-only action {transform:{rotate:35}}, the
// server unmarshalled it into a Transform with Scale={0,0} (zero
// values), then re-marshalled and wrote the explicit zeros back to
// disk. On replay, the runtime then animated scale to (0,0), making
// the element disappear.
//
// With pointer fields, an action that only sets rotate marshals to
// `{"rotate":35}` and unmarshals back the same way; Scale/Skew remain
// nil and the runtime correctly inherits them from the element's
// current state. To express "rotate to exactly 0" or "scale to
// exactly 0,0" (the rare degenerate cases), set the pointer to a
// non-nil zero value.
type ActionTransform struct {
	Scale  *Scale `json:"scale,omitempty"`
	Rotate *int   `json:"rotate,omitempty"`
	Skew   *Skew  `json:"skew,omitempty"`
}

// NormalizeActions returns the actions to play for an element, synthesizing
// a single-element list from the legacy Animation field when the modern
// Actions slice is empty. The returned slice is never written back to disk —
// it's an in-memory view used by the renderer and runtime.
func NormalizeActions(el Element) []Action {
	if len(el.Actions) > 0 {
		return el.Actions
	}
	if el.Animation == nil {
		return nil
	}
	a := el.Animation
	return []Action{{
		Trigger:   a.Trigger,
		Type:      a.Type,
		Duration:  a.Duration,
		Delay:     a.Delay,
		Direction: a.Direction,
		Loop:      a.Loop,
	}}
}

// applyTo writes the fields of `to` onto `out` in place: position, size,
// transform, opacity update the element's base fields; color and background
// flow into the element's Content payload (key depends on the element type).
// Used by ApplyInits and CollapseActionsForPrint.
//
// Transform merges per-axis: a `to.Transform` carrying only `Rotate`
// preserves the element's existing Scale and Skew rather than resetting
// them to defaults. Without that, an action authored as "rotate 30°"
// silently wipes any non-unity scale set on the element via the inspector.
func applyTo(out *Element, to ActionTo) {
	if to.Position != nil {
		out.Position = *to.Position
	}
	if to.Size != nil {
		out.Size = *to.Size
	}
	if to.Transform != nil {
		// Per-axis merge so a "rotate-only" action carries only the
		// rotate component into the element's transform — Scale and
		// Skew stay at whatever the element already had.
		//
		// Each component of ActionTransform is a pointer so missing-vs-
		// explicitly-zero is preserved across the JSON round-trip; a
		// nil pointer here means "inherit", a non-nil pointer means
		// "set to this value (even if zero)".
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

// ApplyInits returns a copy of el with each entry of el.InitActions merged
// into the element's base state (position, size, transform, opacity, and
// content color/background). Init actions are logically part of the
// element's starting state — they're separated only so authors can edit
// them without polluting the regular action timeline. The returned element
// has no InitActions slice; it's safe to feed into the renderer or into
// CollapseActionsForPrint without re-applying them.
func ApplyInits(el Element) Element {
	if len(el.InitActions) == 0 {
		return el
	}
	out := cloneMutable(el)
	for _, to := range el.InitActions {
		applyTo(&out, to)
	}
	out.InitActions = nil
	return out
}

// CollapseActionsForPrint returns a copy of el with all property-delta
// actions applied in declaration order, so the result represents the
// element's final post-animation state. Canned entrances (fade-in, zoom-in,
// fly-in, wipe) collapse to "fully visible" — opacity 1 with no offset.
// `spin` is ignored (it's a continuous loop without a meaningful end state).
//
// InitActions are applied first (they are part of the element's base
// state), then the regular Actions list is walked.
//
// Color and Background `to` values are written back into the element's
// Content payload (text/url Color; shape Fill; code/terminal Background).
// Returned element is safe to mutate; original is untouched.
func CollapseActionsForPrint(el Element) Element {
	actions := NormalizeActions(el)
	hasInits := len(el.InitActions) > 0
	if len(actions) == 0 && !hasInits {
		return el
	}

	out := cloneMutable(el)
	for _, to := range el.InitActions {
		applyTo(&out, to)
	}
	out.InitActions = nil
	out.Actions = nil
	out.Animation = nil

	for _, a := range actions {
		if a.To != nil {
			applyTo(&out, *a.To)
			continue
		}
		// Canned entrance: ensure the element ends up fully visible with no
		// animation offset. fade-out / zoom-out collapse to opacity 0 since
		// print suppresses animations and the post-state is invisible.
		// (No-op for `spin`, which has no meaningful end state.)
		switch a.Type {
		case "fade-in", "fly-in", "zoom-in", "wipe":
			one := 1.0
			out.Opacity = &one
		case "fade-out":
			zero := 0.0
			out.Opacity = &zero
		}
	}
	return out
}

// setContentString rewrites a single top-level string field on the JSON
// Content payload. Returns the original payload unchanged on parse error
// so a malformed element doesn't blow up print rendering.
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
