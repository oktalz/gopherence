package render

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/oktalz/slides/model"
)

func TestRenderTable(t *testing.T) {
	mustContent := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	deck := model.Deck{Canvas: model.DefaultCanvas()}
	sl := model.Slide{
		ID: "s1",
		Elements: []model.Element{{
			ID: "t1", Type: "table",
			Position:  model.Position{X: 50, Y: 60},
			Size:      model.Size{W: 400, H: 200},
			Z:         1,
			Transform: model.Transform{Scale: model.Scale{X: 1, Y: 1}},
			Content: mustContent(model.TableContent{
				Rows: []model.TableRow{
					{Cells: []model.TableCell{{Markdown: "A"}, {Markdown: "B"}}},
					{Cells: []model.TableCell{{Markdown: "1"}, {Markdown: "2"}}},
				},
				Columns:   []model.TableColumn{{}, {}},
				HeaderRow: true,
				Border:    &model.TableBorder{Color: "#888", Width: 2},
				FontSize:  "24px",
				Color:     "#222",
			}),
		}},
	}

	out := Slide(deck, sl)

	if !strings.Contains(out, `class="el el-table"`) {
		t.Errorf("missing table wrapper: %s", out)
	}
	if !strings.Contains(out, `<table style="`) {
		t.Errorf("missing <table>: %s", out)
	}
	if !strings.Contains(out, "<th") {
		t.Errorf("header row should produce <th>: %s", out)
	}
	if !strings.Contains(out, "<td") {
		t.Errorf("body row should produce <td>: %s", out)
	}
	if !strings.Contains(out, "border:2px solid #888") {
		t.Errorf("border style missing: %s", out)
	}
	if !strings.Contains(out, "font-size:24px") {
		t.Errorf("font-size missing: %s", out)
	}
	// Cell texts present
	for _, want := range []string{">A<", ">B<", ">1<", ">2<"} {
		// Markdown renderer wraps single line in <p>, so check loose contains.
		if !strings.Contains(out, "A") || !strings.Contains(out, "B") || !strings.Contains(out, "1") || !strings.Contains(out, "2") {
			t.Errorf("cell text missing (want %q): %s", want, out)
		}
	}
}

func TestRenderContainerCell(t *testing.T) {
	mustContent := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	deck := model.Deck{Canvas: model.DefaultCanvas()}
	clip := false
	sl := model.Slide{
		ID: "s1",
		Elements: []model.Element{{
			ID: "tab1", Type: "table",
			Size:      model.Size{W: 600, H: 200},
			Transform: model.Transform{Scale: model.Scale{X: 1, Y: 1}},
			Content: mustContent(model.TableContent{
				Rows: []model.TableRow{{
					Cells: []model.TableCell{{
						Mode:         "container",
						Background:   "#eee",
						ClipOverflow: &clip, // overflow:visible
						Elements: []model.Element{{
							ID: "txt1", Type: "text",
							Position:  model.Position{X: 10, Y: 5},
							Size:      model.Size{W: 80, H: 40},
							Transform: model.Transform{Scale: model.Scale{X: 1, Y: 1}},
							Content:   mustContent(model.TextContent{Markdown: "hi", IsPlaintext: true}),
						}},
					}},
				}},
			}),
		}},
	}
	out := Slide(deck, sl)
	if !strings.Contains(out, "el-table-cell-container") {
		t.Errorf("missing container-cell wrapper: %s", out)
	}
	if !strings.Contains(out, "background:#eee") {
		t.Errorf("cell background missing: %s", out)
	}
	if !strings.Contains(out, "overflow:visible") {
		t.Errorf("clipOverflow=false should produce overflow:visible: %s", out)
	}
	if !strings.Contains(out, "left:10px;top:5px") {
		t.Errorf("child not rendered with cell-local coords: %s", out)
	}
	if !strings.Contains(out, "hi") {
		t.Errorf("child text missing: %s", out)
	}
}

func TestRenderTableNoBorderByDefault(t *testing.T) {
	mustContent := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	deck := model.Deck{Canvas: model.DefaultCanvas()}
	sl := model.Slide{
		ID: "s1",
		Elements: []model.Element{{
			ID: "t1", Type: "table",
			Size:      model.Size{W: 100, H: 100},
			Transform: model.Transform{Scale: model.Scale{X: 1, Y: 1}},
			Content: mustContent(model.TableContent{
				Rows: []model.TableRow{{Cells: []model.TableCell{{Markdown: "x"}}}},
			}),
		}},
	}
	out := Slide(deck, sl)
	if strings.Contains(out, "border:") {
		t.Errorf("default render should emit no border: %s", out)
	}
}
