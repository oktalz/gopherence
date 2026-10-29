package render

import (
	"encoding/json"
	"testing"

	"github.com/oktalz/gopherence/model"
)

func TestPrepareElement_TopLevelTypes(t *testing.T) {
	raw := func(v any) json.RawMessage {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	tests := []struct {
		name      string
		element   model.Element
		wantType  string // expected concrete type name of de.content, "" means nil
	}{
		{"text", mkEl("t", "text", raw(model.TextContent{Markdown: "hi"})), "model.TextContent"},
		{"image", mkEl("i", "image", raw(model.ImageContent{Src: "x.png"})), "model.ImageContent"},
		{"shape", mkEl("s", "shape", raw(model.ShapeContent{Shape: "rect"})), "model.ShapeContent"},
		{"code", mkEl("c", "code", raw(model.CodeContent{Source: "x"})), "model.CodeContent"},
		{"url", mkEl("u", "url", raw(model.URLContent{URL: "https://x"})), "model.URLContent"},
		{"chart", mkEl("ch", "chart", raw(map[string]any{"type": "bar"})), ""}, // chart stays raw
		{"unknown", mkEl("k", "what", json.RawMessage(`{}`)), ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			de := prepareElement(tt.element)
			if de.el.ID != tt.element.ID {
				t.Errorf("element identity lost: got %q want %q", de.el.ID, tt.element.ID)
			}
			got := concreteTypeName(de.content)
			if got != tt.wantType {
				t.Errorf("content type: got %q want %q", got, tt.wantType)
			}
		})
	}
}

func TestPrepareElement_ContainerRecurses(t *testing.T) {
	raw := func(v any) json.RawMessage {
		b, _ := json.Marshal(v)
		return b
	}
	el := mkEl("c1", "container", raw(model.ContainerContent{
		Children: []model.Element{
			mkEl("t1", "text", raw(model.TextContent{Markdown: "a"})),
			mkEl("i1", "image", raw(model.ImageContent{Src: "x.png"})),
			// nested container filtered defensively
			mkEl("c2", "container", raw(model.ContainerContent{})),
		},
	}))
	de := prepareElement(el)
	if _, ok := de.content.(model.ContainerContent); !ok {
		t.Fatalf("container content not decoded: %T", de.content)
	}
	if len(de.children) != 2 {
		t.Fatalf("expected 2 non-container children, got %d", len(de.children))
	}
	if _, ok := de.children[0].content.(model.TextContent); !ok {
		t.Errorf("first child not pre-decoded as text: %T", de.children[0].content)
	}
	if _, ok := de.children[1].content.(model.ImageContent); !ok {
		t.Errorf("second child not pre-decoded as image: %T", de.children[1].content)
	}
}

func mkEl(id, typ string, content json.RawMessage) model.Element {
	return model.Element{
		ID: id, Type: typ,
		Position:  model.Position{X: 0, Y: 0},
		Size:      model.Size{W: 100, H: 100},
		Z:         1,
		Transform: model.Transform{Scale: model.Scale{X: 1, Y: 1}},
		Content:   content,
	}
}

func concreteTypeName(v any) string {
	if v == nil {
		return ""
	}
	switch v.(type) {
	case model.TextContent:
		return "model.TextContent"
	case model.ImageContent:
		return "model.ImageContent"
	case model.GIFContent:
		return "model.GIFContent"
	case model.VideoContent:
		return "model.VideoContent"
	case model.AudioContent:
		return "model.AudioContent"
	case model.TTSContent:
		return "model.TTSContent"
	case model.ShapeContent:
		return "model.ShapeContent"
	case model.CodeContent:
		return "model.CodeContent"
	case model.EmbedContent:
		return "model.EmbedContent"
	case model.IframeContent:
		return "model.IframeContent"
	case model.MathContent:
		return "model.MathContent"
	case model.URLContent:
		return "model.URLContent"
	case model.TerminalContent:
		return "model.TerminalContent"
	case model.MermaidContent:
		return "model.MermaidContent"
	case model.QRCodeContent:
		return "model.QRCodeContent"
	case model.ContainerContent:
		return "model.ContainerContent"
	case model.TableContent:
		return "model.TableContent"
	}
	return "unknown"
}
