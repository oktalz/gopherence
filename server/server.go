package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	_ "net/http/pprof" // exposed on a separate listener when GOPHERENCE_PPROF_ADDR (legacy SLIDES_PPROF_ADDR) is set; default off.
	"os"
	"os/signal"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/oktalz/gopherence/config"
	"github.com/oktalz/gopherence/environment"
	"github.com/oktalz/gopherence/handlers"
	"github.com/oktalz/gopherence/model"
	"github.com/oktalz/gopherence/store"
	"golang.org/x/crypto/bcrypt"
)

// ensurePasscode generates a random passcode at first launch and writes
// the bcrypt hash to disk so the deck is never reachable without auth.
//
// The plaintext is logged once — bcrypt is one-way, so this is the only
// chance the operator has to capture it. If it's lost, the recovery is
// to delete `.passcode.json` from the deck dir and restart.
//
// No-op when a passcode is already configured, or when --no-admin is on
// (the caller checks that before calling here).
func ensurePasscode(st *store.Store) error {
	if _, set, err := st.ReadPasscode(); err != nil {
		return err
	} else if set {
		return nil
	}

	username := defaultUsername()
	passcode, err := generatePasscode(16)
	if err != nil {
		return fmt.Errorf("generate passcode: %w", err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(passcode), 12)
	if err != nil {
		return fmt.Errorf("hash passcode: %w", err)
	}
	if err := st.WritePasscode(store.Passcode{Username: username, Hash: string(hash)}); err != nil {
		return fmt.Errorf("write passcode: %w", err)
	}

	// One-time stdout log so the operator can copy the passcode.
	log.Print("")
	log.Print("gopherence: generated initial passcode for this deck.")
	log.Printf("gopherence:   username: %s", username)
	log.Printf("gopherence:   passcode: %s", passcode)
	log.Print("gopherence: this is shown ONCE. To rotate, delete .passcode.json and restart.")
	log.Print("")
	return nil
}

// defaultUsername returns the OS user name (preferred), falling back to
// "admin" when the user can't be resolved (cross-compiled binaries on a
// stripped-down image, broken /etc/passwd, etc.). The username is
// audit-only — the bcrypt comparison is the authoritative gate — so a
// less-than-perfect default here doesn't weaken anything.
func defaultUsername() string {
	if u, err := user.Current(); err == nil {
		name := strings.TrimSpace(u.Username)
		// Strip Windows `DOMAIN\user` prefix.
		if i := strings.LastIndexAny(name, `\/`); i >= 0 {
			name = name[i+1:]
		}
		if name != "" {
			return name
		}
	}
	return "admin"
}

// generatePasscode returns a URL-safe random string of approximately the
// requested length. We use base64 (RawURLEncoding) over hex because the
// resulting string is shorter and includes mixed case, giving more
// entropy per character — the operator will be typing this once, so
// shorter is friendlier.
func generatePasscode(byteLen int) (string, error) {
	b := make([]byte, byteLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// isLoopback reports whether addr is empty (which would historically have
// meant "all interfaces") or resolves to a loopback IP. Used at startup to
// decide whether to print the "exposed beyond localhost" warning.
func isLoopback(addr string) bool {
	if addr == "" {
		return false
	}
	if addr == "localhost" {
		return true
	}
	if ip := net.ParseIP(addr); ip != nil {
		return ip.IsLoopback()
	}
	ips, err := net.LookupIP(addr)
	if err != nil {
		return false
	}
	for _, ip := range ips {
		if !ip.IsLoopback() {
			return false
		}
	}
	return len(ips) > 0
}

//revive:disable-next-line:function-length
func Start(cfg config.Config) error {
	if err := handlers.CheckBwrap(cfg.Bwrap, cfg.BwrapRO, cfg.BwrapRW); err != nil {
		return err
	}
	dir := cfg.Dir
	if dir == "" {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return fmt.Errorf("getwd: %w", err)
		}
	}

	st, err := store.Open(dir)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}

	if !cfg.NoAdmin {
		if err := ensurePasscode(st); err != nil {
			return fmt.Errorf("bootstrap passcode: %w", err)
		}
	}

	mux := http.NewServeMux()
	// Loopback address the PDF exporter points its headless browser at. Built
	// from the configured port (not cfg.Addr, which may be 0.0.0.0 or a public
	// interface) so export works regardless of the bind address.
	localAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(cfg.Port))
	shutdown := handlers.Register(mux, st, handlers.Options{
		NoAdmin:   cfg.NoAdmin,
		LocalAddr: localAddr,
		Bwrap:     cfg.Bwrap,
		BwrapRO:   cfg.BwrapRO,
		BwrapRW:   cfg.BwrapRW,
		// Comma-separated request headers slides may use via {{header.<Name>}}.
		ExposedHeaders: strings.Split(environment.Getenv("EXPOSED_HEADERS"), ","),
		// Header an authenticating proxy sets to the user (with --no-admin).
		UserHeader: environment.Getenv("USER_HEADER"),
	})
	// Gzip is outermost so it wraps the ResponseWriter before SecurityHeaders and
	// the mux write through it. It compresses dynamic responses; static files and
	// the JS/CSS bundles carry their own (cached / precomputed) gzip.
	rootHandler := handlers.Gzip(handlers.SecurityHeaders(mux))
	if cfg.Vars != "" {
		vars := map[string]string{}
		for _, p := range strings.Split(cfg.Vars, ",") {
			name, value, ok := strings.Cut(p, "=")
			if name = strings.TrimSpace(name); !ok || name == "" {
				return fmt.Errorf("--var %q: want name=value", p)
			}
			vars[name] = strings.TrimSpace(value)
		}
		model.SetStartVars(vars)
		log.Printf("gopherence: --var %s", cfg.Vars)
	}
	if cfg.SetHeaders != "" {
		h, err := setHeaders(cfg.SetHeaders, rootHandler)
		if err != nil {
			return err
		}
		rootHandler = h
		log.Printf("gopherence: --set-header %s: every request carries these headers, so every caller is the same user", cfg.SetHeaders)
	}

	// Optional pprof listener; set GOPHERENCE_PPROF_ADDR to enable.
	if pprofAddr := environment.Getenv("PPROF_ADDR"); pprofAddr != "" {
		go func() {
			log.Printf("gopherence: pprof listening on http://%s/debug/pprof/", pprofAddr)
			if err := http.ListenAndServe(pprofAddr, nil); err != nil {
				log.Printf("gopherence: pprof listener error: %v", err)
			}
		}()
	}

	rhttpOn, rhttpSNI, err := startReverseHTTP(cfg, rootHandler)
	if err != nil {
		return err
	}
	if rhttpOn {
		conns := cfg.RhttpConns
		if conns <= 0 {
			conns = 1
		}
		log.Printf("gopherence: reverse-http tunnel enabled, dialing %s (SNI=%q, conns=%d)", cfg.RhttpAddr, rhttpSNI, conns)
	}

	if cfg.NoAdmin {
		log.Print("gopherence: --no-admin set, passcode checks DISABLED — anyone with network access can edit, write files, and run commands")
	}
	if cfg.Bwrap == "net" || cfg.Bwrap == "isolate" {
		log.Print("gopherence: WARNING — --bwrap is experimental and not a security boundary; do not rely on it to run untrusted code")
	}
	if cfg.Bwrap == "net" {
		log.Print("gopherence: --bwrap=net set, all terminal commands run in a bubblewrap sandbox with network access — " +
			"the sandbox shares the host network, so slide code can reach 127.0.0.1 services (databases, dev servers, gopherence itself)")
	} else if cfg.Bwrap == "isolate" {
		log.Print("gopherence: --bwrap=isolate set, all terminal commands run in a bubblewrap sandbox with no external network")
	}
	if !isLoopback(cfg.Addr) {
		log.Printf("gopherence: WARNING — bound to %q which is reachable beyond localhost. "+
			"The terminal endpoint runs arbitrary shell on this host; only do this on a trusted network.", cfg.Addr)
	}
	log.Printf("gopherence: useTmp terminal runs are created under %s/slides-<ulid> "+
		"(per-run fresh dir, or named-context subdir under one shared root; exact path is logged when a run starts)", os.TempDir())
	addr := cfg.Addr + ":" + strconv.Itoa(cfg.Port)
	srv := &http.Server{
		Addr:    addr,
		Handler: rootHandler,

		// WriteTimeout left at 0 so SSE endpoints can hold responses open; their lifetime is via request context.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		// No request here carries big headers (auth is a bearer token, cookies
		// are two 32-hex gate markers), so cap header memory well below the
		// net/http 1 MB default — per-connection cost under a connection flood.
		MaxHeaderBytes: 64 << 10,
	}

	idle := make(chan struct{})
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		s := <-sig
		log.Printf("shutdown: received %v, starting graceful shutdown...", s)
		log.Print("shutdown: press Ctrl+C again to force immediate exit")

		go func() {
			<-sig
			log.Print("shutdown: received second interrupt, forcing exit")
			os.Exit(1) //revive:disable-line:deep-exit // the user asked to skip the graceful path
		}()

		// Close long-lived handlers (SSE) before server shutdown.
		shutdown()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if err := srv.Shutdown(ctx); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				log.Print("shutdown: timeout reached, forcing close of all connections")
			} else {
				log.Printf("shutdown: error: %v", err)
			}
			_ = srv.Close()
		} else {
			log.Print("shutdown: completed gracefully")
		}
		close(idle)
	}()

	log.Printf("gopherence serving %s on %s", dir, addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-idle
	return nil
}

// setHeaders stamps fixed request headers on every request. It stands in for
// the proxy a deck was made for (one that sends the user's name, say).
func setHeaders(pairs string, next http.Handler) (http.Handler, error) {
	set := map[string]string{}
	for _, p := range strings.Split(pairs, ",") {
		name, value, ok := strings.Cut(p, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			return nil, fmt.Errorf("--set-header %q: want Name=Value", p)
		}
		set[name] = strings.TrimSpace(value)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for name, value := range set {
			r.Header.Set(name, value)
		}
		next.ServeHTTP(w, r)
	}), nil
}
