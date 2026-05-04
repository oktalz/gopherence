package main

import (
	"fmt"
	"log"
	"os"

	"github.com/oktalz/slides/config"
	"github.com/oktalz/slides/environment"
	"github.com/oktalz/slides/server"
	"github.com/oktalz/slides/version"
)

func run() {
	environment.Load()
	cfg := config.Get()
	if cfg.Version {
		fmt.Println("slides", version.Version)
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
