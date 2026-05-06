package render

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/oktalz/slides/model"
)

func TestRenderContainer(t *testing.T) {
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
			ID: "c1", Type: "container",
			Position: model.Position{X: 100, Y: 200},
			Size:     model.Size{W: 800, H: 400},
			Z:        1,
			Transform: model.Transform{
				Scale: model.Scale{X: 1, Y: 1},
			},
			Content: mustContent(model.ContainerContent{
				Children: []model.Element{{
					ID: "t1", Type: "text",
					Position: model.Position{X: 20, Y: 20},
					Size:     model.Size{W: 200, H: 80},
					Z:        1,
					Transform: model.Transform{
						Scale: model.Scale{X: 1, Y: 1},
					},
					Content: mustContent(model.TextContent{Markdown: "child", IsPlaintext: true}),
				}},
				Background: &model.Background{Color: "#eee"},
			}),
		}},
	}

	out := Slide(deck, sl)

	if !strings.Contains(out, `class="el el-container"`) {
		t.Errorf("missing container element: %s", out)
	}
	// Container's own absolute box on the slide
	if !strings.Contains(out, `left:100px;top:200px;width:800px;height:400px`) {
		t.Errorf("container box missing: %s", out)
	}
	if !strings.Contains(out, "overflow:hidden") {
		t.Errorf("container should clip overflow by default: %s", out)
	}
	if !strings.Contains(out, "background-color:#eee") {
		t.Errorf("container background missing: %s", out)
	}
	// Child rendered after container open tag, with its own absolute coords
	// (relative to container via positioned-ancestor CSS).
	if !strings.Contains(out, `left:20px;top:20px;width:200px;height:80px`) {
		t.Errorf("child not rendered with relative coords: %s", out)
	}
	if !strings.Contains(out, "child") {
		t.Errorf("child text missing: %s", out)
	}
}

func TestRenderContainerEllipse(t *testing.T) {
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
			ID: "c1", Type: "container",
			Size:      model.Size{W: 200, H: 200},
			Transform: model.Transform{Scale: model.Scale{X: 1, Y: 1}},
			Content: mustContent(model.ContainerContent{
				Children: []model.Element{},
				Shape:    "ellipse",
			}),
		}},
	}
	out := Slide(deck, sl)
	if !strings.Contains(out, "border-radius:50%") {
		t.Errorf("ellipse container should set border-radius:50%%; got: %s", out)
	}
}

func TestRenderContainerRectNoBorderRadius(t *testing.T) {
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
			ID: "c1", Type: "container",
			Size:      model.Size{W: 200, H: 200},
			Transform: model.Transform{Scale: model.Scale{X: 1, Y: 1}},
			Content: mustContent(model.ContainerContent{
				Children: []model.Element{},
			}),
		}},
	}
	out := Slide(deck, sl)
	if strings.Contains(out, "border-radius:50%") {
		t.Errorf("default rect container should not set border-radius; got: %s", out)
	}
}

func TestRenderContainerSkipsNested(t *testing.T) {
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
			ID: "c1", Type: "container",
			Size: model.Size{W: 100, H: 100},
			Transform: model.Transform{
				Scale: model.Scale{X: 1, Y: 1},
			},
			Content: mustContent(model.ContainerContent{
				Children: []model.Element{{
					ID: "c2", Type: "container",
					Size:      model.Size{W: 50, H: 50},
					Transform: model.Transform{Scale: model.Scale{X: 1, Y: 1}},
				}},
			}),
		}},
	}
	out := Slide(deck, sl)
	// Outer container present, inner one silently dropped.
	if strings.Count(out, "el-container") != 1 {
		t.Errorf("nested container should be skipped, got: %s", out)
	}
}
