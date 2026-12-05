IMAGE   ?= gopherence-sandbox
# Release image (root Dockerfile), published to GHCR by .github/workflows/docker.yml.
GHCR_IMAGE ?= ghcr.io/oktalz/gopherence
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT_DATE = $(shell git log -1 --format=%cI 2>/dev/null)
ENGINE     ?= $(shell command -v docker >/dev/null 2>&1 && echo docker || echo podman)
PORT    ?= 8080
# Deck served by the sandbox; lives in the meetup/ subfolder by default.
DECK    ?= ./meetup

# Match the image user to the host user; rootless Podman's --userns=keep-id then
# maps host UID -> same UID in the container, so bind-mounted decks stay writable.
UID     ?= $(shell id -u)
GID     ?= $(shell id -g)
USERNS  := --userns=keep-id

# Pass a host deck dir with `make sandbox DECK=./my-deck`. ":Z" relabels the
# mount for SELinux (needed on Fedora/RHEL; harmless elsewhere).
DECK_MOUNT := $(if $(DECK),-v $(abspath $(DECK)):/deck:Z,)

# Env that `podman compose` reads from compose.yaml (UID/GID for keep-id, DECK).
# Use `env` so it sets the child's environment without assigning to UID, which
# is a read-only variable in most shells.
# Pin the project name so container names are deterministic across runs and
# `down`/`restart` always target the same stack (otherwise the name floats with
# the directory, leaving orphans like "impress_slides_1" that block recreation).
COMPOSE_ENV := env UID=$(UID) GID=$(GID) DECK=$(DECK) COMPOSE_PROJECT_NAME=gopherence

.PHONY: help sandbox build run sh stop clean up down restart logs purge \
        image image-push release-check release-snapshot

## help: list available targets
help:
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/## /  make /'

## sandbox: build the image and run it (one command for the demo)
sandbox: build run

## build: build the sandbox image (baked for the current host user)
build:
	podman build -f .local/Dockerfile --build-arg UID=$(UID) --build-arg GID=$(GID) -t $(IMAGE) .

## run: run the sandbox rootless, serving on http://localhost:$(PORT)/editor
run:
	podman run --rm -p $(PORT):8080 $(USERNS) $(DECK_MOUNT) --name $(IMAGE) $(IMAGE)

## sh: open a shell in the sandbox (go, tsc, node all available)
sh:
	podman run --rm -it -p $(PORT):8080 $(USERNS) $(DECK_MOUNT) $(IMAGE) bash

## stop: stop a running sandbox container
stop:
	-podman stop $(IMAGE)

## clean: remove the image
clean:
	-podman rmi $(IMAGE)

# --- podman compose ---------------------------------------------------------

## up: build + start via podman compose (foreground; Ctrl-C to stop)
up:
	$(COMPOSE_ENV) podman compose up --build

## down: stop and remove the compose stack
down:
	$(COMPOSE_ENV) podman compose down

## restart: fully clean (stop + remove container/image + prune build cache) then rebuild
# podman-compose 1.0.6 leaves partial stacks behind and a disk-full build can
# corrupt the overlay store, so we tear this project all the way down before
# rebuilding. The leading "-" lets each step no-op when there's nothing to clean.
# --force-recreate replaces the existing container instead of erroring on the
# fixed compose name (old compose providers don't recreate on `up`).
# Scope is this project only (we don't touch other images) so the base
# toolchain layers stay cached and rebuilds don't re-download the world. For a
# nuclear wipe of all podman storage, run `make purge`.
restart:
	-$(COMPOSE_ENV) podman compose down
	-podman stop $(IMAGE) gopherence_gopherence_1
	-podman rm -f $(IMAGE) gopherence_gopherence_1
	-podman image rm -f $(IMAGE)
	-podman builder prune -f
	$(COMPOSE_ENV) podman compose up --build -d --force-recreate

## purge: nuke ALL podman storage (images, containers, volumes, build cache)
# Use this when the overlay store is corrupted ("no such file or directory" on a
# storage layer) — it resets podman to a clean slate. Your deck on the host is
# untouched (it's a bind mount, not a volume).
purge:
	podman system reset -f

## logs: follow logs of the compose stack
logs:
	$(COMPOSE_ENV) podman compose logs -f

# --- release: GHCR image + GoReleaser ----------------------------------------

## image: build the release image (GHCR_IMAGE:VERSION) for this machine
image:
	$(ENGINE) build --build-arg VERSION=$(VERSION) --build-arg COMMIT_DATE=$(COMMIT_DATE) \
		-t $(GHCR_IMAGE):$(VERSION) -t $(GHCR_IMAGE):latest .

## image-push: build + push the release image (docker login ghcr.io first)
image-push: image
	$(ENGINE) push $(GHCR_IMAGE):$(VERSION)
	$(ENGINE) push $(GHCR_IMAGE):latest

## release-check: validate .goreleaser.yaml
release-check:
	go run github.com/goreleaser/goreleaser/v2@latest check

## release-snapshot: build all release archives locally into dist/ (no publish)
release-snapshot:
	go run github.com/goreleaser/goreleaser/v2@latest release --snapshot --clean
