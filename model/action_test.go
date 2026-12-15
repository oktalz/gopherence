package model

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func intPtr(v int) *int { return &v }

// A rotate-only action carries only Rotate; Scale and Skew stay nil so
// the merge inherits whatever the element already had. Without pointer
// fields on ActionTransform, JSON round-trips would silently inject
// Scale={0,0} and the runtime would animate the element to invisibility.
func TestApplyTo_RotateOnlyPreservesScaleAndSkew(t *testing.T) {
	el := Element{
		Transform: Transform{
			Scale:  Scale{X: 1.5, Y: 1.5},
			Rotate: 0,
			Skew:   Skew{X: 5, Y: -3},
		},
	}
	to := ActionTo{
		Transform: &ActionTransform{Rotate: intPtr(45)},
	}
	applyTo(&el, to)
	if el.Transform.Rotate != 45 {
		t.Fatalf("rotate = %v, want 45", el.Transform.Rotate)
	}
	if el.Transform.Scale.X != 1.5 || el.Transform.Scale.Y != 1.5 {
		t.Fatalf("scale was wiped: %+v", el.Transform.Scale)
	}
	if el.Transform.Skew.X != 5 || el.Transform.Skew.Y != -3 {
		t.Fatalf("skew was wiped: %+v", el.Transform.Skew)
	}
}

// A scale-only action preserves the element's rotation.
func TestApplyTo_ScaleOnlyPreservesRotateAndSkew(t *testing.T) {
	el := Element{
		Transform: Transform{
			Scale:  Scale{X: 1, Y: 1},
			Rotate: 30,
			Skew:   Skew{X: 5, Y: -3},
		},
	}
	to := ActionTo{
		Transform: &ActionTransform{Scale: &Scale{X: 2, Y: 2}},
	}
	applyTo(&el, to)
	if el.Transform.Rotate != 30 {
		t.Fatalf("rotate was wiped: %v", el.Transform.Rotate)
	}
	if el.Transform.Scale.X != 2 || el.Transform.Scale.Y != 2 {
		t.Fatalf("scale not applied: %+v", el.Transform.Scale)
	}
	if el.Transform.Skew.X != 5 || el.Transform.Skew.Y != -3 {
		t.Fatalf("skew was wiped: %+v", el.Transform.Skew)
	}
}

// An action that sets all three components writes all three.
func TestApplyTo_FullTransformReplaces(t *testing.T) {
	el := Element{
		Transform: Transform{
			Scale:  Scale{X: 1.5, Y: 1.5},
			Rotate: 30,
			Skew:   Skew{X: 5, Y: -3},
		},
	}
	to := ActionTo{
		Transform: &ActionTransform{
			Rotate: intPtr(45),
			Scale:  &Scale{X: 2, Y: 2},
			Skew:   &Skew{X: 10, Y: 10},
		},
	}
	applyTo(&el, to)
	if el.Transform.Rotate != 45 {
		t.Fatalf("rotate: %v", el.Transform.Rotate)
	}
	if el.Transform.Scale.X != 2 || el.Transform.Scale.Y != 2 {
		t.Fatalf("scale: %+v", el.Transform.Scale)
	}
	if el.Transform.Skew.X != 10 || el.Transform.Skew.Y != 10 {
		t.Fatalf("skew: %+v", el.Transform.Skew)
	}
}

