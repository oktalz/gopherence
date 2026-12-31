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
	renderAudio(&restart, model.Element{ID: "a"}, model.AudioContent{Src: "a.mp3", Restart: true})
	if !strings.Contains(restart.String(), `class="el el-audio" data-restart="1"`) {
		t.Errorf("missing data-restart in %s", restart.String())
	}
}
