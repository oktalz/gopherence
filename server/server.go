package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/oktalz/slides/config"
	"github.com/oktalz/slides/handlers"
	"github.com/oktalz/slides/store"
)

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

	mux := http.NewServeMux()
	shutdown := handlers.Register(mux, st, handlers.Options{NoAdmin: cfg.NoAdmin})

	if cfg.NoAdmin {
		log.Printf("slides: --no-admin set, passcode checks DISABLED — anyone with network access can edit, write files, and run commands")
	}
	addr := cfg.Addr + ":" + strconv.Itoa(cfg.Port)
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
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