// Regression: a rotate-only action authored as `{transform:{rotate:N}}`
// in the editor must NOT pick up explicit Scale/Skew fields when the
// server unmarshals it from disk. With Transform shared between Element
// and ActionTo, this used to produce `scale:{x:0,y:0}` after a single
// save round-trip, and the runtime then animated the element to
// invisibility.
func TestActionTo_TransformJSONRoundTripPreservesPartialness(t *testing.T) {
	src := `{"transform":{"rotate":35}}`
	var to ActionTo
	if err := json.Unmarshal([]byte(src), &to); err != nil {
		t.Fatal(err)
	}
	if to.Transform == nil {
		t.Fatal("Transform was dropped on unmarshal")
	}
	if to.Transform.Rotate == nil || *to.Transform.Rotate != 35 {
		t.Fatalf("Rotate not preserved: %+v", to.Transform.Rotate)
	}
	if to.Transform.Scale != nil {
		t.Fatalf("Scale should be nil for rotate-only action, got %+v", to.Transform.Scale)
	}
	if to.Transform.Skew != nil {
		t.Fatalf("Skew should be nil for rotate-only action, got %+v", to.Transform.Skew)
	}

	// Round-trip: marshal again. Output must NOT contain scale or skew.
	out, err := json.Marshal(to)
	if err != nil {
		t.Fatal(err)
	}
	var probe map[string]any
	if err := json.Unmarshal(out, &probe); err != nil {
		t.Fatal(err)
	}
	tform, _ := probe["transform"].(map[string]any)
	if tform == nil {
		t.Fatalf("transform missing on re-marshal: %s", out)
	}
	if _, ok := tform["scale"]; ok {
		t.Fatalf("scale leaked into round-tripped JSON: %s", out)
	}
	if _, ok := tform["skew"]; ok {
		t.Fatalf("skew leaked into round-tripped JSON: %s", out)
	}
}

func TestApplySlideInits_FoldsInitsAndKeepsTimeline(t *testing.T) {
	one := 1.0
	zero := 0.0
	sl := Slide{
		ID: "s",
		Elements: []Element{
			{ID: "a", Type: "text", Opacity: &one},
			{ID: "b", Type: "text", Opacity: &one},
			{ID: "c", Type: "text", Opacity: &one},
		},
		Actions: []SlideAction{
			{Target: "a", Trigger: "init", To: &ActionTo{Opacity: &zero}},
			{Target: "b", Trigger: "click", To: &ActionTo{Opacity: &zero}},
		},
	}
	out := ApplySlideInits(sl)

	if out.Elements[0].Opacity == nil || *out.Elements[0].Opacity != 0 {
		t.Errorf("element a: expected opacity 0 after init fold, got %v", out.Elements[0].Opacity)
	}
	if out.Elements[1].Opacity == nil || *out.Elements[1].Opacity != 1 {
		t.Errorf("element b: expected opacity 1 (untouched), got %v", out.Elements[1].Opacity)
	}
	if out.Elements[2].Opacity == nil || *out.Elements[2].Opacity != 1 {
		t.Errorf("element c: expected opacity 1 (untouched), got %v", out.Elements[2].Opacity)
	}
	if len(out.Actions) != 1 || out.Actions[0].Trigger != "click" {
		t.Errorf("expected only the click action to remain, got %+v", out.Actions)
	}
}

// The copy-on-write path must not leak applyTo's writes back to the
// input slide's Element fields. applyTo replaces Opacity/Content via fresh
// pointers / fresh []byte, so the input's pointed-to value should still
// read as the pre-call state even when ApplySlideInits only shallow-
// copies the Element struct.
func TestApplySlideInits_DoesNotMutateInputSlideElements(t *testing.T) {
	one := 1.0
	zero := 0.0
	sl := Slide{
		ID: "s",
		Elements: []Element{
			{ID: "a", Type: "text", Opacity: &one},
			{ID: "b", Type: "text", Opacity: &one},
		},
		Actions: []SlideAction{
			{Target: "a", Trigger: "init", To: &ActionTo{Opacity: &zero}},
		},
	}
	_ = ApplySlideInits(sl)

	if *sl.Elements[0].Opacity != 1 {
		t.Errorf("input element a opacity mutated: got %g want 1", *sl.Elements[0].Opacity)
	}
	if *sl.Elements[1].Opacity != 1 {
		t.Errorf("input element b opacity mutated: got %g want 1", *sl.Elements[1].Opacity)
	}
}

