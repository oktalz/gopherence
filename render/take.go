package render

import (
	"encoding/base64"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/oktalz/gopherence/model"
)

// renderTake emits a terminal recording element: a still poster frame,
// rendered server-side, plus a placeholder the viewer mounts the gotake
// player into (ui/static/take-render.js). Print, the editor and thumbnails
// never load the player, so the poster is all they show.
//
// The poster is an <img> with a data: URL rather than inline SVG: the SVG
// carries a global <style> and fixed ids that would leak into the slide.
func renderTake(b io.Writer, d model.Deck, el model.Element, c model.TakeContent) {
	_, _ = io.WriteString(b, `<div class="el el-take"`)
	writeAnimAttrs(b, el)
	_, _ = io.WriteString(b, ` style="`)
	writeElementStyle(b, el)
	_, _ = io.WriteString(b, `">`)
	if d.TakePoster != nil && c.Src != "" {
		if svg, ok := d.TakePoster(c); ok {
			_, _ = io.WriteString(b, `<img class="el-take-poster" alt="" src="data:image/svg+xml;base64,`)
			_, _ = io.WriteString(b, base64.StdEncoding.EncodeToString(svg))
			_, _ = io.WriteString(b, `" style="width:100%;height:100%;object-fit:contain;display:block">`)
		}
	}
	_, _ = io.WriteString(b, `<div class="el-take-player" data-take-src="`)
	writeEsc(b, assetURL(c.Src))
	_, _ = io.WriteString(b, `"`)
	if c.Autoplay {
		_, _ = io.WriteString(b, ` data-autoplay`)
		if c.AutoplayDelay > 0 {
			_, _ = io.WriteString(b, ` data-autoplay-delay="`)
			writeInt(b, c.AutoplayDelay)
			_, _ = io.WriteString(b, `"`)
		}
	}
	if c.Loop {
		_, _ = io.WriteString(b, ` data-loop`)
	}
	if c.HideControls {
		_, _ = io.WriteString(b, ` data-controls="false"`)
	}
	writeTakeFloat(b, "speed", c.Speed)
	writeTakeFloat(b, "idle-time-limit", c.IdleTimeLimit)
	writeTakeTime(b, "start-at", c.StartAt)
	writeTakeTime(b, "stop-at", c.StopAt)
	writeTakeTime(b, "poster", TakePosterAt(c))
	_, _ = io.WriteString(b, `></div></div>`)
}

// TakePosterAt is the time (seconds or marker label) of the poster frame:
// Poster, else StopAt, else "" for the end of the recording.
func TakePosterAt(c model.TakeContent) string {
	if c.Poster != "" {
		return c.Poster
	}
	return c.StopAt
}

// TakeSeconds parses a time as the gotake CLI does: seconds ("14.8"),
// minutes:seconds ("0:14.8") or hours:minutes:seconds ("1:02:03"). ok is
// false for anything else, which is then a marker label.
func TakeSeconds(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	t := 0.0
	for p := range strings.SplitSeq(s, ":") {
		v, err := strconv.ParseFloat(p, 64)
		if err != nil || v < 0 || math.IsInf(v, 0) || math.IsNaN(v) {
			return 0, false
		}
		t = t*60 + v
	}
	return t, true
}

// writeTakeTime writes a start/stop/poster time. The player only takes
// seconds or a marker label, so minutes:seconds is converted here.
func writeTakeTime(b io.Writer, name, v string) {
	if t, ok := TakeSeconds(v); ok {
		v = strconv.FormatFloat(t, 'f', -1, 64)
	}
	writeTakeAttr(b, name, v)
}

func writeTakeAttr(b io.Writer, name, v string) {
	if v == "" {
		return
	}
	_, _ = io.WriteString(b, ` data-`)
	_, _ = io.WriteString(b, name)
	_, _ = io.WriteString(b, `="`)
	writeEsc(b, v)
	_, _ = io.WriteString(b, `"`)
}

func writeTakeFloat(b io.Writer, name string, v float64) {
	if v <= 0 {
		return
	}
	writeTakeAttr(b, name, strconv.FormatFloat(v, 'g', -1, 64))
}
