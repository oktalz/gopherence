package model

import "testing"

// TestDeckClone checks that Clone duplicates every mutable reference field,
// so a caller editing its copy can't reach back into the store's cached deck.
func TestDeckClone(t *testing.T) {
	orig := Deck{
		Title:       "t",
		Slides:      []string{"a", "b"},
		Transition:  &Transition{Type: "fade", Duration: 100},
		ViewerAuth:  &ViewerAuth{Mode: "users", Fields: []ViewerAuthField{{Name: "phone"}}},
		TempContext: &TempContext{Persistent: true, ID: "x"},
	}
	c := orig.Clone()

	c.Slides[0] = "z"
	c.Transition.Type = "zoom-in"
	c.ViewerAuth.Mode = "off"
	c.ViewerAuth.Fields[0].Name = "id"
	c.TempContext.ID = "y"

	if orig.Slides[0] != "a" {
		t.Errorf("Slides aliased: %q", orig.Slides[0])
	}
	if orig.Transition.Type != "fade" {
		t.Errorf("Transition aliased: %q", orig.Transition.Type)
	}
	if orig.ViewerAuth.Mode != "users" || orig.ViewerAuth.Fields[0].Name != "phone" {
		t.Errorf("ViewerAuth aliased: %+v", orig.ViewerAuth)
	}
	if orig.TempContext.ID != "x" {
		t.Errorf("TempContext aliased: %+v", orig.TempContext)
	}

	// Nil pointer sections stay nil rather than becoming empty structs.
	var zero Deck
	z := zero.Clone()
	if z.Transition != nil || z.ViewerAuth != nil || z.TempContext != nil {
		t.Errorf("zero-deck clone allocated pointer sections: %+v", z)
	}
}