func TestCollapseSlideForPrint_FoldsAllActions(t *testing.T) {
	one := 1.0
	sl := Slide{
		ID: "s",
		Elements: []Element{
			{ID: "a", Type: "text", Opacity: &one},
			{ID: "b", Type: "text", Opacity: &one},
		},
		Actions: []SlideAction{
			{Target: "a", Type: "fade-out", Trigger: "click"},
			{Target: "b", Type: "fade-in", Trigger: "click"},
		},
	}
	out := CollapseSlideForPrint(sl)
	if out.Elements[0].Opacity == nil || *out.Elements[0].Opacity != 0 {
		t.Errorf("fade-out should collapse to opacity 0, got %v", out.Elements[0].Opacity)
	}
	if out.Elements[1].Opacity == nil || *out.Elements[1].Opacity != 1 {
		t.Errorf("fade-in should collapse to opacity 1, got %v", out.Elements[1].Opacity)
	}
	if out.Actions != nil {
		t.Errorf("Actions should be cleared in print collapse, got %+v", out.Actions)
	}
}

// When an action is a no-op (canned types with no end state, like
// spin), the copy-on-write path must not clone the targeted element —
// observable via the shared Opacity pointer.
func TestCollapseSlideForPrint_SkipsCannedNoOps(t *testing.T) {
	one := 1.0
	sl := Slide{
		ID:       "s",
		Elements: []Element{{ID: "a", Type: "text", Opacity: &one}},
		Actions:  []SlideAction{{Target: "a", Type: "spin", Trigger: "click"}},
	}
	out := CollapseSlideForPrint(sl)
	if out.Elements[0].Opacity != sl.Elements[0].Opacity {
		t.Errorf("spin (no-op) should not have cloned element a's Opacity pointer")
	}
}

// The pre-marshalled bytes must round-trip to the same action list
// ApplySlideInits leaves on sl.Actions, so render.slideHTML can swap a
// per-render json.Marshal for an embed of the cached bytes.
func TestNonInitActionsJSON_MatchesApplySlideInitsRest(t *testing.T) {
	zero := 0.0
	actions := []SlideAction{
		{Target: "a", Trigger: "init", To: &ActionTo{Opacity: &zero}},
		{Target: "b", Trigger: "click", To: &ActionTo{Opacity: &zero}},
		{Target: "c", Trigger: "init", To: &ActionTo{Opacity: &zero}},
		{Target: "d", Trigger: "auto", To: &ActionTo{Opacity: &zero}},
	}
	got := NonInitActionsJSON(actions)
	if got == nil {
		t.Fatal("expected non-nil JSON")
	}
	var decoded []SlideAction
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	wantTargets := []string{"b", "d"}
	gotTargets := []string{}
	for _, a := range decoded {
		gotTargets = append(gotTargets, a.Target)
	}
	if !reflect.DeepEqual(gotTargets, wantTargets) {
		t.Errorf("targets: got %v want %v", gotTargets, wantTargets)
	}

	sl := Slide{
		ID:       "s",
		Elements: []Element{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}},
		Actions:  actions,
	}
	postInit := ApplySlideInits(sl)
	reMarshalled, err := json.Marshal(postInit.Actions)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(reMarshalled) {
		t.Errorf("NonInitActionsJSON disagrees with ApplySlideInits.Actions:\n got:  %s\n want: %s", got, reMarshalled)
	}
}

func TestNonInitActionsJSON_NilWhenAllInits(t *testing.T) {
	zero := 0.0
	actions := []SlideAction{
		{Target: "a", Trigger: "init", To: &ActionTo{Opacity: &zero}},
	}
	if got := NonInitActionsJSON(actions); got != nil {
		t.Errorf("expected nil for all-init actions, got %s", got)
	}
	if got := NonInitActionsJSON(nil); got != nil {
		t.Errorf("expected nil for empty input, got %s", got)
	}
}

