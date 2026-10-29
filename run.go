package main

import (
	"fmt"
	"log"
	"os"

	"github.com/oktalz/gopherence/config"
	"github.com/oktalz/gopherence/environment"
	"github.com/oktalz/gopherence/server"
	"github.com/oktalz/gopherence/version"
)

func run() {
	environment.Load()
	cfg := config.Get()
	if cfg.Version {
		fmt.Println("gopherence", version.Version)
		if version.CommitDate != "" {
			fmt.Println("commit-date", version.CommitDate)
		}
		return
	}
	if err := server.Start(cfg); err != nil {
		log.Println(err)
		os.Exit(1)
	}
}
