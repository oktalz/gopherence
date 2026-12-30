package environment

import (
	"log"
	"os"
	"path/filepath"

	"github.com/oktalz/gopherence/version"
)

// Prefix is the env-var namespace; LegacyPrefix is the pre-rename one, still
// honoured so existing setups keep working.
const (
	Prefix       = "GOPHERENCE_"
	LegacyPrefix = "SLIDES_"
)

// Lookup returns GOPHERENCE_<name>, falling back to the legacy SLIDES_<name>.
func Lookup(name string) (string, bool) {
	if v, ok := os.LookupEnv(Prefix + name); ok {
		return v, true
	}
	return os.LookupEnv(LegacyPrefix + name)
}

// Getenv is Lookup without the presence flag ("" when unset).
func Getenv(name string) string {
	v, _ := Lookup(name)
	return v
}

// Load applies env files in this order, each overlay overwriting earlier
// values:
//
//  1. ./gopherence.env                 — per-project override committed alongside the deck
//  2. ./.env                           — generic per-project override
//  3. ~/.gopherence/gopherence.env     — user-global defaults
//
// Each file is optional. Parse errors on any one of them are logged and
// startup continues — a broken env file shouldn't keep the server down.
func Load() {
	for _, p := range []string{"gopherence.env", ".env"} {
		if err := LoadOne(p); err != nil {
			log.Printf("env: skipping %s: %v", p, err)
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		global := filepath.Join(home, ".gopherence", "gopherence.env")
		if err := LoadOne(global); err != nil {
			log.Printf("env: skipping %s: %v", global, err)
		}
	} else {
		log.Printf("env: cannot resolve home dir, skipping global gopherence.env: %v", err)
	}
	_ = version.Set()
}