// Byte-splice setContentString. Round-trips through json.Unmarshal
// to compare the resulting object value-by-value, so cosmetic differences
// (key order, whitespace) don't make the test brittle.
func TestSetContentString(t *testing.T) {
	check := func(t *testing.T, raw, key, value string, want map[string]any) {
		t.Helper()
		got := setContentString([]byte(raw), key, value)
		var decoded map[string]any
		if err := json.Unmarshal(got, &decoded); err != nil {
			t.Fatalf("output is not valid JSON: %s (err=%v)", got, err)
		}
		if !reflect.DeepEqual(decoded, want) {
			t.Errorf("setContentString(%q, %q, %q):\n got:  %s\n want: %v",
				raw, key, value, got, want)
		}
	}

	t.Run("replace existing string", func(t *testing.T) {
		check(t, `{"color":"#fff"}`, "color", "#000",
			map[string]any{"color": "#000"})
	})

	t.Run("replace in pretty-printed object", func(t *testing.T) {
		check(t, "{\n  \"color\": \"#fff\",\n  \"size\": 12\n}", "color", "#000",
			map[string]any{"color": "#000", "size": float64(12)})
	})

	t.Run("insert into non-empty object", func(t *testing.T) {
		check(t, `{"markdown":"hi"}`, "color", "#f00",
			map[string]any{"markdown": "hi", "color": "#f00"})
	})

	t.Run("insert into empty object", func(t *testing.T) {
		check(t, `{}`, "color", "#f00",
			map[string]any{"color": "#f00"})
	})

	t.Run("value with characters that need escaping", func(t *testing.T) {
		check(t, `{}`, "color", `quote " backslash \ newline`+"\n",
			map[string]any{"color": `quote " backslash \ newline` + "\n"})
	})

	t.Run("nested object hides a matching key", func(t *testing.T) {
		// Must not alias the nested style.color; insert a new top-level color.
		raw := `{"style":{"color":"#fff"}}`
		got := setContentString([]byte(raw), "color", "#000")
		var decoded struct {
			Style map[string]string `json:"style"`
			Color string            `json:"color"`
		}
		if err := json.Unmarshal(got, &decoded); err != nil {
			t.Fatalf("decode: %v\nraw=%s", err, got)
		}
		if decoded.Color != "#000" {
			t.Errorf("top-level color: got %q want #000", decoded.Color)
		}
		if decoded.Style["color"] != "#fff" {
			t.Errorf("nested style.color clobbered: got %q want #fff", decoded.Style["color"])
		}
	})

	t.Run("matching substring inside a string value is ignored", func(t *testing.T) {
		raw := `{"text":"\"color\": red","background":"#fff"}`
		got := setContentString([]byte(raw), "color", "#000")
		var decoded map[string]any
		if err := json.Unmarshal(got, &decoded); err != nil {
			t.Fatalf("decode: %v\nraw=%s", err, got)
		}
		if decoded["color"] != "#000" {
			t.Errorf("color not inserted at top level: %v", decoded)
		}
		if decoded["text"] != `"color": red` {
			t.Errorf("text value corrupted: %v", decoded["text"])
		}
	})

	t.Run("empty input is returned unchanged", func(t *testing.T) {
		got := setContentString(nil, "color", "#000")
		if got != nil {
			t.Errorf("nil input should return nil, got %s", got)
		}
		got = setContentString([]byte{}, "color", "#000")
		if len(got) != 0 {
			t.Errorf("empty input should return empty, got %s", got)
		}
	})

	t.Run("non-object input is returned unchanged", func(t *testing.T) {
		raw := []byte(`[1,2,3]`)
		got := setContentString(raw, "color", "#000")
		if string(got) != string(raw) {
			t.Errorf("array input should be unchanged: got %s", got)
		}
	})
}

