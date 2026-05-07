package environment

import (
	"log"
	"os"
	"path/filepath"

	"github.com/oktalz/slides/version"
)

// Load applies env files in this order, each overlay overwriting earlier
// values:
//
//  1. ./slides.env       — per-project override committed alongside the deck
//  2. ./.env             — generic per-project override
//  3. ~/.slides/slides.env — user-global defaults
//
// Each file is optional. Parse errors on any one of them are logged and
// startup continues — a broken env file shouldn't keep the server down.
func Load() {
	for _, p := range []string{"slides.env", ".env"} {
		if err := LoadOne(p); err != nil {
			log.Printf("env: skipping %s: %v", p, err)
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		global := filepath.Join(home, ".slides", "slides.env")
		if err := LoadOne(global); err != nil {
			log.Printf("env: skipping %s: %v", global, err)
		}
	} else {
		log.Printf("env: cannot resolve home dir, skipping global slides.env: %v", err)
	}
	_ = version.Set()
}
