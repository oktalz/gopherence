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
	"os"
	"os/signal"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/oktalz/slides/config"
	"github.com/oktalz/slides/handlers"
	"github.com/oktalz/slides/store"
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

	// Log so the operator can copy it. Visible only on the server's own
	// stdout/log destination — never returned to a client. Bracket with
	// blank lines to make it stand out in noisy startup output.
	log.Printf("")
	log.Printf("slides: generated initial passcode for this deck.")
	log.Printf("slides:   username: %s", username)
	log.Printf("slides:   passcode: %s", passcode)
	log.Printf("slides: this is shown ONCE. To rotate, delete .passcode.json and restart.")
	log.Printf("")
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
		// On Windows, user.Username may come back as `DOMAIN\user`; keep
		// only the last segment so the value is friendly to type.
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

func Start(cfg config.Config) error {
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
	shutdown := handlers.Register(mux, st, handlers.Options{NoAdmin: cfg.NoAdmin})
	rootHandler := handlers.SecurityHeaders(mux)

	rhttpOn, rhttpSNI, err := startReverseHTTP(cfg, rootHandler)
	if err != nil {
		return err
	}
	if rhttpOn {
		conns := cfg.RhttpConns
		if conns <= 0 {
			conns = 1
		}
		log.Printf("slides: reverse-http tunnel enabled, dialing %s (SNI=%q, conns=%d)", cfg.RhttpAddr, rhttpSNI, conns)
	}

	if cfg.NoAdmin {
		log.Printf("slides: --no-admin set, passcode checks DISABLED — anyone with network access can edit, write files, and run commands")
	}
	if !isLoopback(cfg.Addr) {
		log.Printf("slides: WARNING — bound to %q which is reachable beyond localhost. The terminal endpoint runs arbitrary shell on this host; only do this on a trusted network.", cfg.Addr)
	}
	addr := cfg.Addr + ":" + strconv.Itoa(cfg.Port)
	srv := &http.Server{
		Addr:    addr,
		Handler: rootHandler,

		// ReadHeaderTimeout closes slowloris-style header floods quickly.
		// ReadTimeout caps total request *body* read time — but not too
		// aggressively, since asset uploads (up to 64 MB) can legitimately
		// take a while on a slow LAN.
		// IdleTimeout reaps keep-alive connections sitting idle.
		// WriteTimeout is intentionally left at 0: SSE endpoints
		// (/api/terminal/events, /api/slide/events, /api/deck/events,
		// /api/presence/events, and the streaming /api/terminal/run) need
		// to hold the response open indefinitely. Per-handler request
		// context cancellation handles their lifetime instead.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}

	idle := make(chan struct{})
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		s := <-sig
		log.Printf("shutdown: received %v, starting graceful shutdown...", s)
		log.Printf("shutdown: press Ctrl+C again to force immediate exit")

		go func() {
			<-sig
			log.Printf("shutdown: received second interrupt, forcing exit")
			os.Exit(1)
		}()

		// Close SSE and other long-lived handlers immediately.
		shutdown()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		if err := srv.Shutdown(ctx); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				log.Printf("shutdown: timeout reached, forcing close of all connections")
			} else {
				log.Printf("shutdown: error: %v", err)
			}
			_ = srv.Close()
		} else {
			log.Printf("shutdown: completed gracefully")
		}
		close(idle)
	}()

	log.Printf("slides serving %s on %s", dir, addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-idle
	return nil
}