func TestValidateSlide(t *testing.T) {
	raw := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}
	mkContainer := func(id string, children ...Element) Element {
		return Element{
			ID: id, Type: "container",
			Content: raw(ContainerContent{Children: children}),
		}
	}

	t.Run("accepts empty slide", func(t *testing.T) {
		if err := ValidateSlide(Slide{ID: "s"}); err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("accepts container with leaf children", func(t *testing.T) {
		sl := Slide{ID: "s", Elements: []Element{
			mkContainer("c1",
				Element{ID: "t1", Type: "text"},
				Element{ID: "i1", Type: "image"},
			),
		}}
		if err := ValidateSlide(sl); err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("rejects nested container", func(t *testing.T) {
		sl := Slide{ID: "s", Elements: []Element{
			mkContainer("c1", mkContainer("c2")),
		}}
		err := ValidateSlide(sl)
		if err == nil || !strings.Contains(err.Error(), "nested container") {
			t.Errorf("expected nested-container error, got %v", err)
		}
	})

	t.Run("rejects table inside container", func(t *testing.T) {
		sl := Slide{ID: "s", Elements: []Element{
			mkContainer("c1", Element{ID: "tab1", Type: "table"}),
		}}
		err := ValidateSlide(sl)
		if err == nil || !strings.Contains(err.Error(), "tables can't be nested") {
			t.Errorf("expected table-in-container error, got %v", err)
		}
	})

	t.Run("rejects invalid chart content", func(t *testing.T) {
		sl := Slide{ID: "s", Elements: []Element{
			{ID: "ch1", Type: "chart", Content: raw(map[string]any{"type": "unknown"})},
		}}
		// ValidateChartContent enforces a set of allowed types; "unknown" is rejected.
		if err := ValidateSlide(sl); err == nil {
			t.Errorf("expected chart validation error for type=unknown")
		}
	})

	t.Run("validates charts inside containers", func(t *testing.T) {
		sl := Slide{ID: "s", Elements: []Element{
			mkContainer("c1",
				Element{ID: "ch1", Type: "chart", Content: raw(map[string]any{"type": "unknown"})},
			),
		}}
		if err := ValidateSlide(sl); err == nil {
			t.Errorf("expected nested chart validation error")
		}
	})
}

func TestResolveMoveStart(t *testing.T) {
	sl := Slide{
		Elements: []Element{
			{ID: "a", Position: Position{X: 10, Y: 20}},
			{ID: "b", Position: Position{X: 30, Y: 40}},
		},
		Actions: []SlideAction{
			{Target: "b", Trigger: "init", To: &ActionTo{Position: &Position{X: 5, Y: 6}}},
			{Target: "a", Trigger: "auto", To: &ActionTo{Position: &Position{X: 500, Y: 500}}},
			// Stale stored destination: resolved to the element's start.
			{Target: "a", Trigger: "after-previous", Type: ActionMoveStart, To: &ActionTo{Position: &Position{X: 1, Y: 1}}},
			// Hand-written, no To: start follows the init action.
			{Target: "b", Trigger: "click", Type: ActionMoveStart},
		},
	}
	got := ResolveMoveStart(sl)
	if p := got.Actions[2].To.Position; *p != (Position{X: 10, Y: 20}) {
		t.Errorf("a move-start = %+v, want {10 20}", *p)
	}
	if p := got.Actions[3].To.Position; *p != (Position{X: 5, Y: 6}) {
		t.Errorf("b move-start = %+v, want {5 6} (post-init)", *p)
	}
	if sl.Actions[2].To.Position.X != 1 || sl.Actions[3].To != nil {
		t.Error("input slide mutated")
	}
	// Print collapse ends where it started.
	pr := CollapseSlideForPrint(got)
	if pr.Elements[0].Position != (Position{X: 10, Y: 20}) {
		t.Errorf("print position = %+v", pr.Elements[0].Position)
	}
	// No move-start: same slide back.
	plain := Slide{Actions: []SlideAction{{Target: "a", Trigger: "auto", Type: "fade-in"}}, ActionsRaw: []byte("x")}
	if r := ResolveMoveStart(plain); string(r.ActionsRaw) != "x" {
		t.Error("slide without move-start was rewritten")
	}
}
