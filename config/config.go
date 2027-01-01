package config

import (
	"flag"
	"strconv"
	"strings"

	"github.com/oktalz/gopherence/environment"
)

type Config struct {
	Addr string
	Dir  string

	// Bwrap selects the terminal sandbox mode: "off" (default), "isolate"
	// (every terminal command's external binaries run in a bubblewrap
	// sandbox with no external network) or "net" (sandbox with external
	// network access). Linux only; requires bwrap installed. Validated at
	// startup by handlers.CheckBwrap.
	Bwrap string

	// BwrapRO/BwrapRW are comma-separated extra host paths mounted into the
	// sandbox (with --bwrap): read-only and read-write respectively. The run
	// root is always writable; everything else needs opting in.
	BwrapRO string
	BwrapRW string

	// SetHeaders: comma-separated Name=Value request headers stamped on
	// every request, standing in for the proxy a deck was made for.
	SetHeaders string

	// Vars: comma-separated name=value deck values given at start. They win
	// over the deck's own and drive the slides' onlyIf conditions.
	Vars string

	// Remote/packed sources. When GitURL or Archive is set the deck is
	// cloned / unpacked into a temp dir at startup and served from there.
	// Dir, GitURL and Archive are mutually exclusive.
	GitURL   string // repository to clone
	GitRef   string // branch or tag; empty = default branch
	Archive  string // .tar.gz / .tar: local path, http(s) URL, or "-" for stdin
	DeckPath string // deck directory inside the repo/archive; empty = auto-pick

	// Reverse-HTTP tunnel (github.com/oktalz/reverse-http). Optional: when
	// RhttpAddr is empty the tunnel is not started and the server only serves
	// the local listener. When set, the same mux is exposed via mTLS to the
	// configured proxy in addition to the local listener.
	RhttpAddr       string // proxy host:port (also enables the feature)
	RhttpSNI        string // TLS SNI sent to the proxy; defaults to host part of RhttpAddr
	RhttpCert       string // path to client mTLS cert (PEM)
	RhttpKey        string // path to client mTLS key  (PEM)
	RhttpCA         string // path to CA bundle used to verify the proxy (PEM)
	Port            int
	RhttpConns      int // parallel connection slots; defaults to 1 when zero
	RhttpMaxStreams int // SETTINGS_MAX_CONCURRENT_STREAMS per tunnel; 0 uses rhttp's default (100)
	Version         bool
	NoAdmin         bool
}

