<p align="center">
  <img src="logo/gopherence-wordmark-white.svg" alt="Gopherence" width="420">
</p>

Gopherence is a self-hosted slide app in a single Go binary. Point it at a deck
directory and you get an editor, a viewer, a presenter window and exports
(PDF, PNG, offline HTML) — all served from one process, with the UI embedded.

Slides are positioned elements on a fixed 1920×1080 canvas, closer to a
design tool than to markdown-to-slides. Besides text, images and shapes, a
slide can hold live code, a server-side terminal, charts, Mermaid diagrams,
KaTeX math and more.

## Install

Pick one:

- **Release binary**: download the archive for your OS from
  [Releases](https://github.com/oktalz/gopherence/releases/latest)
  (Linux, macOS and Windows; amd64 and arm64) and unpack `gopherence`.
- **Go** (1.27+):

  ```sh
  go install github.com/oktalz/gopherence@latest
  ```

- **Container**: `docker run --rm -p 8080:8080 -v "$PWD/my-deck:/deck" ghcr.io/oktalz/gopherence`
  (see [Container](#container)).
- **From source**: `go build -o gopherence .` in a clone of this repository.

PDF and PNG export need Chrome or Chromium on the machine (the container
image includes it).

## Quick start

```sh
gopherence --dir ./my-deck
```

An empty or missing directory becomes a new deck. On first start the server
prints a generated passcode **once**:

```
gopherence: generated initial passcode for this deck.
gopherence:   username: alice
gopherence:   passcode: 3q9X…
```

Open <http://127.0.0.1:8080/editor>, log in with it, and start building.

| Page | What it is |
| --- | --- |
| `/` | Viewer — what the audience sees |
| `/presenter` | Current + next slide, speaker notes, timer |
| `/editor` | The deck editor |
| `/admin` | Users, viewer access, live connections |
| `/print` | Every slide on its own page |

## Running a deck from git or an archive

Instead of a local directory, a deck can come from a git repository or a
`.tar.gz`. It is fetched into a temporary directory, served from there, and
deleted when the server stops.

```sh
# Clone (shallow) and serve
gopherence --git https://github.com/you/talks.git
gopherence --git git@github.com:you/talks.git --git-ref v1.2

# Unpack and serve — a local file, a URL, or stdin
gopherence --archive my-talk.tar.gz
gopherence --archive https://example.com/my-talk.tar.gz
curl -s https://example.com/my-talk.tar.gz | gopherence --archive -
```

A repository or archive may contain several decks (any directory with a
`deck.json`). If there is exactly one it is used automatically; otherwise pick
one with `--deck-path talks/go-2026`, or choose from a list when running in a
terminal.

Things to know:

- **Edits are not saved back.** Changes live in the temporary copy and are
  lost on exit. Use *Export → Raw deck (.tar.gz)* to keep them.
- **Credentials never come from the source.** Any committed passcode, user or
  token files are removed and a fresh passcode is generated.
- `--git` uses the `git` binary on `PATH` (and its credential helpers / SSH
  keys for private repos). `--git-ref` takes a branch or tag.
- Archives are treated as untrusted: paths escaping the archive are rejected,
  symlinks and other special files are skipped, and unpacking is capped at
  8 GiB / 200,000 entries.

## Examples

`examples/` holds ready-to-run decks:

- `examples/all`: a presentation about Gopherence that uses every element type.
- One deck per feature: `text`, `code`, `terminal`, `mermaid`, `math`,
  `charts`, `tables`, `shapes`, `media`, `links`, `animations`,
  `transitions` and `presenting`.

```sh
go run . --dir examples/all
```

## Deck layout

A deck is a plain directory, so it can be versioned with git:

```
my-deck/
├── deck.json          # title, canvas, theme, slide order
├── slides/<id>.json   # one file per slide
├── assets/            # images, video, code files, …
├── .history/          # recent versions of each slide (used for merges)
└── .passcode.json     # credentials — git-ignored, never exported
```

The server writes a `.gitignore` that excludes the credential files.

## Elements

`text` (markdown) · `image` · `gif` · `video` · `audio` · `tts` (speech) ·
`shape` (incl. connector lines) · `code` (file-backed, editable live) ·
`terminal` (runs on the server) · `take` (recorded terminal session) ·
`mermaid` · `math` (KaTeX) · `chart` · `table` · `container` · `qrcode` ·
`url` · `embed` · `iframe` ·
`input` (text field; what the viewer types becomes `{{session.<name>}}`)

Slides also support transitions, an animation timeline (on load, on click,
after/with previous, optionally looping until the first click), hidden, view-only and print-only slides, template slides, speaker notes and deck-wide
themes.

## Presenting

- **Keys** (rebindable): next → `→ ↓ Space PageDown`, previous → `← ↑ PageUp`,
  run terminal → `r`, overview → `m`, offline-ready mode → `o`.
- Viewers follow the presenter live. Who is watching shows up as presence
  avatars in the editor and on `/admin`.
- The presenter window shows the next slide, notes and an elapsed timer.
- **Offline-ready mode** (`o` in the viewer or presenter — rebindable in the
  editor's Keys panel — or open `/view?preload`): downloads every slide, its
  images and media, the last output of every terminal (kept up to date as
  runs finish), and the renderer libraries, so the talk keeps going if the
  connection drops. The
  viewer and presenter windows keep following each other, and the latest
  position is sent to the server when the connection returns. Off by default.
  Reloading the page while offline is not supported.

## Access control

- **Editors** log in with the deck passcode. More named editors can be added
  on `/admin`. To reset a lost passcode, delete `.passcode.json` and restart.
- **Viewers** are open by default. On `/admin` you can require a shared viewer
  passcode or per-viewer accounts, optionally with extra login fields (name,
  email, …) exportable as CSV.
- `--no-admin` turns off all passcode checks. Only use it on a trusted machine,
  or behind an authenticating proxy: set `GOPHERENCE_USER_HEADER` to the
  header the proxy fills with the user name (e.g. `X-Forwarded-User`). The
  proxy must set or remove that header on every request, and must be the only
  way to reach the server.

> [!WARNING]
> The `terminal` element runs shell commands **on the server**, as the user
> running Gopherence. Anyone who can log in as an editor can run commands on
> that host. The server binds to `127.0.0.1` by default; think twice before
> using `--address 0.0.0.0`.

## Exporting

Everything is under **Export** in the editor:

| Export | Output |
| --- | --- |
| PDF — whole deck / page range | Full-fidelity vector PDF |
| PDF — compressed | Same, images recompressed |
| PDF — smallest | One JPEG per page |
| PNG — current / all slides | `.png` or `.zip` of PNGs |
| HTML bundle | Self-contained offline viewer (`.zip`) |
| Raw deck | The deck directory as `.tar.gz` — run it again with `--archive` |

PDF and PNG export drive a headless Chrome/Chromium found on `PATH`, or the
one named by `GOPHERENCE_CHROME`.

## Configuration

Every flag has an environment variable `GOPHERENCE_<NAME>` (the older
`SLIDES_<NAME>` still works).

| Flag | Env | Default | |
| --- | --- | --- | --- |
| `--dir` | `DIR` | current dir | Deck directory |
| `--git` | `GIT_URL` | | Clone and serve a repository |
| `--git-ref` | `GIT_REF` | default branch | Branch or tag for `--git` |
| `--archive` | `ARCHIVE` | | Unpack and serve a `.tar.gz` (path, URL or `-`) |
| `--deck-path` | `DECK_PATH` | auto | Deck inside the repo/archive |
| `--address` | `ADDRESS` | `127.0.0.1` | Bind address |
| `--port` | `PORT` | `8080` | HTTP port |
| `--no-admin` | `NO_ADMIN` | `false` | Disable passcode checks |
| `--var` | `VARS` | | `name=value` deck value set at start, for `{{deck.name}}` and for slides shown only when it matches (`onlyIf`). Wins over the deck's own value. Repeat the flag, or comma-separate in the variable |
| `--set-header` | `SET_HEADERS` | | `Name=Value` request header set on every request. Runs a deck made for a proxy (one that sends the user name) on your own machine. Repeat the flag, or comma-separate in the variable |
| `--bwrap` | `BWRAP` | `off` | **Experimental.** Sandbox terminal commands in bubblewrap: `off`, `isolate` (no external network) or `net` (allow network — shares the host network, so slide code can reach 127.0.0.1 services and gopherence itself). Checked at startup: refuses to run on Windows or without a working bwrap (Linux only) |
| `--bwrap-ro` | `BWRAP_RO` | | Comma-separated extra host paths mounted read-only into the sandbox (e.g. a Go GOROOT or module cache) |
| `--bwrap-rw` | `BWRAP_RW` | | Comma-separated extra host paths mounted read-write into the sandbox (e.g. a persistent GOCACHE dir) |
| | `BWRAP_PASS_ENV` | none | Comma-separated extra env vars passed through to sandboxed terminal commands (with `--bwrap`) |
| `--version` | | | Print version and exit |
| | `CHROME` | auto | Chrome/Chromium for PDF/PNG export |
| | `EXPOSED_HEADERS` | none | Comma-separated request headers slides may show as `{{header.<Name>}}` (credential headers are never exposed) |
| | `PPROF_ADDR` | off | Serve Go pprof on this address |
| | `USER_HEADER` | off | With `--no-admin`: header an authenticating proxy sets to the user name |

`--dir`, `--git` and `--archive` are mutually exclusive.

A flag replaces the value of its environment variable, except `--bwrap-ro` and
`--bwrap-rw`: these can be repeated, and their paths are added to the ones in
`GOPHERENCE_BWRAP_RO` / `GOPHERENCE_BWRAP_RW`.

Settings can also live in env files, read at startup in this order, with
later files overriding earlier ones (and the process environment):
`./gopherence.env`, `./.env`, `~/.gopherence/gopherence.env`.

### Sandboxing terminal commands (experimental)

> **Experimental:** `--bwrap` limits accidents, but it is not a security
> boundary yet: it is new, has had little outside testing, and has the
> [known limitations](#known-sandbox-limitations) below. Don't rely on it to
> run code you don't trust. Flags and behaviour may change.

With `--bwrap=isolate` every external terminal command runs in a bubblewrap
sandbox confined to the run root, with no external network. `--bwrap=net`
additionally shares the host network — including 127.0.0.1, so slide code
can reach local services and gopherence itself.

Only programs in the system directories (`/usr`, `/bin`, `/sbin`, `/lib`,
`/lib64`), the run root and the `--bwrap-ro` / `--bwrap-rw` paths can run. A
tool installed anywhere else, such as Bun or Deno under your home directory or
a Python virtualenv, must be allowed with `--bwrap-ro`, including the files it
needs around it. These paths must not lie inside the deck or inside a
`--bwrap-rw` path: a slide could swap them for a link to another host path.

Go toolchains inside the sandbox need their caches mounted explicitly,
because the sandbox gets a fresh tmpfs as `$HOME`. Use a cache directory
only the sandbox writes to — never share your normal Go build cache
read-write with untrusted slide code: Go trusts what it finds in the
cache, so a slide could plant code that runs in your next host build.

```sh
export GOCACHE="$HOME/.cache/gopherence-go-build" GOMODCACHE="$HOME/go/pkg/mod"
export GOPHERENCE_BWRAP_PASS_ENV=GOCACHE,GOMODCACHE
mkdir -p "$GOCACHE" "$GOMODCACHE"
gopherence --bwrap=isolate \
  --bwrap-rw "$GOCACHE" \
  --bwrap-ro "$GOMODCACHE"
```

The module cache is mounted read-only and resolves already-downloaded
dependencies offline.

Go in `/usr/local/go` needs no mount of its own, because all of `/usr` is
mounted. If Go is installed elsewhere, for example by a version manager, mount
its GOROOT and put its `bin` directory first in `PATH`, so that `go` is not
found through a link outside the sandbox:

```sh
export PATH="$(go env GOROOT)/bin:$PATH"
gopherence --bwrap=isolate \
  --bwrap-rw "$GOCACHE" \
  --bwrap-ro "$GOMODCACHE" \
  --bwrap-ro "$(go env GOROOT)"
```

If `go` then reports that it cannot find GOROOT, export `GOROOT` and add it to
`GOPHERENCE_BWRAP_PASS_ENV`.

Scripts with a `#!` shebang resolve their interpreter inside the sandbox,
so an interpreter installed by a version manager (nvm, pyenv) is not found
through `#!/usr/bin/env node`. Call the interpreter explicitly
(`node script.js`), or mount it with `--bwrap-ro`.

#### Known sandbox limitations

- **No resource limits:** the sandbox does not limit CPU, memory or disk use.
- **No process substitution:** commands such as `cat <(echo hi)` fail, because
  each command gets its own `/tmp`. Use a pipe instead: `echo hi | cat`.
- **Not in the release Docker image:** the image does not include `bwrap`, so
  Gopherence refuses to start there with `--bwrap=isolate` or `--bwrap=net`.

### Reverse-HTTP tunnel

To expose a server that sits behind NAT, Gopherence can dial out to a
[reverse-http](https://github.com/oktalz/reverse-http) proxy over mTLS and
serve the same app through it, alongside the local listener:

```sh
gopherence --dir ./my-deck \
  --rhttp-addr proxy.example.com:443 \
  --rhttp-cert client.pem --rhttp-key client-key.pem \
  --rhttp-conns 16
```

See `gopherence --help` for `--rhttp-sni`, `--rhttp-ca` and
`--rhttp-max-streams`.

## Container

The release image is published to GHCR (`.github/workflows/docker.yml`:
`:edge` from dev, `:X.Y.Z` / `:X.Y` / `:latest` from `v*` tags). It carries
the binary, Chromium for PDF/PNG export and git:

```sh
docker run --rm -p 8080:8080 -v "$PWD/my-deck:/deck" ghcr.io/oktalz/gopherence
docker run --rm -p 8080:8080 ghcr.io/oktalz/gopherence --git https://github.com/you/deck
task image                     # build it locally from the root Dockerfile
```

Binaries for Linux, macOS and Windows (amd64/arm64) are built by GoReleaser
when a `v*` tag is pushed (`.github/workflows/release.yml`); `task
release-snapshot` does a local dry run into `dist/`.

`.local/Dockerfile` builds a sandbox image (Go, Node/TypeScript, Bun and the
binary) for rootless Podman, so terminal elements have toolchains to run:

```sh
task sandbox                   # build + run, serving ./meetup
task sandbox DECK=./my-deck    # serve another deck
task up                        # same via podman compose
task --list                    # all targets
```

Then open <http://localhost:8080/editor>.

## Development

Tasks are in `taskfile.yml` and run with [Task](https://taskfile.dev/)
(`go install github.com/go-task/task/v3/cmd/task@latest`). The Go tools they
use are pinned there and installed on first use:

```sh
task ci            # tidy, format, lint, test
task test
task lint
task legal         # govulncheck + dependency licenses
task tools-check   # pinned tools with a newer version
```

The UI is plain HTML/CSS/JS in `ui/`, embedded into the binary. A rebuild
picks up changes. Third-party libraries (Mermaid, KaTeX, Prism, xterm.js, …)
are vendored under `ui/static/`, so the app works offline.

## License

MIT, see [LICENSE](LICENSE). The binary embeds third-party JavaScript
libraries and fonts under their own licenses (MIT, BSD-3-Clause, ISC and the
SIL Open Font License); see [THIRD_PARTY_NOTICES](THIRD_PARTY_NOTICES).
