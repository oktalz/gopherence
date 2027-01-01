package handlers

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"

	"github.com/oktalz/gopherence/export/htmlbundle"
	"github.com/oktalz/gopherence/render"
	"github.com/oktalz/gopherence/ui"
)

// exportHTML builds a self-contained, offline HTML bundle of the whole deck and
// streams it as a .zip. The bundle is the viewer shell + every static asset +
// the deck's media, with each slide's live render HTML and JSON baked in so it
// runs with no server (see export/htmlbundle). Editor-gated: it exposes full
// deck content and renders dynamic (terminal/code) elements server-side.
func (d *deps) exportHTML(w http.ResponseWriter, _ *http.Request) {
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}

	deckJSON, err := json.Marshal(deck)
	if err != nil {
		httpErr(w, err)
		return
	}

	// /api/slides summary list — mirror listSlides exactly so the viewer's
	// hidden/autoplay filtering behaves identically offline.
	type summary struct {
		ID          string `json:"id"`
		Title       string `json:"title,omitempty"`
		Hidden      bool   `json:"hidden,omitempty"`
		HideInPrint bool   `json:"hideInPrint,omitempty"`
		HideInView  bool   `json:"hideInView,omitempty"`
		Excluded    bool   `json:"excluded,omitempty"`
		HasAutoplay bool   `json:"hasAutoplay,omitempty"`
	}
	summaries := make([]summary, 0, len(deck.Slides))

	// Wire the dynamic-content readers so rendered HTML matches the live viewer
	// (terminal output, code-from-file, etc.).
	deck.TmpFileReader = d.readTerminalFile
	deck.TmpContextReader = d.readContextFile
	deck.TerminalRunReader = d.readTerminalRun
	deck.TakePoster = d.takePoster

	slides := make([]htmlbundle.Slide, 0, len(deck.Slides))
	for _, id := range deck.Slides {
		sl, err := d.st.ReadSlide(id)
		if err != nil {
			log.Printf("export html: skip slide %s: %v", id, err)
			summaries = append(summaries, summary{ID: id})
			continue
		}
		summaries = append(summaries, summary{
			ID: sl.ID, Title: sl.Title, Hidden: sl.Hidden, HideInPrint: sl.HideInPrint, HideInView: sl.HideInView, Excluded: sl.Excluded(deck.Vars), HasAutoplay: slideHasAutoplay(sl),
		})
		data, err := json.Marshal(sl)
		if err != nil {
			httpErr(w, err)
			return
		}
		slides = append(slides, htmlbundle.Slide{
			ID:       sl.ID,
			DataJSON: data,
			HTML:     render.Slide(deck, sl),
		})
	}

	slidesJSON, err := json.Marshal(summaries)
	if err != nil {
		httpErr(w, err)
		return
	}

	staticFS, err := ui.StaticFS()
	if err != nil {
		httpErr(w, err)
		return
	}

	in := htmlbundle.Input{
		IndexHTML:  ui.Viewer,
		DeckJSON:   deckJSON,
		SlidesJSON: slidesJSON,
		Slides:     slides,
		Terminal:   d.bakedTerminalRuns(),
		StaticFS:   staticFS,
		AssetsFS:   d.st.AssetsRoot().FS(),
	}

	filename := deckSlug(deck.Title) + ".zip"
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, filename))
	w.Header().Set("Cache-Control", "no-store")
	if err := htmlbundle.Build(w, in); err != nil {
		// Headers are likely already sent; log and stop. A truncated zip is the
		// worst case, which the client will detect as corrupt.
		log.Printf("export html: build failed: %v", err)
	}
}

// bakedTerminalRuns snapshots the cached terminal output, keyed "<slideID>:<elID>",
// so the offline bundle can replay the last run of each terminal element.
func (d *deps) bakedTerminalRuns() map[string]json.RawMessage {
	d.runMu.RLock()
	defer d.runMu.RUnlock()
	if len(d.runs) == 0 {
		return nil
	}
	out := make(map[string]json.RawMessage, len(d.runs))
	for key, run := range d.runs {
		if b, err := json.Marshal(run); err == nil {
			out[key] = b
		}
	}
	return out
}
