package handlers

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/oktalz/go-take/cast"
	"github.com/oktalz/go-take/export"

	"github.com/oktalz/gopherence/model"
	"github.com/oktalz/gopherence/render"
)

// takePosterMax bounds the poster cache. Entries are a few KB of SVG and a
// deck rarely has more than a handful of recordings, so this only guards
// against a recording edited many times over a long session.
const takePosterMax = 64

// takePosterCache memoises poster SVGs. The key carries the asset's size and
// mtime, so re-uploading a recording misses instead of serving a stale
// frame. The zero value is ready to use.
type takePosterCache struct {
	m  map[string][]byte
	mu sync.Mutex
}

// takePoster renders the poster frame of a recording element as SVG. Only
// deck assets are read: remote URLs would make the server fetch whatever an
// author typed, and the player can't load them anyway (CSP connect-src).
func (d *deps) takePoster(c model.TakeContent) ([]byte, bool) {
	rel, ok := takeAsset(c.Src)
	if !ok {
		return nil, false
	}
	root := d.st.AssetsRoot()
	fi, err := root.Stat(rel)
	if err != nil || fi.IsDir() {
		return nil, false
	}
	at := render.TakePosterAt(c)
	key := fmt.Sprintf("%s\x00%d\x00%d\x00%s\x00%g", rel, fi.Size(), fi.ModTime().UnixNano(), at, c.IdleTimeLimit)

	d.takes.mu.Lock()
	svg, ok := d.takes.m[key]
	d.takes.mu.Unlock()
	if ok {
		return svg, svg != nil
	}

	svg = renderTakePoster(root.FS(), rel, at, c.IdleTimeLimit)
	d.takes.mu.Lock()
	if d.takes.m == nil || len(d.takes.m) >= takePosterMax {
		d.takes.m = make(map[string][]byte)
	}
	d.takes.m[key] = svg // nil too: a broken file isn't re-parsed per render
	d.takes.mu.Unlock()
	return svg, svg != nil
}

// takeAsset reports whether src names a deck asset (see takePoster).
func takeAsset(src string) (string, bool) {
	if src == "" || strings.Contains(src, "://") || strings.HasPrefix(src, "/") {
		return "", false
	}
	return src, true
}

func readTake(fsys fs.FS, rel string) (*cast.Cast, error) {
	f, err := fsys.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return cast.Read(f)
}

func renderTakePoster(fsys fs.FS, rel, at string, idle float64) []byte {
	c, err := readTake(fsys, rel)
	if err != nil {
		return nil
	}
	var buf bytes.Buffer
	if err := export.SVGFrame(&buf, c, export.Options{At: takeRecordingTime(c, at, idle)}); err != nil {
		return nil
	}
	return buf.Bytes()
}

// takeRecordingTime turns a player time spec into the recording time
// export.ScreenAt expects. The player measures seconds with pauses capped at
// the idle limit, the exporter without: a numeric time is mapped across the
// capped pauses so both show the same screen. Times may be written as
// minutes:seconds (render.TakeSeconds). Marker labels resolve to the
// marker's own time; "" or an unknown label means the end (-1).
func takeRecordingTime(c *cast.Cast, at string, idle float64) float64 {
	at = strings.TrimSpace(at)
	if at == "" {
		return -1
	}
	t, ok := render.TakeSeconds(at)
	if !ok {
		if mt, err := c.MarkerTime(at); err == nil {
			return mt
		}
		return -1
	}
	if idle <= 0 {
		idle = c.Header.IdleTimeLimit
	}
	if idle <= 0 {
		return t
	}
	raw, capped := 0.0, 0.0
	for _, e := range c.Events {
		cd := min(e.Delay, idle)
		if capped+cd > t {
			return raw + (t - capped)
		}
		raw += e.Delay
		capped += cd
	}
	return raw
}

// getTakePoster serves a recording's poster frame as SVG for the editor,
// which draws elements client-side and has no rendered slide HTML to take
// the inline poster from. Query: src (asset path), poster, stopAt, idle.
func (d *deps) getTakePoster(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	c := model.TakeContent{Src: q.Get("src"), Poster: q.Get("poster"), StopAt: q.Get("stopAt")}
	c.IdleTimeLimit, _ = strconv.ParseFloat(q.Get("idle"), 64)
	svg, ok := d.takePoster(c)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	// Opened directly, an SVG is a document: keep it inert.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.Header().Set("Cache-Control", "no-cache")
	h := fnv.New64a()
	_, _ = h.Write(svg)
	if writeETagIfMatch(w, r, fmt.Sprintf("tp-%x", h.Sum64())) {
		return
	}
	_, _ = w.Write(svg)
}

// takeMarker is a marker of a recording, at its time in the player.
type takeMarker struct {
	Label string  `json:"label"`
	T     float64 `json:"t"`
}

// getTakeInfo lists a recording's markers and duration for the editor, which
// offers the markers for the start, stop and poster fields. Times are player
// times: pauses capped at idle (query; default the recording's own limit).
func (d *deps) getTakeInfo(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rel, ok := takeAsset(q.Get("src"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	c, err := readTake(d.st.AssetsRoot().FS(), rel)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	idle, _ := strconv.ParseFloat(q.Get("idle"), 64)
	if idle <= 0 {
		idle = c.Header.IdleTimeLimit
	}
	info := struct {
		Markers  []takeMarker `json:"markers"`
		Duration float64      `json:"duration"`
	}{Markers: []takeMarker{}}
	t := 0.0
	for _, e := range c.Events {
		if idle > 0 {
			t += min(e.Delay, idle)
		} else {
			t += e.Delay
		}
		if e.Code == cast.Marker && e.Data != "" {
			info.Markers = append(info.Markers, takeMarker{Label: e.Data, T: t})
		}
	}
	info.Duration = t
	writeJSON(w, info)
}
