package render

import (
	"bytes"
	"strings"
	"testing"

	"github.com/oktalz/gopherence/model"
)

func TestRenderAudioRestart(t *testing.T) {
	var plain, restart bytes.Buffer
	renderAudio(&plain, model.Element{ID: "a"}, model.AudioContent{Src: "a.mp3"})
	if strings.Contains(plain.String(), "data-restart") {
		t.Errorf("default audio carries data-restart: %s", plain.String())
	}
	renderAudio(&restart, model.Element{ID: "a"}, model.AudioContent{Src: "a.mp3", Restart: true, AutoplayVar: `v"x`})
	if !strings.Contains(restart.String(), `data-autoplay-var="v&#34;x"`) {
		t.Errorf("missing data-autoplay-var in %s", restart.String())
	}
	if !strings.Contains(restart.String(), `class="el el-audio" data-restart="1"`) {
		t.Errorf("missing data-restart in %s", restart.String())
	}
}

func TestToggleClickAction(t *testing.T) {
	var b bytes.Buffer
	writeAnimAttrs(&b, model.Element{ID: "t", ClickAction: &model.ClickAction{Kind: "toggle", Var: "voice", Value: "auto", Remember: true}})
	for _, want := range []string{`data-click-action="toggle"`, `data-click-var="voice"`, `data-click-value="auto"`, `data-click-remember="1"`} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %s in %s", want, b.String())
		}
	}
}
