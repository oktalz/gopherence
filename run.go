package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/oktalz/gopherence/config"
	"github.com/oktalz/gopherence/environment"
	"github.com/oktalz/gopherence/server"
	"github.com/oktalz/gopherence/source"
	"github.com/oktalz/gopherence/version"
)

// run starts the server and returns the process exit code.
func run() int {
	environment.Load()
	cfg := config.Get()
	if cfg.Version {
		fmt.Println("gopherence", version.Version)
		if version.CommitDate != "" {
			fmt.Println("commit-date", version.CommitDate)
		}
		return 0
	}

	cleanup := func() {}
	if cfg.GitURL != "" || cfg.Archive != "" {
		src, err := fetchSource(cfg)
		if err != nil {
			log.Println(err)
			return 1
		}
		cfg.Dir = src.Dir
		cleanup = src.Cleanup
		log.Print("gopherence: serving a temporary copy — edits are NOT saved back to the source and are deleted on exit (export a raw .tar.gz to keep them)")
	}

	err := server.Start(cfg)
	cleanup()
	if err != nil {
		log.Println(err)
		return 1
	}
	return 0
}

// fetchSource clones the configured repository or unpacks the archive into
// a temp dir. Ctrl+C during the fetch aborts it; the signal hook is released
// before server.Start installs its own.
func fetchSource(cfg config.Config) (*source.Source, error) {
	set := 0
	for _, v := range []string{cfg.Dir, cfg.GitURL, cfg.Archive} {
		if v != "" {
			set++
		}
	}
	if set > 1 {
		return nil, errors.New("--dir, --git and --archive are mutually exclusive")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if cfg.Archive != "" {
		return source.Archive(ctx, source.ArchiveOptions{Ref: cfg.Archive, Path: cfg.DeckPath})
	}
	return source.Git(ctx, source.GitOptions{URL: cfg.GitURL, Ref: cfg.GitRef, Path: cfg.DeckPath})
}
