package model

import (
	"encoding/json"
	"testing"
)

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestScalePxString(t *testing.T) {
	cases := []struct {
		in     string
		factor float64
		want   string
	}{
		{"64px", 2.0, "128px"},
		{"64px", 0.5, "32px"},
		{"  20px ", 1.5, "30px"},
		{"", 2.0, ""},
		{"1.5rem", 2.0, "1.5rem"},
		{"1em", 2.0, "1em"},
		{"100%", 2.0, "100%"},
		{"abc", 2.0, "abc"},
	}
	for _, c := range cases {
		got := scalePxString(c.in, c.factor)
		if got != c.want {
			t.Errorf("scalePxString(%q, %v) = %q, want %q", c.in, c.factor, got, c.want)
		}
	}
}

func TestRescaleSlide_Basic(t *testing.T) {
	old := Canvas{Width: 1920, Height: 1080}
	new := Canvas{Width: 3840, Height: 2160} // FHD → 4K, 2x both axes

	sl := Slide{
		ID: "s1",
		Elements: []Element{{
			ID:       "e1",
			Type:     "text",
			Position: Position{X: 100, Y: 200},
			Size:     Size{W: 800, H: 120},
			Content:  mustJSON(t, TextContent{Markdown: "hi", FontSize: "64px"}),
		}},
	}
	out := RescaleSlide(sl, old, new)
	el := out.Elements[0]
	if el.Position.X != 200 || el.Position.Y != 400 {
		t.Errorf("position = %+v, want {200, 400}", el.Position)
	}
	if el.Size.W != 1600 || el.Size.H != 240 {
		t.Errorf("size = %+v, want {1600, 240}", el.Size)
	}
	var c TextContent
	if err := json.Unmarshal(el.Content, &c); err != nil {
		t.Fatal(err)
	}
	if c.FontSize != "128px" {
		t.Errorf("fontSize = %q, want 128px", c.FontSize)
	}
}

func TestRescaleSlide_NestedContainer(t *testing.T) {
	old := Canvas{Width: 1920, Height: 1080}
	new := Canvas{Width: 2560, Height: 1440} // 4:3 ratio for sx=sy=1.333…

	child := Element{
		ID:       "ch1",
		Type:     "text",
		Position: Position{X: 30, Y: 60},
		Size:     Size{W: 300, H: 90},
		Content:  mustJSON(t, TextContent{Markdown: "x", FontSize: "30px"}),
	}
	containerEl := Element{
		ID:       "c1",
		Type:     "container",
		Position: Position{X: 100, Y: 200},
		Size:     Size{W: 600, H: 400},
		Content:  mustJSON(t, ContainerContent{Children: []Element{child}}),
	}
	sl := Slide{ID: "s1", Elements: []Element{containerEl}}

	out := RescaleSlide(sl, old, new)
	got := out.Elements[0]
	// 1920 → 2560 is ×4/3 ≈ 1.333. Round(100*4/3)=133.
	if got.Position.X != 133 {
		t.Errorf("container x = %d, want 133", got.Position.X)
	}
	var cc ContainerContent
	if err := json.Unmarshal(got.Content, &cc); err != nil {
		t.Fatal(err)
	}
	if len(cc.Children) != 1 {
		t.Fatalf("child count = %d, want 1", len(cc.Children))
	}
	ch := cc.Children[0]
	if ch.Position.X != 40 { // round(30 * 4/3) = 40
		t.Errorf("child x = %d, want 40", ch.Position.X)
	}
	var tc TextContent
	if err := json.Unmarshal(ch.Content, &tc); err != nil {
		t.Fatal(err)
	}
	if tc.FontSize != "40px" { // round(30 * 4/3) = 40
		t.Errorf("child fontSize = %q, want 40px", tc.FontSize)
	}
}

func TestRescaleSlide_Table(t *testing.T) {
	old := Canvas{Width: 1920, Height: 1080}
	new := Canvas{Width: 3840, Height: 2160} // ×2 both

	rowH := 100
	colW := 250
	tbl := TableContent{
		FontSize:    "20px",
		CellPadding: 8,
		Border:      &TableBorder{Width: 2, Color: "#000"},
		Rows: []TableRow{{
			Height: &rowH,
			Cells: []TableCell{{
				FontSize: "16px", Markdown: "x",
			}},
		}},
		Columns: []TableColumn{{Width: &colW}},
	}
	el := Element{
		ID:       "t1",
		Type:     "table",
		Position: Position{X: 0, Y: 0},
		Size:     Size{W: 800, H: 200},
		Content:  mustJSON(t, tbl),
	}
	sl := Slide{ID: "s1", Elements: []Element{el}}
	out := RescaleSlide(sl, old, new)

	var got TableContent
	if err := json.Unmarshal(out.Elements[0].Content, &got); err != nil {
		t.Fatal(err)
	}
	if got.FontSize != "40px" {
		t.Errorf("table fontSize = %q, want 40px", got.FontSize)
	}
	if got.CellPadding != 16 {
		t.Errorf("cellPadding = %d, want 16", got.CellPadding)
	}
	if got.Border.Width != 4 {
		t.Errorf("border width = %d, want 4", got.Border.Width)
	}
	if *got.Rows[0].Height != 200 {
		t.Errorf("row height = %d, want 200", *got.Rows[0].Height)
	}
	if got.Rows[0].Cells[0].FontSize != "32px" {
		t.Errorf("cell fontSize = %q, want 32px", got.Rows[0].Cells[0].FontSize)
	}
	if *got.Columns[0].Width != 500 {
		t.Errorf("col width = %d, want 500", *got.Columns[0].Width)
	}
}

func TestRescaleSlide_ZeroOldCanvasIsNoOp(t *testing.T) {
	sl := Slide{Elements: []Element{{Position: Position{X: 100}, Size: Size{W: 200}}}}
	out := RescaleSlide(sl, Canvas{}, Canvas{Width: 3840, Height: 2160})
	if out.Elements[0].Position.X != 100 {
		t.Errorf("expected no-op when oldCanvas is zero, got x=%d", out.Elements[0].Position.X)
	}
}
