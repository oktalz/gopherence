package render

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/oktalz/gopherence/model"
)

func takeSlide(t *testing.T, c model.TakeContent) model.Slide {
	t.Helper()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return model.Slide{ID: "s1", Elements: []model.Element{{
		ID: "rec", Type: "take", Size: model.Size{W: 800, H: 480}, Content: raw,
	}}}
}

func TestRenderTake(t *testing.T) {
	var got model.TakeContent
	d := model.Deck{TakePoster: func(c model.TakeContent) ([]byte, bool) {
		got = c
		return []byte(`<svg>frame</svg>`), true
	}}
	c := model.TakeContent{
		Src: "demos/k8s.take", Autoplay: true, AutoplayDelay: 300, Loop: true, HideControls: true,
		Speed: 1.5, IdleTimeLimit: 2, StartAt: "intro", StopAt: `a"b`,
	}
	html := Slide(d, takeSlide(t, c))

	if got.Src != c.Src {
		t.Errorf("TakePoster got src %q", got.Src)
	}
	for _, want := range []string{
		`class="el el-take" data-el-id="rec"`,
		`<img class="el-take-poster" alt="" src="data:image/svg+xml;base64,` +
			base64.StdEncoding.EncodeToString([]byte(`<svg>frame</svg>`)) + `"`,
		`data-take-src="/assets/demos/k8s.take"`,
		` data-autoplay data-autoplay-delay="300"`,
		` data-loop`,
		` data-controls="false"`,
		` data-speed="1.5"`,
		` data-idle-time-limit="2"`,
		` data-start-at="intro"`,
		` data-stop-at="a&#34;b"`,
		// no explicit poster: the stop point is the poster frame
		` data-poster="a&#34;b"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %s\nin: %s", want, html)
		}
	}
}

func TestRenderTakeMinimal(t *testing.T) {
	// No poster renderer (or an unreadable recording) leaves just the player.
	html := Slide(model.Deck{}, takeSlide(t, model.TakeContent{Src: "a.cast"}))
	if strings.Contains(html, "el-take-poster") {
		t.Error("unexpected poster without a TakePoster reader")
	}
	for _, unwanted := range []string{"data-autoplay", "data-loop", "data-controls", "data-speed", "data-poster", "data-start-at"} {
		if strings.Contains(html, unwanted) {
			t.Errorf("unexpected %s in %s", unwanted, html)
		}
	}
	if !strings.Contains(html, `data-take-src="/assets/a.cast"`) {
		t.Errorf("missing src in %s", html)
	}
}

func TestTakeSeconds(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want float64
		ok   bool
	}{
		{"14.8", 14.8, true},
		{" 0:14.8 ", 14.8, true},
		{"1:02.5", 62.5, true},
		{"1:02:03", 3723, true},
		{".5", 0.5, true},
		{"0", 0, true},
		{"", 0, false},
		{"intro", 0, false},
		{"1:", 0, false},
		{":5", 0, false},
		{"-1", 0, false},
		{"0:-1", 0, false},
		{"inf", 0, false},
		{"NaN", 0, false},
	} {
		got, ok := TakeSeconds(tc.in)
		if ok != tc.ok || (ok && math.Abs(got-tc.want) > 1e-9) {
			t.Errorf("TakeSeconds(%q) = %g, %v; want %g, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestRenderTakeMinutesSeconds(t *testing.T) {
	// The player only takes seconds or a marker, so m:ss reaches it as seconds.
	html := Slide(model.Deck{}, takeSlide(t, model.TakeContent{
		Src: "a.take", StartAt: "0:14.8", StopAt: "1:02:03", Poster: "intro",
	}))
	for _, want := range []string{` data-start-at="14.8"`, ` data-stop-at="3723"`, ` data-poster="intro"`} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %s in %s", want, html)
		}
	}
}
