package render

import (
	"bytes"
	"strings"
	"testing"

	"github.com/oktalz/gopherence/model"
)

func TestRenderTerminal_RunButtonOptions(t *testing.T) {
	var plain, custom bytes.Buffer
	renderTerminal(&plain, model.Deck{}, model.Element{ID: "t"}, model.TerminalContent{})
	for _, attr := range []string{"data-run-v", "data-run-label", "data-stop-label", "data-run-on-code"} {
		if strings.Contains(plain.String(), attr) {
			t.Errorf("default terminal carries %s", attr)
		}
	}

	d := model.Deck{}
	d.Theme.RunLabel = `Start "now"`
	d.Theme.StopLabel = "Halt"
	renderTerminal(&custom, d, model.Element{ID: "t"}, model.TerminalContent{RunButtonV: "bottom", RunButtonOnCode: true, CommandFromCodeID: "cmd"})
	for _, want := range []string{`data-run-on-code="1"`, `data-run-v="bottom"`, `data-run-label="Start &#34;now&#34;"`, `data-stop-label="Halt"`} {
		if !strings.Contains(custom.String(), want) {
			t.Errorf("missing %s in %s", want, custom.String())
		}
	}
}
