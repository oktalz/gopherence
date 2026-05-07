package model

import (
	"encoding/json"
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
