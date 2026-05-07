package config

import (
	"flag"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	Addr    string
	Port    int
	Dir     string
	Version bool
	NoAdmin bool
}

func Get() Config {
	// Default bind is loopback only — the slides server runs arbitrary shell
	// (terminal endpoint), so listening on every interface by default would
	// turn any LAN visitor into a remote-code-execution client. Opt in to
	// non-loopback exposure with --address=0.0.0.0 (or any other interface).
	// SLIDES_ADDRESS is the new env var; SLIDES_ADDR is kept for back-compat.
	defaultAddr := envStr("SLIDES_ADDRESS", envStr("SLIDES_ADDR", "127.0.0.1"))
	c := Config{
		Addr:    defaultAddr,
		Port:    envInt("SLIDES_PORT", 8080),
		Dir:     envStr("SLIDES_DIR", ""),
		NoAdmin: envBool("SLIDES_NO_ADMIN", false),
	}
	flag.StringVar(&c.Addr, "address", c.Addr, "bind address (default 127.0.0.1; use 0.0.0.0 for all interfaces)")
	flag.StringVar(&c.Addr, "addr", c.Addr, "alias for --address (deprecated)")
	flag.IntVar(&c.Port, "port", c.Port, "HTTP port")
	flag.StringVar(&c.Dir, "dir", c.Dir, "deck directory (default: cwd)")
	flag.BoolVar(&c.Version, "version", false, "print version and exit")
	flag.BoolVar(&c.NoAdmin, "no-admin", c.NoAdmin, "disable passcode auth (allow all edits)")
	flag.Parse()
	return c
}

func envBool(key string, def bool) bool {
	if v, ok := os.LookupEnv(key); ok {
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
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v, ok := os.LookupEnv(key); ok {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
