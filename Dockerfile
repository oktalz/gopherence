# Sandbox image for the `gopherence` project.
#
# Contains, in one image:
#   * the Go toolchain (golang)
#   * Node.js + TypeScript (tsc)
#   * Bun (alternative JS/TS runtime)
#   * the `gopherence` binary, compiled from this repo
#
# It is deliberately NOT a minimal runtime image: the toolchains are kept so the
# container can be used as an interactive sandbox (build, hack, recompile).
#
# Built for rootless Podman. Match the image user to your host user and use
# `--userns=keep-id` so the bind-mounted deck stays writable:
#
#   podman build --build-arg UID=$(id -u) --build-arg GID=$(id -g) -t gopherence-sandbox .
#   podman run --rm -p 8080:8080 --userns=keep-id \
#     -v "$PWD/my-deck:/deck:Z" gopherence-sandbox
#   # then open http://localhost:8080/editor
#
# (The Makefile and compose.yaml do this for you.)

# ---------------------------------------------------------------------------
# Stage 1: build the binary against a pinned Go version.
# ---------------------------------------------------------------------------
FROM golang:1.27-bookworm AS build

WORKDIR /src

# Cache module downloads on their own layer.
COPY go.mod go.sum ./
RUN go mod download

# Build the static binary. CGO is off so it runs on a bare image too.
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/gopherence .

# ---------------------------------------------------------------------------
# Stage 2: the sandbox image — Go toolchain + Node/TypeScript + Bun
#          + the binary.
# ---------------------------------------------------------------------------
FROM golang:1.27-bookworm

# Node.js (LTS) + TypeScript, installed globally.
ENV NODE_MAJOR=26
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates curl gnupg unzip chromium; \
    mkdir -p /etc/apt/keyrings; \
    curl -fsSL https://deb.nodesource.com/gpgkey/nodesource-repo.gpg.key \
      | gpg --dearmor -o /etc/apt/keyrings/nodesource.gpg; \
    echo "deb [signed-by=/etc/apt/keyrings/nodesource.gpg] https://deb.nodesource.com/node_${NODE_MAJOR}.x nodistro main" \
      > /etc/apt/sources.list.d/nodesource.list; \
    apt-get update; \
    apt-get install -y --no-install-recommends nodejs; \
    npm install -g typescript; \
    rm -rf /var/lib/apt/lists/*; \
    node --version; npm --version; tsc --version; go version

# Bun — alternative JS/TS runtime. Installed system-wide under /usr/local so
# it's on PATH for every user (the installer defaults to $HOME, so we point it
# at /usr/local explicitly).
ENV BUN_INSTALL=/usr/local
RUN set -eux; \
    curl -fsSL https://bun.sh/install | bash; \
    bun --version

# Non-root user. UID/GID are build args so the image user matches your host
# user; combined with `podman run --userns=keep-id` this keeps bind-mounted
# decks writable:  podman build --build-arg UID=$(id -u) --build-arg GID=$(id -g) ...
ARG UID=1000
ARG GID=1000
RUN groupadd -g "${GID}" gopherence \
    && useradd -m -u "${UID}" -g "${GID}" -s /bin/bash gopherence

# Project sources (handy for recompiling inside the sandbox) and the binary.
WORKDIR /app
COPY --chown=${UID}:${GID} . .
COPY --from=build /out/gopherence /usr/local/bin/gopherence

# Default deck the server serves. Override by mounting a volume at /deck.
RUN cp -a /app/examples /deck \
    && chown -R "${UID}:${GID}" /deck \
    # Make Go's caches writable so `go build` works as the non-root user.
    && mkdir -p /home/gopherence/go /home/gopherence/.cache \
    && chown -R "${UID}:${GID}" /go /home/gopherence

# Listen on all interfaces inside the container so the published port works.
ENV GOPHERENCE_ADDRESS=0.0.0.0 \
    GOPHERENCE_PORT=8080 \
    HOME=/home/gopherence \
    GOCACHE=/home/gopherence/.cache/go-build
EXPOSE 8080

# Drop privileges: the server (and any in-sandbox tooling) runs rootless.
USER gopherence

CMD ["gopherence", "--dir", "/deck"]
