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
	c := Config{
		Addr:    envStr("SLIDES_ADDR", ""),
		Port:    envInt("SLIDES_PORT", 8080),
		Dir:     envStr("SLIDES_DIR", ""),
		NoAdmin: envBool("SLIDES_NO_ADMIN", false),
	}
	flag.StringVar(&c.Addr, "addr", c.Addr, "bind address (empty = all interfaces)")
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
