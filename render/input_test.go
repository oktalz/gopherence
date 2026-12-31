package render

import (
	"bytes"
	"strings"
	"testing"

	"github.com/oktalz/gopherence/model"
)

func TestRenderInput(t *testing.T) {
	var plain, full bytes.Buffer
	renderInput(&plain, model.Deck{}, model.Element{ID: "i"}, model.InputContent{Var: "host"})
	if strings.Contains(plain.String(), "data-remember") {
		t.Errorf("default input carries data-remember: %s", plain.String())
	}

	c := model.InputContent{Var: "host", Value: `a"b`, Placeholder: "<name>", Remember: true, FontSize: "30px", Color: "#fff", Background: "#000"}
	renderInput(&full, model.Deck{}, model.Element{ID: "i"}, c)
	for _, want := range []string{`data-var="host"`, `data-remember="1"`, `value="a&#34;b"`, `placeholder="&lt;name&gt;"`, `font-size:30px;color:#fff;background:#000;`} {
		if !strings.Contains(full.String(), want) {
			t.Errorf("missing %s in %s", want, full.String())
		}
	}
}

func TestSlideRendersInput(t *testing.T) {
	sl := model.Slide{Elements: []model.Element{{ID: "i", Type: "input", Content: []byte(`{"var":"host","value":"example.com"}`)}}}
	if out := Slide(model.Deck{}, sl); !strings.Contains(out, `class="el-input-field"`) || !strings.Contains(out, `value="example.com"`) {
		t.Errorf("slide lacks the input field: %s", out)
	}
}
