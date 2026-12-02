package handlers

import (
	"fmt"
	"log"
	"net/http"

	"github.com/oktalz/gopherence/export/archive"
)

// exportArchive streams the raw deck directory (deck.json, slides/, assets/)
// as a .tar.gz — the store's own on-disk format, not a rendered bundle — so
// it can be served again with `gopherence --archive <file>`. Editor-gated
// like the other exports; credential sidecars and history are never included.
func (d *deps) exportArchive(w http.ResponseWriter, r *http.Request) {
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	slug := deckSlug(deck.Title)
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, slug+".tar.gz"))
	w.Header().Set("Cache-Control", "no-store")
	if err := archive.Write(w, d.st.Root(), slug); err != nil {
		// Headers are already sent; a truncated gzip stream is detected as
		// corrupt by the client, so logging is all that's left to do.
		log.Printf("export archive: %v", err)
	}
}
