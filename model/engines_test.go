package model

import (
	"encoding/json"
	"testing"
)

func TestEngineCompat(t *testing.T) {
	for v, want := range map[string]string{"12.2.0": "12", "0.19.1": "0.19", "3": "3", "0.7": "0.7"} {
		if got := (Engine{Version: v}).Compat(); got != want {
			t.Errorf("Compat(%q) = %q, want %q", v, got, want)
		}
	}
}

func TestStampEngineVersions(t *testing.T) {
	cur := Engines["mermaid"].Compat()
	mm := func(id, content string) Element {
		return Element{ID: id, Type: "mermaid", Content: json.RawMessage(content)}
	}
	slide := func(els ...Element) Slide { return Slide{ID: "s", Elements: els} }
	tests := []struct {
		name string
		prev Slide
		next Element
		want string // engineVersion after the write
	}{
		{"new element", slide(), mm("a", `{"source":"graph TD; A-->B"}`), cur},
		{"new element keeps carried stamp", slide(), mm("a", `{"source":"x","engineVersion":"11"}`), "11"},
		{"legacy unchanged stays unstamped", slide(mm("a", `{"source":"x"}`)), mm("a", `{"source":"x","background":"#fff"}`), ""},
		{"legacy edited gets stamped", slide(mm("a", `{"source":"x"}`)), mm("a", `{"source":"y"}`), cur},
		{"look change restamps", slide(mm("a", `{"source":"x","engineVersion":"11"}`)), mm("a", `{"source":"x","look":"neo","engineVersion":"11"}`), cur},
		{"dropped key restored", slide(mm("a", `{"source":"x","engineVersion":"11"}`)), mm("a", `{"source":"x"}`), "11"},
		{"re-encoding is not an edit", slide(mm("a", `{"source":"a>b","engineVersion":"11"}`)), mm("a", `{"source":"a>b"}`), "11"},
		{"client cannot fake an unchanged stamp", slide(mm("a", `{"source":"x"}`)), mm("a", `{"source":"x","engineVersion":"99"}`), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sl := slide(tt.next)
			StampEngineVersions(&sl, func() Slide { return tt.prev })
			if got := EngineVersion(sl.Elements[0]); got != tt.want {
				t.Errorf("engineVersion = %q, want %q (content %s)", got, tt.want, sl.Elements[0].Content)
			}
		})
	}
}

func TestStampEngineVersionsContainerAndMath(t *testing.T) {
	math := `{"id":"m","type":"math","content":{"latex":"x^2"}}`
	cont := Element{ID: "c", Type: "container", Content: json.RawMessage(`{"children":[` + math + `]}`)}
	text := Element{ID: "t", Type: "text", Content: json.RawMessage(`{"markdown":"hi"}`)}
	sl := Slide{ID: "s", Elements: []Element{text, cont}}
	orig := sl.Elements
	StampEngineVersions(&sl, func() Slide { return Slide{} })

	kids := ContainerChildren(sl.Elements[1])
	if len(kids) != 1 || EngineVersion(kids[0]) != Engines["math"].Compat() {
		t.Fatalf("container child not stamped: %s", sl.Elements[1].Content)
	}
	if string(sl.Elements[0].Content) != `{"markdown":"hi"}` {
		t.Errorf("text element touched: %s", sl.Elements[0].Content)
	}
	if string(orig[1].Content) == string(sl.Elements[1].Content) {
		t.Error("caller's Elements backing array was mutated")
	}
}

func TestStampEngineVersionsSkipsLoadWithoutEngines(t *testing.T) {
	sl := Slide{ID: "s", Elements: []Element{{ID: "t", Type: "text", Content: json.RawMessage(`{}`)}}}
	StampEngineVersions(&sl, func() Slide { t.Fatal("prev loaded for a slide without engine elements"); return Slide{} })
}
