package store

import (
	"fmt"

	"github.com/oktalz/slides/model"
)

// RescaleCanvas changes the deck's canvas to newCanvas and rewrites every
// slide so element positions, sizes, and px-valued fields scale by the same
// factors. It is a single logical operation: globalMu is held exclusively
// for the duration so concurrent writes via PUT /api/deck or PUT /api/slide
// (which take globalMu.RLock) can't interleave a partial state.
//
// Holding globalMu exclusively also means no other writer can race us, so
// we don't take any per-slide locks during the rescan — every WriteSlide is
// blocked at globalMu.RLock() until we're done.
//
// The function is idempotent: when newCanvas already equals the current
// canvas it returns the deck unchanged without touching slides. Returns the
// updated deck (post-write, with bumped Version).
func (s *Store) RescaleCanvas(newCanvas model.Canvas) (model.Deck, error) {
	if newCanvas.Width <= 0 || newCanvas.Height <= 0 {
		return model.Deck{}, fmt.Errorf("invalid canvas size")
	}

	s.globalMu.Lock()
	defer s.globalMu.Unlock()

	deck, err := s.readDeckUnlocked()
	if err != nil {
		return deck, err
	}
	oldCanvas := deck.Canvas
	if oldCanvas.Width == newCanvas.Width && oldCanvas.Height == newCanvas.Height {
		return deck, nil
	}

	// Walk every slide on disk (not just deck.Slides) so orphaned slide files
	// — those reconcileDeck would re-attach — also get rescaled. Otherwise
	// they'd come back at the wrong scale next startup.
	ids, err := s.ListSlideFiles()
	if err != nil {
		return deck, err
	}
	for _, id := range ids {
		sl, err := s.readSlideUnlocked(id)
		if err != nil {
			return deck, fmt.Errorf("read slide %s: %w", id, err)
		}
		sl = model.RescaleSlide(sl, oldCanvas, newCanvas)
		if _, err := s.writeSlideLocked(sl); err != nil {
			return deck, fmt.Errorf("write slide %s: %w", id, err)
		}
	}

	deck.Canvas = newCanvas
	written, err := s.writeDeckLocked(deck)
	if err != nil {
		return deck, err
	}
	return written, nil
}
