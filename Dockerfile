# syntax=docker/dockerfile:1
#
# Gopherence server image, published to ghcr.io by .github/workflows/docker.yml.
#
#   docker run --rm -p 8080:8080 -v "$PWD/my-deck:/deck" ghcr.io/oktalz/gopherence
#   # then open http://localhost:8080/editor
#
# Serve a deck from a git repository instead of a mounted directory:
#
#   docker run --rm -p 8080:8080 ghcr.io/oktalz/gopherence --git https://github.com/you/deck
#
# Build locally (any arch):  docker build -t gopherence .   (or `make image`)

# ---------------------------------------------------------------------------
# Build: Go cross-compiles natively for each target platform, so multi-arch
# builds don't run the compiler under emulation.
# ---------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS build

ARG TARGETOS
ARG TARGETARCH
# Stamped into the binary (`gopherence --version`); the workflow passes the
# tag / commit. .git is not in the build context, so Go can't read them itself.
ARG VERSION=dev
ARG COMMIT_DATE=

WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags="-s -w -X github.com/oktalz/gopherence/version.Version=${VERSION} -X github.com/oktalz/gopherence/version.CommitDate=${COMMIT_DATE}" \
      -o /out/gopherence .

# ---------------------------------------------------------------------------
# Runtime: Chromium drives PDF / PNG export; the fonts are the ones slides
# default to (Liberation, Noto Color Emoji); git serves decks with --git.
# ---------------------------------------------------------------------------
FROM debian:bookworm-slim

RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
      ca-certificates chromium fonts-liberation fonts-noto-color-emoji git; \
    rm -rf /var/lib/apt/lists/*

COPY --from=build /out/gopherence /usr/local/bin/gopherence
COPY LICENSE THIRD_PARTY_NOTICES /usr/share/doc/gopherence/

# Unprivileged user; the deck volume belongs to it. Running with a different
# UID (e.g. `--user $(id -u)` to match a bind mount) works too — the server
# only needs to write inside the deck directory.
RUN useradd --system --create-home --uid 10001 --user-group gopherence \
    && mkdir /deck && chown gopherence:gopherence /deck

# Listen on all interfaces so the published port works. Chrome runs with
# --no-sandbox in containers (detected automatically).
ENV GOPHERENCE_ADDRESS=0.0.0.0 \
    GOPHERENCE_PORT=8080 \
    GOPHERENCE_CHROME=/usr/bin/chromium

USER gopherence
WORKDIR /deck
VOLUME /deck
EXPOSE 8080

LABEL org.opencontainers.image.title="Gopherence" \
      org.opencontainers.image.description="Slide editor, viewer and presenter in one Go binary" \
      org.opencontainers.image.licenses="MIT"

# Arguments replace the default `--dir /deck`, e.g. `--git <url>`.
ENTRYPOINT ["gopherence"]
CMD ["--dir", "/deck"]
