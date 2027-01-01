package model

import "testing"

func TestSlideExcluded(t *testing.T) {
	t.Cleanup(func() { SetStartVars(nil) })
	deck := map[string]string{"mode": "hosted", "empty": ""}
	cases := []struct {
		cond  string
		start map[string]string
		want  bool
	}{
		{"", nil, false},
		{"mode=hosted", nil, false},
		{"mode=kind", nil, true},
		{" mode != kind ", nil, false},
		{"mode!=hosted", nil, true},
		{"mode", nil, false},
		{"empty", nil, true},
		{"missing", nil, true},
		{"mode=kind", map[string]string{"mode": "kind"}, false},
		{"mode=hosted", map[string]string{"mode": "kind"}, true},
		{"mode", map[string]string{"mode": ""}, true},
	}
	for _, c := range cases {
		SetStartVars(c.start)
		s := Slide{OnlyIf: c.cond}
		if got := s.Excluded(deck); got != c.want {
			t.Errorf("%q with start %v: excluded = %v, want %v", c.cond, c.start, got, c.want)
		}
	}
	SetStartVars(map[string]string{"mode": "kind"})
	if got := ExpandDeckVars("{{deck.mode}}", deck); got != "kind" {
		t.Errorf("start value did not win in a placeholder: %q", got)
	}
}

func TestClickActionResolve(t *testing.T) {
	t.Cleanup(func() { SetStartVars(nil) })
	ca := &ClickAction{Kind: "goto", SlideID: "b", OnlyIf: "cluster=kind", Else: &ClickAction{Kind: "goto", SlideID: "a"}}
	if got := ca.Resolve(nil); got == nil || got.SlideID != "a" {
		t.Errorf("no value: got %+v, want the else action", got)
	}
	SetStartVars(map[string]string{"cluster": "kind"})
	if got := ca.Resolve(nil); got == nil || got.SlideID != "b" {
		t.Errorf("cluster=kind: got %+v, want the first action", got)
	}
	only := &ClickAction{Kind: "next", OnlyIf: "cluster!=kind"}
	if got := only.Resolve(nil); got != nil {
		t.Errorf("failed condition without else: got %+v, want none", got)
	}
	var none *ClickAction
	if none.Resolve(nil) != nil {
		t.Error("no action must stay no action")
	}
}