func Get() Config {
	// Loopback default: terminal endpoint runs shell, so opt-in for LAN exposure. *_ADDR kept for back-compat.
	// Names are suffixes: GOPHERENCE_<name>, falling back to legacy SLIDES_<name>.
	defaultAddr := envStr("ADDRESS", envStr("ADDR", "127.0.0.1"))
	c := Config{
		Addr:            defaultAddr,
		Port:            envInt("PORT", 8080),
		Dir:             envStr("DIR", ""),
		NoAdmin:         envBool("NO_ADMIN", false),
		Bwrap:           envStr("BWRAP", "off"),
		BwrapRO:         envStr("BWRAP_RO", ""),
		BwrapRW:         envStr("BWRAP_RW", ""),
		SetHeaders:      envStr("SET_HEADERS", ""),
		Vars:            envStr("VARS", ""),
		GitURL:          envStr("GIT_URL", ""),
		GitRef:          envStr("GIT_REF", ""),
		Archive:         envStr("ARCHIVE", ""),
		DeckPath:        envStr("DECK_PATH", envStr("GIT_PATH", "")),
		RhttpAddr:       envStr("RHTTP_ADDR", ""),
		RhttpSNI:        envStr("RHTTP_SNI", ""),
		RhttpCert:       envStr("RHTTP_CERT", ""),
		RhttpKey:        envStr("RHTTP_KEY", ""),
		RhttpCA:         envStr("RHTTP_CA", ""),
		RhttpConns:      envInt("RHTTP_CONNS", 1),
		RhttpMaxStreams: envInt("RHTTP_MAX_STREAMS", 0),
	}
	flag.StringVar(&c.Addr, "address", c.Addr, "bind address (default 127.0.0.1; use 0.0.0.0 for all interfaces)")
	flag.StringVar(&c.Addr, "addr", c.Addr, "alias for --address (deprecated)")
	flag.IntVar(&c.Port, "port", c.Port, "HTTP port")
	flag.StringVar(&c.Dir, "dir", c.Dir, "deck directory (default: cwd)")
	flag.StringVar(&c.GitURL, "git", c.GitURL, "clone this git repository into a temp dir and serve a deck from it (instead of --dir)")
	flag.StringVar(&c.GitRef, "git-ref", c.GitRef, "branch or tag to clone with --git (default: remote's default branch)")
	flag.StringVar(&c.Archive, "archive", c.Archive, "unpack this .tar.gz (path, http(s) URL, or - for stdin) into a temp dir and serve a deck from it")
	flag.StringVar(&c.DeckPath, "deck-path", c.DeckPath, "deck directory inside the --git repository or --archive (default: the only deck, or ask)")
	flag.StringVar(&c.DeckPath, "git-path", c.DeckPath, "alias for --deck-path")
	flag.BoolVar(&c.Version, "version", false, "print version and exit")
	flag.BoolVar(&c.NoAdmin, "no-admin", c.NoAdmin, "disable passcode auth (allow all edits)")
	flag.StringVar(&c.Bwrap, "bwrap", c.Bwrap, "EXPERIMENTAL, not a security boundary: run terminal commands in bubblewrap: off, isolate (no network) or net (allow network) (needs Linux, bwrap)")
	// Repeated flags add up; each value is a path, and the combined list is
	// comma-separated (the env var keeps the comma-separated form).
	flag.Func("bwrap-ro", "extra host path mounted read-only into the sandbox (with --bwrap); repeat or comma-separate for several", func(s string) error {
		if c.BwrapRO != "" {
			c.BwrapRO += ","
		}
		c.BwrapRO += s
		return nil
	})
	flag.Func("set-header", "Name=Value request header set on every request, in place of the proxy a deck expects (local use); repeat or comma-separate for several", func(s string) error {
		if c.SetHeaders != "" {
			c.SetHeaders += ","
		}
		c.SetHeaders += s
		return nil
	})
	flag.Func("var", "name=value deck value for {{deck.name}} and for slides shown only when it matches; wins over the deck's own; repeat or comma-separate for several", func(s string) error {
		if c.Vars != "" {
			c.Vars += ","
		}
		c.Vars += s
		return nil
	})
	flag.Func("bwrap-rw", "extra host path mounted read-write into the sandbox (with --bwrap); repeat or comma-separate for several", func(s string) error {
		if c.BwrapRW != "" {
			c.BwrapRW += ","
		}
		c.BwrapRW += s
		return nil
	})
	flag.StringVar(&c.RhttpAddr, "rhttp-addr", c.RhttpAddr, "reverse-http proxy host:port (enables the tunnel when non-empty)")
	flag.StringVar(&c.RhttpSNI, "rhttp-sni", c.RhttpSNI, "TLS SNI for the reverse-http proxy (defaults to host of --rhttp-addr)")
	flag.StringVar(&c.RhttpCert, "rhttp-cert", c.RhttpCert, "PEM client cert for reverse-http mTLS")
	flag.StringVar(&c.RhttpKey, "rhttp-key", c.RhttpKey, "PEM client key for reverse-http mTLS")
	flag.StringVar(&c.RhttpCA, "rhttp-ca", c.RhttpCA, "PEM CA bundle used to verify the reverse-http proxy (optional; empty = system root CAs)")
	flag.IntVar(&c.RhttpConns, "rhttp-conns", c.RhttpConns, "number of parallel reverse-http connection slots")
	flag.IntVar(&c.RhttpMaxStreams, "rhttp-max-streams", c.RhttpMaxStreams, "max concurrent streams per reverse-http tunnel (0 = library default, 100)")
	flag.Parse() //revive:disable-line:deep-exit // Get is called once, first thing in run
	return c
}

func envBool(key string, def bool) bool {
	if v, ok := environment.Lookup(key); ok {
		switch strings.ToLower(v) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off", "":
			return false
		}
	}
	return def
}

func envStr(key, def string) string {
	if v, ok := environment.Lookup(key); ok {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v, ok := environment.Lookup(key); ok {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
