package handlers

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oktalz/gopherence/model"
	"github.com/oktalz/gopherence/render"
	"github.com/oktalz/gopherence/store"
	"github.com/oktalz/gopherence/ui"
	"golang.org/x/crypto/bcrypt"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

// Options tweaks Register's behavior at startup.
type Options struct {
	// NoAdmin disables the passcode gate entirely. Every protected endpoint is
	// served as if the caller were authenticated. Intended for local trusted
	// use only; the server logs a loud warning when this is on.
	NoAdmin bool

	// LocalAddr is the loopback host:port the PDF exporter points its headless
	// browser at (e.g. "127.0.0.1:8080"). Empty disables nothing — the handler
	// falls back to the request's own Host — but setting it makes export work
	// correctly when the deck is also served through a reverse-http tunnel.
	LocalAddr string

	// ExposedHeaders lists request headers whose values slides may show or
	// splice into admin runs via {{header.<Name>}} (see placeholders.go).
	// Credential headers are dropped even if listed.
	ExposedHeaders []string

	// UserHeader names the request header an authenticating proxy sets to
	// the signed-in user. Only with NoAdmin: the proxy is then the only gate,
	// and the username a browser offers (X-Slides-Username, ?username=) is
	// no longer accepted. The proxy must set or strip it on every request.
	UserHeader string

	// Bwrap selects the terminal sandbox mode (see sandbox_exec.go):
	// "off" (default), "isolate" (every external command runs in a
	// bubblewrap sandbox with no external network) or "net" (sandbox with
	// external network access). Requires bwrap on Linux; validated at
	// startup by CheckBwrap.
	Bwrap string

	// BwrapRO/BwrapRW are comma-separated extra host paths mounted into the
	// sandbox (see sandbox_exec.go): read-only and read-write respectively.
	BwrapRO string
	BwrapRW string
}

type deps struct {
	st *store.Store

	// shutdownCtx is cancelled when the server starts shutting down.
	// SSE handlers listen to this to exit immediately.
	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc

	// noAdmin mirrors Options.NoAdmin; checked by the auth middleware.
	noAdmin bool

	// bwrap mirrors Options.Bwrap: "off", "isolate" or "net". Gates the
	// sandbox exec middleware on the terminal runner (see sandbox_exec.go).
	bwrap string

	// bwrapRO/bwrapRW mirror Options.BwrapRO/BwrapRW: comma-separated extra
	// host paths mounted into the sandbox.
	bwrapRO string
	bwrapRW string

	// exposedHeaders is the canonicalised Options.ExposedHeaders allowlist.
	exposedHeaders []string

	// userHeader mirrors Options.UserHeader (only set with noAdmin).
	userHeader string

	// workspaces holds the per-identity unique-session workspaces, keyed by
	// workspaceKey (see workspaces.go). Live until the process exits.
	wsMu       sync.Mutex
	workspaces map[string]*workspace

	// snapshots holds the original file contents (keyed by absolute path) the
	// first time a splice modifies them, so /api/code/restore can put them back.
	// Lives in memory only — on server restart, originals are gone.
	snapMu    sync.Mutex
	snapshots map[string][]byte

	// takes caches terminal-recording poster frames (see take.go).
	takes takePosterCache

	// Auth: tokens issued by /api/passcode/verify. Held in memory for the hot
	// path, but mirrored to .auth-tokens.json (loadTokens on startup,
	// persistTokens on mint / janitor / shutdown) so a server restart no longer
	// logs every connected user out — the editor/viewer tab's sessionStorage
	// token is matched back to a restored session.
	authMu sync.RWMutex
	tokens map[string]authToken

	// Server-side cache of the last completed terminal run, keyed by
	// "<slideID>:<elID>". Replayed by GET /api/terminal/output and pushed to
	// every connected viewer through the SSE event bus below.
	runMu sync.RWMutex
	runs  map[string]TerminalRun

	// SSE subscribers for terminal-run events. Each entry is a goroutine that
	// owns its channel; broadcast() does a non-blocking send (drops on slow
	// consumers rather than stalling the writer). Channels carry complete
	// pre-serialized SSE frames (see sseFrame) so each event is marshalled
	// once, not once per subscriber.
	subMu       sync.Mutex
	subscribers map[chan []byte]struct{}

	// SSE subscribers for slide-navigation events. An admin moving to a new
	// slide in the viewer pushes a SlideEvent that every connected viewer
	// follows, so a presenter can drive every audience tab from one place.
	slideSubMu    sync.Mutex
	slideSubs     map[chan []byte]string // value: the subscriber's slideScope
	lastSlideEvMu sync.RWMutex
	lastSlideEv   map[string]*SlideEvent // last event per slideScope

	// SSE subscribers for deck-mutation events. Editors and viewers listen so
	// that any create/update/delete/reorder triggers a refresh in every other
	// open tab. The originating tab passes its X-Slides-Origin header through
	// in DeckEvent.Origin so it can suppress its own echo.
	deckSubMu sync.Mutex
	deckSubs  map[chan []byte]struct{}

	// Presence: which editor sessions are connected and what they're looking
	// at. presStates is keyed by sessionId (per-tab); presSubs are SSE
	// listeners that get every update. See presence.go.
	presMu     sync.Mutex
	presStates map[string]PresenceState

	presSubMu sync.Mutex
	presSubs  map[chan []byte]struct{}

	// Per-IP rate limiter for POST /api/passcode/verify. In-memory only.
	verifyRL *rateLimiter

	// Tmp dirs created by runTerminal in useTmp mode. Each entry is an absolute
	// path under os.TempDir(); Shutdown removes them all. Bounded only by the
	// number of runs in a session — fine for a local dev tool.
	//
	// tmpCurrent is the latest tmp dir per (slideID:elID). Code elements with
	// FromTerminalID set read from this — re-running a terminal points the
	// code element at the freshly created dir while leaving older dirs
	// inspectable on disk until shutdown.
	tmpMu      sync.Mutex
	tmpDirs    []string
	tmpCurrent map[string]string
	// tmpRoot is the /tmp/slides-<ID> dir that hosts every named "context"
	// terminal run. Allocated lazily on the first useTmp+context run;
	// subsequent runs reuse it. Empty until first use.
	//
	// tmpRootPersistent records whether the current tmpRoot is the deck's
	// persistent root (ID stored in deck.json, survives restarts) or an
	// ephemeral per-process one. Persistent roots are NOT cleaned on Shutdown
	// (that's the whole point of persisting them); ephemeral roots go through
	// the tmpDirs cleanup list.
	tmpRoot           string
	tmpRootPersistent bool

	// tmpRoots caches open os.Root handles for the dirs readTerminalFile /
	// readContextFile hit on every render and poll tick. See tmproots.go.
	tmpRoots tmpRootCache

	// SSE stream accounting for acquireSSESlot (see sselimit.go).
	sseMu    sync.Mutex
	sseTotal int
	ssePerIP map[string]int

	// pageGateOK tracks the set of valid `slides_page_ok` cookie values.
	// See pageGate / issuePageGate. In-memory only — a server restart wipes
	// every "page-load" credential, which is fine: the user re-logs in and
	// gets a fresh one. The set, not a session map, because the cookie is
	// only "this browser knows the passcode", not a session identifier.
	pageGateMu sync.RWMutex
	pageGateOK map[string]struct{}

	// viewerGateOK is the same idea as pageGateOK but for the public viewer
	// pages (/, /view, /print). Issued by /api/viewer/login (and as a side
	// effect of /api/passcode/verify, so an editor can read the deck too).
	viewerGateMu sync.RWMutex
	viewerGateOK map[string]struct{}

	// exportTokens are short-lived, loopback-only credentials minted by
	// /api/export/pdf so the headless browser it spawns can load
	// /print?for=pdf even when viewer-auth is on. Value is the expiry time.
	// In-memory only; GC'd lazily on use.
	exportMu     sync.Mutex
	exportTokens map[string]time.Time

	// pdfSem bounds concurrent PDF renders — each one forks a browser, so an
	// impatient double-click shouldn't fork-bomb the host. Buffered cap is the
	// max in-flight; a full channel returns 503 busy.
	pdfSem chan struct{}

	// localAddr is the loopback host:port the headless browser uses to reach
	// this server for PDF export. Set from the configured listen port at
	// Register time so it's correct even behind a reverse-http tunnel.
	localAddr string
}

type authToken struct {
	username string
	expires  time.Time
	// csrf is a per-session double-submit token. It's set as the non-HttpOnly
	// `slides_csrf` cookie at issue time and must be echoed back in the
	// `X-CSRF-Token` header on every state-changing request. SameSite=Strict
	// already blocks most cross-origin POSTs from carrying our session cookie;
	// the CSRF token is the second line of defence (e.g. against a same-site
	// embedded subdomain or a misconfigured proxy that strips SameSite).
	csrf string
	// role gates which endpoints the session can reach.
	//   - roleEditor: full access (created by /api/passcode/verify)
	//   - roleViewer: read-only — viewer pages, public GET APIs (created by
	//     /api/viewer/login)
	// Mutating endpoints reject roleViewer; viewerGate accepts both.
	role string

	// fields captures the extra inputs (phone, ID, etc.) the viewer
	// submitted at login. Plumbed through presence so /admin sees them.
	// Empty / nil for editor sessions.
	fields map[string]string
}

const (
	roleEditor = "editor"
	roleViewer = "viewer"
)

// tokenTTL is how long a minted session stays valid. Sessions are now persisted
// across restarts (see persistTokens), so a restart no longer logs everyone
// out — but the session itself still ages out after this window.
const tokenTTL = 12 * time.Hour

// tokenJanitorInterval is how often expired sessions are pruned from memory and
// the live set is flushed to disk. Logins also flush immediately; this loop is
// the backstop that ages out expirations and captures evictions.
const tokenJanitorInterval = 5 * time.Minute

type TerminalLine struct {
	Stream string `json:"stream"` // stdout | stderr | status
	Text   string `json:"text"`
	Color  string `json:"color,omitempty"`
}

type TerminalRun struct {
	SlideID string         `json:"slideId"`
	ElID    string         `json:"elId"`
	Lines   []TerminalLine `json:"lines"`
	Exit    int            `json:"exit"`
	Ts      int64          `json:"ts"`
}

// TerminalEvent carries one frame on the /api/terminal/events SSE bus. Kind
// selects the wire event name and which fields are meaningful:
//   - "begin": a new run started — viewers should clear their box. SlideID,
//     ElID, Ts are set.
//   - "line":  one stdout/stderr/status line streamed mid-run. SlideID, ElID,
//     Stream, Text are set; Ts is omitted from the payload.
//   - "run":   a run finished. SlideID, ElID, Ts are set; viewers fetch the
//     full output from /api/terminal/output to reconcile.
type TerminalEvent struct {
	Kind    string `json:"-"`
	SlideID string `json:"slideId"`
	ElID    string `json:"elId"`
	Stream  string `json:"stream,omitempty"`
	Text    string `json:"text,omitempty"`
	Ts      int64  `json:"ts,omitempty"`
	// Lines carries a batch of output lines on a "lines" event (see
	// terminalStreamTick): one frame per tick rather than one per line.
	Lines []TerminalLine `json:"lines,omitempty"`
	// Context is the named shared tmp context this run used (if any). Carried
	// on every kind so subscribers can refresh code elements bound to the
	// context (data-from-context) when the run finishes.
	Context string `json:"context,omitempty"`
}

type SlideEvent struct {
	Index int   `json:"index"`
	Step  int   `json:"step"`
	Blank bool  `json:"blank,omitempty"` // audience black-out flag, additive
	Ts    int64 `json:"ts"`
	// From echoes the sender's tab id, so that tab can skip its own event.
	From string `json:"from,omitempty"`
}

// DeckEvent describes a deck-level mutation (slide CRUD or deck-meta change)
// so other tabs can refresh. Origin is the X-Slides-Origin header from the
// originating request and lets a tab suppress echoes of its own writes.
type DeckEvent struct {
	Kind    string `json:"kind"` // slide-create | slide-update | slide-delete | slide-order | deck
	SlideID string `json:"slideId,omitempty"`
	Origin  string `json:"origin,omitempty"`
	Ts      int64  `json:"ts"`
}

// SecurityHeaders is the per-response middleware that emits the baseline
// security headers and a Content-Security-Policy. The server wraps the mux
// with this so every handler in the package gets the same guarantees
// without each one having to remember.
//
// CSP design notes:
//   - script-src carries no 'unsafe-inline': every inline <script> block is
//     a compile-time constant (the embedded HTML shells, adminHTML,
//     printReadyScript), so their SHA-256 hashes are computed once at init
//     and allowlisted individually (see buildCSPPolicy). Editing an inline
//     script anywhere updates its hash automatically on the next build.
//     Besides blocking injected inline <script>, this also makes the
//     browser refuse `javascript:` URL navigation and inline on*=
//     handler attributes — defense in depth behind the URL scheme
//     allowlist in render/url.go.
//   - style-src keeps 'unsafe-inline': the slide renderer emits an inline
//     `style=` attribute for every absolutely-positioned element, and
//     mermaid/KaTeX inject <style> nodes at runtime.
//   - img-src/media-src allow https: so Gravatar avatars and remote video/
//     audio assets keep working. data: and blob: cover canvas/image exports.
//   - media-src/connect-src blob: let offline-ready mode (offline-cache.js)
//     play cached video/audio and feed cached recordings to the take player;
//     blob: URLs can only be minted by this origin's own scripts.
//   - frame-ancestors 'self' replaces X-Frame-Options for clickjacking
//     defense; X-Frame-Options is still emitted as a fallback for old UAs.
//   - frame-src https: 'self' lets the new "iframe" element render
//     author-provided external URLs (YouTube, Google Docs, deployed
//     demos). http: is excluded so mixed-content protection still
//     applies. data:/blob: are excluded because the iframe element
//     accepts URLs, not data URIs.
//   - object-src 'self' https: tracks frame-src so the iframe element's
//     "render as object/embed" mode can load the same external URLs.
var cspPolicy = buildCSPPolicy()

// buildCSPPolicy assembles the CSP string, allowlisting each inline
// <script> block by hash. The served page bytes are immutable for the life
// of the process (embedded shells; adminHTML and printReadyScript are
// consts), so this runs exactly once.
func buildCSPPolicy() string {
	var scriptSrc strings.Builder
	scriptSrc.WriteString("script-src 'self'")
	for _, h := range inlineScriptHashes(
		ui.ViewerHTML(), // served form: bundle markers collapsed (inline block unchanged)
		ui.Editor,
		ui.Presenter,
		ui.Print,
		ui.Login,
		adminHTML,
		[]byte(printReadyScript),
	) {
		scriptSrc.WriteString(" '")
		scriptSrc.WriteString(h)
		scriptSrc.WriteString("'")
	}
	return "default-src 'self'; " +
		scriptSrc.String() + "; " +
		"style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob: https:; " +
		"font-src 'self' data:; " +
		"media-src 'self' blob: https:; " +
		"connect-src 'self' blob:; " +
		"frame-src 'self' https:; " +
		"object-src 'self' https:; " +
		"base-uri 'self'; " +
		"form-action 'self'; " +
		"frame-ancestors 'self'"
}

// inlineScriptRe matches attribute-less inline <script> blocks — exactly the
// form every first-party page uses for inline code. <script src=...> tags
// don't match (they have attributes) and need no hash ('self' covers them).
var inlineScriptRe = regexp.MustCompile(`(?s)<script>(.*?)</script>`)

// inlineScriptHashes extracts every inline script body from the given pages
// and returns the deduplicated CSP source expressions ("sha256-<base64>").
// The hash is computed over the exact bytes between the tags, which is what
// browsers hash when enforcing the policy.
func inlineScriptHashes(pages ...[]byte) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, page := range pages {
		for _, m := range inlineScriptRe.FindAllSubmatch(page, -1) {
			sum := sha256.Sum256(m[1])
			h := "sha256-" + base64.StdEncoding.EncodeToString(sum[:])
			if _, dup := seen[h]; !dup {
				seen[h] = struct{}{}
				out = append(out, h)
			}
		}
	}
	sort.Strings(out)
	return out
}

func SecurityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdr := w.Header()
		hdr.Set("X-Content-Type-Options", "nosniff")
		hdr.Set("X-Frame-Options", "SAMEORIGIN")
		hdr.Set("Referrer-Policy", "no-referrer")
		hdr.Set("Content-Security-Policy", cspPolicy)
		h.ServeHTTP(w, r)
	})
}

func Register(mux *http.ServeMux, st *store.Store, opts Options) func() {
	ctx, cancel := context.WithCancel(context.Background())
	d := &deps{
		st:             st,
		shutdownCtx:    ctx,
		shutdownCancel: cancel,
		noAdmin:        opts.NoAdmin,
		bwrap:          opts.Bwrap,
		bwrapRO:        opts.BwrapRO,
		bwrapRW:        opts.BwrapRW,
		exposedHeaders: normalizeExposedHeaders(opts.ExposedHeaders),
		userHeader:     userHeaderOption(opts),
		workspaces:     map[string]*workspace{},
		snapshots:      map[string][]byte{},
		tokens:         map[string]authToken{},
		runs:           map[string]TerminalRun{},
		subscribers:    map[chan []byte]struct{}{},
		slideSubs:      map[chan []byte]string{},
		lastSlideEv:    map[string]*SlideEvent{},
		deckSubs:       map[chan []byte]struct{}{},
		verifyRL:       newRateLimiter(),
		pageGateOK:     map[string]struct{}{},
		ssePerIP:       map[string]int{},
		viewerGateOK:   map[string]struct{}{},
		tmpCurrent:     map[string]string{},
		exportTokens:   map[string]time.Time{},
		pdfSem:         make(chan struct{}, 2),
		localAddr:      opts.LocalAddr,
	}
	d.initPresence()
	d.loadCachedRuns()
	d.loadTokens()
	go d.tokenJanitor()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	})

	mux.HandleFunc("GET /{$}", d.viewerPageGate(d.serveViewer))
	mux.HandleFunc("GET /view", d.viewerPageGate(d.serveViewer))
	mux.HandleFunc("GET /print", d.printGate(d.servePrint))
	mux.HandleFunc("GET /presenter", d.pageGate(d.servePresenter))
	mux.HandleFunc("GET /admin", d.pageGate(d.serveAdmin))
	mux.HandleFunc("GET /login", d.serveLogin)
	// /editor gated via slides_page_ok cookie. Cookie is NOT a session
	// (sessions live in sessionStorage per tab); it only proves recent passcode
	// knowledge. The static shell carries no deck data.
	mux.HandleFunc("GET /editor", d.pageGate(d.serveEditor))

	mux.HandleFunc("GET /assets/", d.serveAsset)
	// Bundled CSS/JS (concatenated from the viewer's per-file tags). These exact
	// patterns win over the /static/ catch-all in Go's ServeMux.
	mux.HandleFunc("GET /static/app.css", ui.ServeAppCSS)
	mux.HandleFunc("GET /static/app.js", ui.ServeAppJS)
	mux.HandleFunc("GET /static/prism/components/", d.servePrismComponent)
	mux.HandleFunc("GET /static/", ui.ServeStatic)
	mux.HandleFunc("GET /favicon.ico", d.serveFavicon)
	mux.HandleFunc("GET /favicon.svg", d.serveFavicon)
	mux.HandleFunc("GET /favicon.png", d.serveFavicon)

	// Auth surface (unauthenticated by design)
	mux.HandleFunc("GET /api/passcode/status", d.passcodeStatus)
	mux.HandleFunc("POST /api/passcode/verify", d.passcodeVerify)
	mux.HandleFunc("GET /api/me", d.me)
	mux.HandleFunc("GET /api/viewer/status", d.viewerStatus)
	mux.HandleFunc("POST /api/viewer/login", d.viewerLogin)

	// Read-only endpoints. viewerAPI is a pass-through when viewer-auth is off.
	mux.HandleFunc("GET /api/deck", d.viewerAPI(d.getDeck))
	mux.HandleFunc("GET /api/slides", d.viewerAPI(d.listSlides))
	mux.HandleFunc("GET /api/slide", d.viewerAPI(d.getSlide))
	mux.HandleFunc("GET /api/slide/render", d.viewerAPI(d.renderSlide))
	// Editor-gated: the change log carries author identities, so it's not a
	// public/viewer read.
	mux.HandleFunc("GET /api/slide/history", d.auth(d.slideHistory))
	mux.HandleFunc("GET /api/assets", d.viewerAPI(d.listAssets))
	mux.HandleFunc("GET /api/asset/refs", d.viewerAPI(d.countAssetRefs))
	mux.HandleFunc("GET /api/file", d.viewerAPI(d.readFile))
	mux.HandleFunc("GET /api/terminal/output", d.viewerAPI(d.getTerminalOutput))
	mux.HandleFunc("GET /api/take/poster", d.viewerAPI(d.getTakePoster))
	mux.HandleFunc("GET /api/take/info", d.viewerAPI(d.getTakeInfo))
	mux.HandleFunc("GET /api/code/terminal-file", d.viewerAPI(d.getTerminalFile))
	mux.HandleFunc("GET /api/code/context-file", d.viewerAPI(d.getContextFile))
	mux.HandleFunc("GET /api/code/terminal-files", d.viewerAPI(d.listTerminalFiles))
	mux.HandleFunc("GET /api/code/context-files", d.viewerAPI(d.listContextFiles))
	mux.HandleFunc("GET /api/terminal/events", d.viewerAPI(d.terminalEvents))
	mux.HandleFunc("GET /api/slide/events", d.viewerAPI(d.slideEvents))
	mux.HandleFunc("GET /api/slide/current", d.viewerAPI(d.slideCurrentState))
	mux.HandleFunc("GET /api/deck/events", d.viewerAPI(d.deckEvents))
	mux.HandleFunc("GET /api/presence/events", d.presenceEvents)
	mux.HandleFunc("POST /api/presence/heartbeat", d.authAny(d.presenceHeartbeat))
	mux.HandleFunc("POST /api/presence/leave", d.authAny(d.presenceLeave))

	// Admin: list connected sessions. Editor-only.
	mux.HandleFunc("GET /api/admin/connections", d.auth(d.adminConnections))

	// Admin self-service: rotate the editor passcode. Editor-only and
	// requires re-proving the current passcode in the body.
	mux.HandleFunc("POST /api/passcode/change", d.auth(d.changeAdminPasscode))

	// Named admin users: each opens an editor session with their own password,
	// alongside the shared passcode. Editor-only management.
	mux.HandleFunc("GET /api/admin/users", d.auth(d.listAdminUsers))
	mux.HandleFunc("POST /api/admin/users", d.auth(d.addAdminUser))
	mux.HandleFunc("DELETE /api/admin/users", d.auth(d.deleteAdminUser))

	// Viewer-auth administration (editor-only).
	mux.HandleFunc("PUT /api/deck/viewer-auth", d.auth(d.putViewerAuthMode))
	mux.HandleFunc("POST /api/viewer/passcode", d.auth(d.putViewerPasscode))
	mux.HandleFunc("GET /api/viewer/users", d.auth(d.listViewerUsers))
	mux.HandleFunc("POST /api/viewer/users", d.auth(d.addViewerUser))
	mux.HandleFunc("DELETE /api/viewer/users", d.auth(d.deleteViewerUser))

	// Gated endpoints: anything that writes, runs code, or executes shell.
	mux.HandleFunc("PUT /api/deck", d.auth(d.putDeck))
	mux.HandleFunc("POST /api/deck/canvas", d.auth(d.rescaleCanvas))
	mux.HandleFunc("POST /api/deck/temp-context/reset", d.auth(d.resetTempContext))
	mux.HandleFunc("POST /api/clear/history", d.auth(d.clearHistory))
	mux.HandleFunc("POST /api/clear/terminal-cache", d.auth(d.clearTerminalCache))
	mux.HandleFunc("POST /api/slide", d.auth(d.createSlide))
	mux.HandleFunc("PUT /api/slide", d.auth(d.putSlide))
	mux.HandleFunc("DELETE /api/slide", d.auth(d.deleteSlide))
	mux.HandleFunc("POST /api/slide/duplicate", d.auth(d.duplicateSlide))
	mux.HandleFunc("POST /api/slide/move", d.auth(d.moveSlide))
	mux.HandleFunc("POST /api/upload", d.auth(d.upload))
	mux.HandleFunc("DELETE /api/asset", d.auth(d.deleteAsset))
	mux.HandleFunc("POST /api/asset/rename", d.auth(d.renameAsset))
	mux.HandleFunc("POST /api/asset/folder", d.auth(d.createFolder))
	mux.HandleFunc("POST /api/terminal/run", d.auth(d.runTerminal))
	mux.HandleFunc("POST /api/slide/goto", d.auth(d.gotoSlide))
	mux.HandleFunc("POST /api/code/save", d.auth(d.saveCode))
	mux.HandleFunc("POST /api/code/splice", d.auth(d.spliceCode))
	mux.HandleFunc("POST /api/code/restore", d.auth(d.restoreCode))
	mux.HandleFunc("GET /api/export/pdf", d.auth(d.exportPDF))
	mux.HandleFunc("GET /api/export/html", d.auth(d.exportHTML))
	mux.HandleFunc("GET /api/export/png", d.auth(d.exportPNG))
	mux.HandleFunc("GET /api/export/archive", d.auth(d.exportArchive))

	return d.Shutdown
}

func (d *deps) Shutdown() {
	d.shutdownCancel()
	// Capture the final session set so an immediate restart restores it.
	d.persistTokens()
	d.subMu.Lock()
	for ch := range d.subscribers {
		close(ch)
		delete(d.subscribers, ch)
	}
	d.subMu.Unlock()
	d.slideSubMu.Lock()
	for ch := range d.slideSubs {
		close(ch)
		delete(d.slideSubs, ch)
	}
	d.slideSubMu.Unlock()
	d.deckSubMu.Lock()
	for ch := range d.deckSubs {
		close(ch)
		delete(d.deckSubs, ch)
	}
	d.deckSubMu.Unlock()
	d.presSubMu.Lock()
	for ch := range d.presSubs {
		close(ch)
		delete(d.presSubs, ch)
	}
	d.presSubMu.Unlock()
	if d.verifyRL != nil {
		d.verifyRL.shutdown()
	}
	d.tmpRoots.closeAll()
	d.tmpMu.Lock()
	for _, p := range d.tmpDirs {
		_ = os.RemoveAll(p)
	}
	d.tmpDirs = nil
	d.tmpMu.Unlock()
}

// auth wraps a handler so it requires a valid bearer token issued by
// /api/passcode/verify. Returns 401 when the token is missing or expired
// (and redirects /editor to /login so the user can sign in).
//
// The server bootstraps a passcode at startup if the deck doesn't have
// one (see ensurePasscode in server/server.go), so the "passcode not yet
// configured" state never reaches this middleware.
//
// When the server was started with --no-admin, this middleware is a no-op
// and just forwards every request.
func (d *deps) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.noAdmin {
			h.ServeHTTP(w, r)
			return
		}
		// Bearer-only: cookies are origin-wide and would clobber per-tab sessions.
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" {
			http.Error(w, "missing or invalid token", http.StatusUnauthorized)
			return
		}

		d.authMu.RLock()
		entry, ok := d.tokens[token]
		d.authMu.RUnlock()
		// Empty csrf = pre-CSRF session; force re-login so a token gets attached.
		stale := !ok || time.Now().After(entry.expires) || entry.csrf == ""
		if stale {
			if ok {
				d.authMu.Lock()
				delete(d.tokens, token)
				d.authMu.Unlock()
			}
			if r.URL.Path == "/editor" || r.URL.Path == "/presenter" || r.URL.Path == "/admin" {
				redirectToLogin(w, r)
				return
			}
			http.Error(w, "invalid or expired token", http.StatusUnauthorized)
			return
		}
		// 403 (not 401) so the client keeps the valid viewer session.
		if entry.role == roleViewer {
			http.Error(w, "editor session required", http.StatusForbidden)
			return
		}
		// CSRF double-submit on mutating methods. On mismatch we evict + 401
		// (not 403) so authedFetch's re-auth flow triggers and the client
		// recovers instead of getting wedged.
		if csrfRequiredFor(r.Method) {
			supplied := r.Header.Get("X-CSRF-Token")
			cookieCSRF := ""
			if c, err := r.Cookie("slides_csrf"); err == nil {
				cookieCSRF = c.Value
			}
			if supplied == "" || supplied != entry.csrf {
				log.Printf("auth: CSRF reject method=%s path=%s bearer_prefix=%q have_header=%v header_prefix=%q cookie_prefix=%q expected_prefix=%q — evicting session, returning 401",
					r.Method, r.URL.Path, csrfPrefix(token), supplied != "", csrfPrefix(supplied), csrfPrefix(cookieCSRF), csrfPrefix(entry.csrf))
				d.authMu.Lock()
				delete(d.tokens, token)
				d.authMu.Unlock()
				http.Error(w, "csrf token mismatch — please sign in again", http.StatusUnauthorized)
				return
			}
		}
		h.ServeHTTP(w, r)
	}
}

// authAny is like d.auth but accepts both editor and viewer sessions. It
// keeps the same CSRF double-submit check d.auth enforces, so endpoints
// wrapped here (e.g. presence heartbeat) stay safe against forged POSTs.
// Use this for endpoints viewers legitimately need (presence) — not for
// anything that writes deck state or runs code.
//
// --no-admin short-circuits like d.auth; with viewer-auth off and no
// admin gate, the handler runs unconditionally (matches pre-change behavior
// for these endpoints).
func (d *deps) authAny(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.noAdmin {
			h.ServeHTTP(w, r)
			return
		}
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" {
			// ?token= fallback mirrors tokenFromRequest for consistency.
			token = r.URL.Query().Get("token")
		}
		if token == "" {
			http.Error(w, "missing or invalid token", http.StatusUnauthorized)
			return
		}
		d.authMu.RLock()
		entry, ok := d.tokens[token]
		d.authMu.RUnlock()
		stale := !ok || time.Now().After(entry.expires) || entry.csrf == ""
		if stale {
			if ok {
				d.authMu.Lock()
				delete(d.tokens, token)
				d.authMu.Unlock()
			}
			http.Error(w, "invalid or expired token", http.StatusUnauthorized)
			return
		}
		if csrfRequiredFor(r.Method) {
			supplied := r.Header.Get("X-CSRF-Token")
			if supplied == "" || supplied != entry.csrf {
				d.authMu.Lock()
				delete(d.tokens, token)
				d.authMu.Unlock()
				http.Error(w, "csrf token mismatch — please sign in again", http.StatusUnauthorized)
				return
			}
		}
		h.ServeHTTP(w, r)
	}
}

// csrfPrefix returns the first 8 chars of a CSRF token for logging — enough
// to disambiguate "different value" vs "same value" mismatches without
// printing the full secret.
func csrfPrefix(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// pageGate is a lightweight wrapper for HTML page handlers (e.g. /editor).
// It checks for a `slides_page_ok` cookie and redirects to /login if absent.
// The cookie is set by /api/passcode/verify and /api/passcode/set; it is
// intentionally NOT a session identifier — API auth uses sessionStorage +
// the Authorization header, so each browser tab carries its own session
// without cookies clobbering across tabs. The page-gate cookie just says
// "this browser has authenticated against this deck recently" and is enough
// to gate access to the static HTML shell.
//
// --no-admin disables the gate, matching the API auth middleware.
func (d *deps) pageGate(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.noAdmin {
			h.ServeHTTP(w, r)
			return
		}
		c, err := r.Cookie(pageGateCookie)
		if err != nil || c.Value == "" {
			redirectToLogin(w, r)
			return
		}
		d.pageGateMu.RLock()
		_, ok := d.pageGateOK[c.Value]
		d.pageGateMu.RUnlock()
		if !ok {
			redirectToLogin(w, r)
			return
		}
		h.ServeHTTP(w, r)
	}
}

// redirectToLogin sends the user to /login with a `next` query param so the
// login page can return them to where they were trying to go.
func redirectToLogin(w http.ResponseWriter, r *http.Request) {
	next := r.URL.Path
	if r.URL.RawQuery != "" {
		next += "?" + r.URL.RawQuery
	}
	// Only honour same-origin paths to prevent open-redirect via the query.
	target := "/login"
	if strings.HasPrefix(next, "/") && !strings.HasPrefix(next, "//") {
		target += "?next=" + url.QueryEscape(next)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// pageGateCookie is the cookie name used by pageGate above. Constant so
// the issuance and the check stay in sync.
const pageGateCookie = "slides_page_ok"

// issuePageGate generates a fresh page-gate marker, records it in the
// in-memory set, and writes it to the response as an HttpOnly cookie. The
// caller (passcodeSet / passcodeVerify) invokes this on every successful
// login so a returning user gets a refreshed cookie.
func (d *deps) issuePageGate(w http.ResponseWriter, r *http.Request) {
	var b [16]byte
	_, _ = rand.Read(b[:])
	val := hex.EncodeToString(b[:])
	d.pageGateMu.Lock()
	d.pageGateOK[val] = struct{}{}
	d.pageGateMu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name:     pageGateCookie,
		Value:    val,
		Path:     "/",
		Expires:  time.Now().Add(30 * 24 * time.Hour),
		HttpOnly: true,
		Secure:   requestIsHTTPS(r),
		SameSite: http.SameSiteStrictMode,
	})
}

// requestIsHTTPS reports whether the client's leg of the connection is TLS —
// either directly (r.TLS) or via a TLS-terminating proxy/tunnel announcing
// itself with X-Forwarded-Proto or RFC 7239 Forwarded. Used to set the
// Secure flag on the gate cookies: a cookie minted over HTTPS then never
// leaves HTTPS, so it can't be replayed off a cleartext hop. We can't set
// Secure unconditionally — the default loopback deployment is plain HTTP
// and the cookie would be dropped, locking everyone out of /editor.
func requestIsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		return strings.EqualFold(strings.TrimSpace(strings.SplitN(proto, ",", 2)[0]), "https")
	}
	// RFC 7239: Forwarded: for=...;proto=https;by=...
	for _, part := range strings.Split(r.Header.Get("Forwarded"), ";") {
		if k, v, ok := strings.Cut(strings.TrimSpace(part), "="); ok &&
			strings.EqualFold(k, "proto") && strings.EqualFold(strings.Trim(v, `"`), "https") {
			return true
		}
	}
	return false
}

// csrfRequiredFor reports whether a request method needs the X-CSRF-Token
// double-submit check. Read-only methods (GET, HEAD, OPTIONS) are exempt.
func csrfRequiredFor(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// passcodeStatus reports whether the deck has a passcode set. The endpoint is
// unauthenticated, so it deliberately does not return the stored username —
// that's the *initial* creator's email and is meaningless (and a small info
// leak) for everyone else who shares the deck. When --no-admin is on, reports
// {set:true, noAdmin:true} so the frontend skips the unlock dialog entirely.
func (d *deps) passcodeStatus(w http.ResponseWriter, _ *http.Request) {
	if d.noAdmin {
		writeJSON(w, map[string]any{"set": true, "noAdmin": true})
		return
	}
	_, set, err := d.st.ReadPasscode()
	if err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"set": set})
}

// decoyBcryptHash is a syntactically valid but unmatchable bcrypt hash. We run
// a compare against it when a supplied username has no admin-user entry, so the
// response time of an unknown username matches that of a known one — closing a
// user-enumeration side channel.
const decoyBcryptHash = "$2a$12$invalidinvalidinvalidinvalidinvalidinvalidinvalidinvalidi"

// matchEditorCredential authenticates an editor login. Two credentials open an
// editor session:
//
//   - the shared passcode in .passcode.json — accepted with ANY username, which
//     is audit-only (the historical behavior; the passcode is the master key);
//   - a named entry in .admin-users.json — the username is the lookup key and
//     the per-user bcrypt password must match. This identity is authoritative
//     and individually revocable without rotating the shared passcode.
//
// Returns (canonicalUsername, matched, configured, err). configured is false
// only when neither a shared passcode nor any admin user exists, letting the
// caller distinguish "not set up" from "wrong credential". The shared check
// runs first so its timing profile is unchanged; an unknown admin username
// triggers a decoy compare so timing doesn't reveal which accounts exist.
func (d *deps) matchEditorCredential(suppliedUser, suppliedPass string) (username string, matched, configured bool, err error) {
	p, set, err := d.st.ReadPasscode()
	if err != nil {
		return "", false, false, err
	}
	users, err := d.st.ReadAdminUsers()
	if err != nil {
		return "", false, false, err
	}
	configured = set || len(users.Users) > 0

	// Shared passcode: master key, any username (audit-only).
	if set && bcrypt.CompareHashAndPassword([]byte(p.Hash), []byte(suppliedPass)) == nil {
		u := strings.TrimSpace(suppliedUser)
		if u == "" {
			u = p.Username
		}
		return u, true, configured, nil
	}

	// Named admin user with their own password.
	uname := strings.ToLower(strings.TrimSpace(suppliedUser))
	var match *store.AdminUser
	if uname != "" {
		for i := range users.Users {
			if strings.EqualFold(users.Users[i].Username, uname) {
				match = &users.Users[i]
				break
			}
		}
	}
	if match == nil {
		_ = bcrypt.CompareHashAndPassword([]byte(decoyBcryptHash), []byte(suppliedPass))
		return "", false, configured, nil
	}
	if bcrypt.CompareHashAndPassword([]byte(match.Hash), []byte(suppliedPass)) != nil {
		return "", false, configured, nil
	}
	return match.Username, true, configured, nil
}

// passcodeVerify checks the passcode and (on success) issues a session token.
// The provided username is accepted as-is — the bcrypt comparison is the
// authoritative gate. Username is logged for audit.
//
// Brute-force protection: a per-IP token bucket caps attempt rate, and a
// streak of consecutive failures triggers exponential backoff. State is
// in-memory and tied to the client IP returned by clientIP() — which
// honors RFC 7239 Forwarded and X-Forwarded-For so that a real reverse
// proxy in front doesn't collapse every visitor onto one bucket.
func (d *deps) passcodeVerify(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	now := time.Now()
	if ok, retry := d.verifyRL.allow(ip, now); !ok {
		// Round up; never send 0 to avoid hot retry loops.
		secs := int(retry / time.Second)
		if retry%time.Second != 0 || secs == 0 {
			secs++
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		log.Printf("auth: rate limited passcode verify ip=%s retry=%ds", ip, secs)
		http.Error(w, "too many attempts; try again later", http.StatusTooManyRequests)
		return
	}

	var req struct {
		Username string `json:"username"`
		Passcode string `json:"passcode"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	username, ok, configured, err := d.matchEditorCredential(req.Username, req.Passcode)
	if err != nil {
		httpErr(w, err)
		return
	}
	if !configured {
		http.Error(w, "passcode not configured", http.StatusUnauthorized)
		return
	}
	if !ok {
		// Mask timing differences between failure branches.
		time.Sleep(150 * time.Millisecond)
		d.verifyRL.recordFailure(ip, time.Now())
		http.Error(w, "incorrect passcode", http.StatusUnauthorized)
		return
	}
	d.verifyRL.recordSuccess(ip, time.Now())
	log.Printf("auth: editor login accepted for user=%q", username)
	tok, csrf := d.issueToken(username)
	// Page-gate marker so /editor loads without an API call. Not a session.
	d.issuePageGate(w, r)
	// Editor is trusted to view; skip a second login for /view, /print, /.
	d.issueViewerPageGate(w, r)
	// Evict leftover legacy cookies from cookie-based sessions.
	setAuthCookies(w, tok, csrf)
	writeJSON(w, map[string]string{"token": tok, "csrf": csrf, "username": username, "role": roleEditor})
}

// anonymousUser is the --no-admin identity of a caller without a name.
const anonymousUser = "anonymous"

// userHeaderOption returns the canonical proxy user header, or "" when it
// is unset or would be ignored (it only applies with NoAdmin).
func userHeaderOption(opts Options) string {
	h := strings.TrimSpace(opts.UserHeader)
	if h == "" {
		return ""
	}
	if !opts.NoAdmin {
		log.Printf("gopherence: USER_HEADER %q ignored: it only applies with --no-admin", h)
		return ""
	}
	h = textproto.CanonicalMIMEHeaderKey(h)
	log.Printf("gopherence: trusting the %s header as the user name; only an authenticating proxy may reach this server", h)
	return h
}

// tokenFromRequest extracts the bearer token from either the Authorization
// header or a `token` query parameter. The query-param fallback exists for
// EventSource and WebSocket handshakes — browsers don't let you set custom
// headers on those — so SSE clients append `?token=…` from sessionStorage.
// No cookie fallback: cookies are origin-wide and would clobber across tabs.
func tokenFromRequest(r *http.Request) string {
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return tok
	}
	return r.URL.Query().Get("token")
}

// usernameFromRequest returns the authenticated username (from the token's
// audit-only `username` field) and whether the token is valid + unexpired.
// When --no-admin is on there's no real session, so we return ("anonymous",
// true) and let the caller decide whether that's good enough.
func (d *deps) usernameFromRequest(r *http.Request) (string, bool) {
	name, _, ok := d.identityFromRequest(r)
	return name, ok
}

// identityFromRequest is the role-aware variant. Returns (username, role, ok)
// where role is roleEditor / roleViewer / "noadmin". Use this when a handler
// needs to discriminate between editor and viewer sessions (e.g. presence,
// which records role so the admin connections list can label them).
func (d *deps) identityFromRequest(r *http.Request) (string, string, bool) {
	if d.noAdmin {
		// Behind an authenticating proxy the user is whoever the proxy says,
		// and nobody else: a request without the header is anonymous, never
		// whatever name the browser offers.
		if d.userHeader != "" {
			if name := strings.TrimSpace(r.Header.Get(d.userHeader)); name != "" {
				return name, "noadmin", true
			}
			return anonymousUser, "noadmin", true
		}
		if name := strings.TrimSpace(r.Header.Get("X-Slides-Username")); name != "" {
			return name, "noadmin", true
		}
		if name := strings.TrimSpace(r.URL.Query().Get("username")); name != "" {
			return name, "noadmin", true
		}
		return anonymousUser, "noadmin", true
	}
	tok := tokenFromRequest(r)
	if tok == "" {
		return "", "", false
	}
	d.authMu.RLock()
	entry, ok := d.tokens[tok]
	d.authMu.RUnlock()
	if !ok || time.Now().After(entry.expires) {
		return "", "", false
	}
	role := entry.role
	if role == "" {
		// Pre-role-field tokens: treat as editor (the only kind back then).
		role = roleEditor
	}
	return entry.username, role, true
}

// me returns the authenticated user's identity. Used by the editor to
// label its presence broadcasts. Unauthenticated → 401. When the user is a
// named admin, their configured display name and avatar URL ride along so the
// editor can render the same "name instead of email / image instead of
// Gravatar" treatment for the user's own avatar.
func (d *deps) me(w http.ResponseWriter, r *http.Request) {
	name, ok := d.usernameFromRequest(r)
	if !ok {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	display, image := d.adminIdentity(name)
	_, role, _ := d.identityFromRequest(r)
	// Per-session values: never let a cache (browser, proxy, offline mode)
	// hand one person's identity to another.
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]any{
		"username":    name,
		"displayName": display,
		"image":       image,
		"role":        role,
		// vars feeds {{user.*}} / {{header.*}} slide placeholders.
		"vars": d.placeholderVars(r),
	})
}

// adminIdentity returns the configured display name and avatar URL for a named
// admin, looked up by username (case-insensitive). Both are empty when the
// user has no admin record (e.g. shared-passcode logins) or hasn't set them —
// callers fall back to the username and Gravatar respectively. Errors reading
// the file are swallowed: identity decoration is best-effort, never fatal.
func (d *deps) adminIdentity(username string) (name, image string) {
	u := strings.TrimSpace(username)
	if u == "" {
		return "", ""
	}
	users, err := d.st.ReadAdminUsers()
	if err != nil {
		return "", ""
	}
	for i := range users.Users {
		if strings.EqualFold(users.Users[i].Username, u) {
			return users.Users[i].Name, users.Users[i].Image
		}
	}
	return "", ""
}

func (d *deps) issueToken(username string) (token, csrf string) {
	return d.issueRoleToken(username, roleEditor)
}

// issueRoleToken mints a session token with the given role. Editors and
// viewers share the token table and lifecycle; the role field is what
// distinguishes them at gate time.
func (d *deps) issueRoleToken(username, role string) (token, csrf string) {
	return d.issueRoleTokenFields(username, role, nil)
}

// issueRoleTokenFields is the variant that also stashes the per-session
// extra-field map (phone, ID, etc.) captured at viewer login. The fields
// ride along on every presence heartbeat so /admin can render them.
func (d *deps) issueRoleTokenFields(username, role string, fields map[string]string) (token, csrf string) {
	var tb [24]byte
	_, _ = rand.Read(tb[:])
	token = hex.EncodeToString(tb[:])
	var cb [24]byte
	_, _ = rand.Read(cb[:])
	csrf = hex.EncodeToString(cb[:])
	d.authMu.Lock()
	d.tokens[token] = authToken{
		username: username,
		expires:  time.Now().Add(tokenTTL),
		csrf:     csrf,
		role:     role,
		fields:   fields,
	}
	d.authMu.Unlock()
	// Flush immediately so a brand-new login survives an instant restart — logins
	// are infrequent, so the synchronous write is cheap.
	d.persistTokens()
	return token, csrf
}

// loadTokens restores persisted sessions on startup, dropping any that have
// already expired. No-op under --no-admin (there are no sessions then).
func (d *deps) loadTokens() {
	if d.noAdmin {
		return
	}
	toks, err := d.st.ReadAuthTokens()
	if err != nil {
		log.Printf("warn: load persisted auth tokens: %v", err)
		return
	}
	now := time.Now()
	n := 0
	d.authMu.Lock()
	for _, t := range toks {
		if t.Token == "" || t.CSRF == "" || now.After(t.Expires) {
			continue
		}
		d.tokens[t.Token] = authToken{
			username: t.Username,
			expires:  t.Expires,
			csrf:     t.CSRF,
			role:     t.Role,
			fields:   t.Fields,
		}
		n++
	}
	d.authMu.Unlock()
	if n > 0 {
		log.Printf("auth: restored %d session(s) from disk", n)
	}
}

// persistTokens snapshots the live (unexpired) session set and writes it to
// disk. Snapshotting under RLock keeps the write itself off the lock. No-op
// under --no-admin.
func (d *deps) persistTokens() {
	if d.noAdmin {
		return
	}
	now := time.Now()
	d.authMu.RLock()
	out := make([]store.AuthToken, 0, len(d.tokens))
	for tok, e := range d.tokens {
		if now.After(e.expires) {
			continue
		}
		out = append(out, store.AuthToken{
			Token:    tok,
			Username: e.username,
			Expires:  e.expires,
			CSRF:     e.csrf,
			Role:     e.role,
			Fields:   e.fields,
		})
	}
	d.authMu.RUnlock()
	if err := d.st.WriteAuthTokens(out); err != nil {
		log.Printf("warn: persist auth tokens: %v", err)
	}
}

// tokenJanitor periodically ages out expired sessions and flushes the live set
// to disk (so evictions and expirations eventually reach the file even though
// only mint flushes synchronously). Exits on shutdown.
func (d *deps) tokenJanitor() {
	if d.noAdmin {
		return
	}
	t := time.NewTicker(tokenJanitorInterval)
	defer t.Stop()
	for {
		select {
		case <-d.shutdownCtx.Done():
			return
		case <-t.C:
			now := time.Now()
			d.authMu.Lock()
			for tok, e := range d.tokens {
				if now.After(e.expires) {
					delete(d.tokens, tok)
				}
			}
			d.authMu.Unlock()
			d.persistTokens()
		}
	}
}

// fieldsFromRequest returns the extra fields attached to the request's
// session token, if any. Used by presence to label /admin connections.
// Returns nil for unauthenticated requests or sessions without fields.
func (d *deps) fieldsFromRequest(r *http.Request) map[string]string {
	tok := tokenFromRequest(r)
	if tok == "" {
		return nil
	}
	d.authMu.RLock()
	entry, ok := d.tokens[tok]
	d.authMu.RUnlock()
	if !ok {
		return nil
	}
	return entry.fields
}

// setAuthCookies used to write a `slides_token` + `slides_csrf` cookie pair,
// but cookies are origin-wide which broke the "presenter has editor + viewer
// open in separate tabs" workflow: each tab needs its own session, but a
// second login in any tab would clobber the cookies the first tab depends on.
// Auth is now sessionStorage-only (per-tab), so this is a no-op kept solely
// to evict any leftover cookies a returning user might still have from a
// prior session.
func setAuthCookies(w http.ResponseWriter, _, _ string) {
	for _, name := range []string{"slides_token", "slides_csrf"} {
		http.SetCookie(w, &http.Cookie{
			Name:    name,
			Value:   "",
			Path:    "/",
			Expires: time.Unix(0, 0),
			MaxAge:  -1,
		})
	}
}

func (d *deps) serveLogin(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(ui.Login)
}

func (d *deps) serveEditor(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(ui.Editor)
}

func (d *deps) serveViewer(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// The shell embeds the content-hashed bundle URLs, so it must not be cached
	// stale across deploys — otherwise a tab could keep pointing at an old hash.
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(ui.ViewerHTML())
}

func (d *deps) servePresenter(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Validate every load — the presenter is iterated frequently.
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(ui.Presenter)
}

// printReadyScript signals when async client renderers (fonts, mermaid, KaTeX,
// charts, QR) have settled, so the headless PDF/PNG exporters can capture a
// stable page. It sets window.__printReady and a data-print-ready attribute
// after fonts load plus two animation frames. Shared by the for=pdf and
// for=png print modes.
const printReadyScript = `<script>(function(){` +
	`var done=function(){window.__printReady=true;` +
	`document.documentElement.setAttribute('data-print-ready','1');};` +
	// Explicitly kick off every embedded UI font in regular+bold, upright and
	// italic. @font-face is font-display:block and only loads on demand, so a
	// family a slide actually uses (or a weight/style it uses) could otherwise
	// stay unrequested and document.fonts.ready would resolve before it is in,
	// letting the capture measure the server's fallback font. Force the loads,
	// wait for them (ignore failures), then fonts.ready, then two frames so
	// layout settles. This is what makes the headless export use the embedded
	// metrics instead of DejaVu/Liberation.
	`var fp=Promise.resolve();` +
	`if(document.fonts&&document.fonts.load){` +
	`var fams=["Inter","Roboto","Open Sans","Noto Sans","Albert Sans","Liberation Sans","Liberation Mono"];` +
	`var specs=["400 1em","700 1em","italic 400 1em","italic 700 1em"];var ps=[];` +
	`fams.forEach(function(fm){specs.forEach(function(sp){` +
	`ps.push(document.fonts.load(sp+' "'+fm+'"'));});});` +
	// The color-emoji fallback is font-display:block too, and has no Latin
	// glyphs, so a bare load() with the default test text would never fetch it.
	// Force it with actual emoji chars (❌ ✅) so any slide using emoji has the
	// face in before capture — otherwise export shows tofu the OS-emoji-equipped
	// viewer never does.
	`ps.push(document.fonts.load('400 1em "Noto Color Emoji"','❌✅'));` +
	`fp=Promise.all(ps).catch(function(){});}` +
	`var f=(document.fonts&&document.fonts.ready)?document.fonts.ready:Promise.resolve();` +
	// Wait for fonts, THEN for any async renders that must run after fonts settle
	// (mermaid gates on fonts.ready and registers its render promise on
	// window.__slidesRenderWaits so we don't capture a half-drawn/empty diagram),
	// THEN pin scrollable boxes to the state the viewer shows: code boxes flagged
	// "scroll to end on load" (data-scroll-end) and every terminal box (the
	// viewer keeps terminal output scrolled to its latest line). One more frame
	// lets the scroll paint before capture. Without this the exporter captured
	// the top of the box (first lines) instead of the tail the viewer sees.
	`fp.then(function(){return f;})` +
	`.then(function(){return Promise.all(window.__slidesRenderWaits||[]).catch(function(){});})` +
	`.then(function(){return new Promise(function(r){` +
	`requestAnimationFrame(function(){` +
	`document.querySelectorAll('.el-code[data-scroll-end="1"] pre,.el-terminal-box').forEach(function(p){p.scrollTop=p.scrollHeight;});` +
	`requestAnimationFrame(r);});});}).then(done);` +
	`})();</script>`

func (d *deps) servePrint(w http.ResponseWriter, r *http.Request) {
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}

	// Chrome ignores `@page size` when a printer is selected, so we emit
	// `@page { size: auto }` and let CSS viewport units scale the canvas to
	// fill whatever sheet the printer chose.

	fit := strings.ToLower(r.URL.Query().Get("fit"))
	if fit != "contain" && fit != "cover" {
		fit = "contain" // never crop
	}

	// xMidYMid meet = contain (letterbox); slice = cover (may crop).
	preserve := "xMidYMid meet"
	if fit == "cover" {
		preserve = "xMidYMid slice"
	}
	cw, ch := deck.Canvas.Width, deck.Canvas.Height

	// for=pdf mode: the headless PDF exporter loads this. We fix the @page size
	// to the deck's aspect ratio (so the PDF keeps whatever ratio the deck was
	// authored in, never paper-fitted), suppress on-screen chrome, and emit a
	// readiness sentinel for a future CDP-driven exporter. See export/pdf and
	// PLAN-pdf.md.
	forPDF := r.URL.Query().Get("for") == "pdf"
	forPNG := r.URL.Query().Get("for") == "png"
	pdfHead, pdfScript := "", ""
	if forPDF {
		wIn, hIn := pdfPageInches(cw, ch)
		// `size` overrides the template's `@page { size: auto }` (later in
		// source wins). The .page sizing for print already comes from the
		// template's @media print block.
		pdfHead = fmt.Sprintf(
			"<style>@page{size:%.3fin %.3fin;margin:0}"+
				"html,body{background:#fff}.toolbar{display:none!important}</style>",
			wIn, hIn)
		pdfScript = printReadyScript
	}
	if forPNG {
		// Screenshot mode: the per-slide PNG exporter loads this with a single
		// slide selected (range=N) and a window sized to the canvas. Strip the
		// on-screen paper chrome (margin/shadow) and toolbar so the captured PNG
		// is exactly the slide, with no letterbox border.
		pdfHead = "<style>html,body{background:#fff;margin:0;padding:0}" +
			".toolbar{display:none!important}" +
			".page{margin:0!important;box-shadow:none!important}</style>"
		pdfScript = printReadyScript
	}

	// First, the cheap pass: build the ordered list of *visible* slide IDs and
	// the deck-wide visible total. ReadSlide is LRU-cached, but we only need the
	// Hidden flag here — we defer the expensive render (WriteSlideForPrint /
	// markdown) until after the range filter so a ranged export (the per-slide
	// PNG exporter loads /print?range=N once per slide) doesn't render the whole
	// deck N times. Page numbers stay anchored to each slide's position in the
	// full visible deck, so "page 3" reads 3 even when only a subset is printed.
	visibleIDs := make([]string, 0, len(deck.Slides))
	for _, id := range deck.Slides {
		sl, err := d.st.ReadSlide(id)
		if err != nil {
			log.Printf("print: skip slide %s: %v", id, err)
			continue
		}
		if sl.HiddenInPrint() {
			continue
		}
		visibleIDs = append(visibleIDs, id)
	}
	total := len(visibleIDs)

	// Resolve the optional 1-based page-range against the full visible total,
	// then render only the selected slides. selNums[i] is the deck-wide page
	// number of selIDs[i].
	selIDs := make([]string, 0, total)
	selNums := make([]int, 0, total)
	if sel := parseSlideRange(r.URL.Query().Get("range"), total); len(sel) > 0 {
		for _, n := range sel {
			selIDs = append(selIDs, visibleIDs[n-1])
			selNums = append(selNums, n)
		}
	} else {
		for i, id := range visibleIDs {
			selIDs = append(selIDs, id)
			selNums = append(selNums, i+1)
		}
	}

	// Render pass: read+render only the selected slides. nums stays aligned with
	// visibleSlides even if a (cached) read unexpectedly fails here.
	visibleSlides := make([]model.Slide, 0, len(selIDs))
	nums := make([]int, 0, len(selIDs))
	for i, id := range selIDs {
		sl, err := d.st.ReadSlide(id)
		if err != nil {
			log.Printf("print: skip slide %s: %v", id, err)
			continue
		}
		visibleSlides = append(visibleSlides, sl)
		nums = append(nums, selNums[i])
	}

	// No ETag here: the rendered HTML mixes in tmp-dir content + the latest
	// terminal-run output, and neither bumps sl.Version, so a cache key built
	// from versions alone would silently serve stale HTML after a run. /print
	// is fetched at most a handful of times per session, so re-rendering is
	// cheap relative to the staleness cost.
	w.Header().Set("Cache-Control", "no-store")

	deck.TmpFileReader = d.readTerminalFile
	deck.TmpContextReader = d.readContextFile
	deck.TerminalRunReader = d.readTerminalRun
	deck.TakePoster = d.takePoster
	var body strings.Builder
	for i, sl := range visibleSlides {
		body.WriteString(`<section class="page">`)
		fmt.Fprintf(&body,
			`<svg class="page-svg" xmlns="http://www.w3.org/2000/svg" `+
				`viewBox="0 0 %d %d" preserveAspectRatio="%s">`,
			cw, ch, preserve)
		fmt.Fprintf(&body, `<foreignObject x="0" y="0" width="%d" height="%d">`, cw, ch)
		body.WriteString(`<div xmlns="http://www.w3.org/1999/xhtml" style="width:100%;height:100%;">`)
		render.WriteSlideForPrint(&body, deck, sl)
		body.WriteString(`</div>`)
		body.WriteString(`</foreignObject></svg>`)
		if deck.ShowSlideNumbers {
			fmt.Fprintf(&body, `<div class="page-num">%d / %d</div>`, nums[i], total)
		}
		body.WriteString(`</section>`)
	}

	title := strings.TrimSpace(deck.Title)
	if title == "" {
		title = "Gopherence" // same fallback as the viewer's tab title
	}
	prismTheme := deck.Theme.CodeTheme
	if prismTheme == "" {
		// Default matches editor and viewer.
		prismTheme = "prism"
	}
	outsideColor := strings.TrimSpace(deck.Theme.OutsideColor)
	if outsideColor == "" {
		outsideColor = "#555"
	}
	// Sanitize for use as an attribute value (mirrors render.sanitizeCustomCSS).
	outsideCSS := strings.TrimSpace(deck.Theme.OutsideCustomCSS)
	if outsideCSS != "" {
		outsideCSS = customCSSReplacer.Replace(outsideCSS)
		if !strings.HasSuffix(outsideCSS, ";") {
			outsideCSS += ";"
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	writePrintTemplate(w, ui.Print, func(key string, w io.Writer) bool {
		switch key {
		case "SLIDES":
			_, _ = io.WriteString(w, body.String())
		case "TITLE":
			_, _ = io.WriteString(w, htmlEscape(title))
		case "CW":
			_, _ = io.WriteString(w, strconv.Itoa(deck.Canvas.Width))
		case "CH":
			_, _ = io.WriteString(w, strconv.Itoa(deck.Canvas.Height))
		case "PRISM_THEME":
			_, _ = io.WriteString(w, htmlEscape(prismTheme))
		case "FIT":
			_, _ = io.WriteString(w, fit)
		case "OUTSIDE_COLOR":
			_, _ = io.WriteString(w, htmlEscape(outsideColor))
		case "OUTSIDE_CUSTOM_CSS":
			_, _ = io.WriteString(w, htmlEscape(outsideCSS))
		case "PDF_HEAD":
			_, _ = io.WriteString(w, pdfHead)
		case "PDF_SCRIPT":
			_, _ = io.WriteString(w, pdfScript)
		default:
			return false
		}
		return true
	})
}

// pdfPageInches maps a canvas (w×h px) to a physical PDF page size in inches
// that preserves the exact aspect ratio. The longer side is anchored to a
// fixed maximum (the de-facto 16:9 slide width of 13.333") so pages stay a
// sensible physical size; PDF text/vectors are resolution-independent so this
// doesn't cost sharpness. The deck's ratio — 16:9, 16:10, 4:3, A4-shaped,
// whatever — is what comes out.
func pdfPageInches(cw, ch int) (float64, float64) {
	const maxIn = 13.333
	if cw <= 0 || ch <= 0 {
		return maxIn, maxIn * 9.0 / 16.0
	}
	w, h := float64(cw), float64(ch)
	if cw >= ch {
		return maxIn, maxIn * h / w
	}
	return maxIn * w / h, maxIn
}

// serveFavicon serves /favicon.{svg,ico,png}. It first looks for a deck-provided
// override at <deck>/assets/favicon.{svg,ico,png}; if none is present it falls
// back to the embedded default SVG. We always have *something* to return so
// browsers stop hammering the server with 404s on every page load.
func (d *deps) serveFavicon(w http.ResponseWriter, r *http.Request) {
	root := d.st.AssetsRoot().FS()
	for _, name := range []string{"favicon.svg", "favicon.ico", "favicon.png"} {
		if f, err := root.Open(name); err == nil {
			_ = f.Close()
			http.ServeFileFS(w, r, root, name)
			return
		}
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(ui.DefaultFavicon)
}

// servePrismComponent serves the Prism autoloader's grammar files. A grammar
// the deck ships in its assets folder (see ui.DeckGrammar) takes precedence;
// everything else falls through to the embedded components.
func (d *deps) servePrismComponent(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/static/prism/components/")
	if lang, ok := ui.GrammarComponentLang(name); ok {
		assets := d.st.AssetsRoot().FS()
		if p, ok := ui.DeckGrammar(assets, lang); ok {
			// Assets change without a restart; always revalidate.
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			http.ServeFileFS(w, r, assets, p)
			return
		}
	}
	ui.ServeStatic(w, r)
}

func (d *deps) serveAsset(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/assets/")
	if rel == "" {
		http.NotFound(w, r)
		return
	}
	// Slim PDF export: the headless browser tags every request with
	// slimImagesHeader (see exportPDF), and loopback peers get a downscaled,
	// recompressed rendition of raster images. Any miss — non-image, decode
	// trouble, savings too small — falls through to the normal byte-for-byte
	// path below.
	if v := r.Header.Get(slimImagesHeader); v != "" && remoteIsLoopback(r) {
		if maxPx, quality, ok := parseSlimHeader(v); ok {
			if orig, err := fs.ReadFile(d.st.AssetsRoot().FS(), rel); err == nil {
				if data, ct, ok := slimAsset(orig, maxPx, quality); ok {
					w.Header().Set("Content-Type", ct)
					w.Header().Set("Content-Length", strconv.Itoa(len(data)))
					w.Header().Set("Cache-Control", "no-store")
					_, _ = w.Write(data)
					return
				}
			}
		}
	}
	// assetsRoot.FS() enforces the boundary: kernel rejects "..", absolute
	// paths, and symlinks escaping the root.
	http.ServeFileFS(w, r, d.st.AssetsRoot().FS(), rel)
}

func (d *deps) getDeck(w http.ResponseWriter, r *http.Request) {
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	// Version bumps on every deck write, so it fully determines the body.
	if writeETagIfMatch(w, r, fmt.Sprintf("d-v%d", deck.Version)) {
		return
	}
	writeJSON(w, deck)
}

func (d *deps) putDeck(w http.ResponseWriter, r *http.Request) {
	var deck model.Deck
	if !decodeJSON(w, r, maxBodyLarge, &deck) {
		return
	}
	expected := parseIfMatch(r) // 0 = skip check (legacy clients)
	written, report, err := d.st.MergeDeck(deck, expected)
	if err != nil {
		httpErr(w, err)
		return
	}
	if report.HasConflicts() {
		w.Header().Set("X-Slides-Conflicts", encodeConflictReport(report))
	}
	d.notifyDeck(r, "deck", "")
	writeJSON(w, written)
}

// rescaleCanvas is a single dedicated endpoint for "change canvas size and
// scale every slide to match." Unlike PUT /api/deck this one is server-side
// authoritative — the client just names the new canvas; the server walks
// every slide on disk and rewrites coordinates. It's split out from putDeck
// because the merge layer treats Canvas as an opaque field and would not
// rescale slides on its own. Uses a deck-level event so every other open
// editor/viewer reloads with the new size.
func (d *deps) rescaleCanvas(w http.ResponseWriter, r *http.Request) {
	var c model.Canvas
	if !decodeJSON(w, r, maxBodySmall, &c) {
		return
	}
	if c.Width <= 0 || c.Height <= 0 {
		http.Error(w, "invalid canvas size", http.StatusBadRequest)
		return
	}
	written, err := d.st.RescaleCanvas(c)
	if err != nil {
		httpErr(w, err)
		return
	}
	d.notifyDeck(r, "deck", "")
	writeJSON(w, written)
}

func (d *deps) listSlides(w http.ResponseWriter, r *http.Request) {
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	type summary struct {
		ID     string `json:"id"`
		Title  string `json:"title,omitempty"`
		Hidden bool   `json:"hidden,omitempty"`
		// HideInPrint / HideInView: partial visibility (see model.Slide).
		HideInPrint bool `json:"hideInPrint,omitempty"`
		HideInView  bool `json:"hideInView,omitempty"`
		// Template: slide is offered as a starting point in the add-slide picker.
		Template bool `json:"template,omitempty"`
		// HasAutoplay is true when the slide contains at least one audio or
		// video element with autoplay enabled. The viewer uses it to decide
		// whether to show the "enable audio" consent banner at startup.
		HasAutoplay bool `json:"hasAutoplay,omitempty"`
	}
	// The summaries depend on slide content (title, hidden, …), which bumps
	// slide versions but not the deck version — so the ETag hashes the deck
	// version plus every (id, version) pair. ReadSlide is LRU-cached, so the
	// pass over the deck is cheap; the 304 saves the JSON encode + transfer.
	h := fnv.New64a()
	fmt.Fprintf(h, "v%d", deck.Version)
	out := make([]summary, 0, len(deck.Slides))
	for _, id := range deck.Slides {
		sl, err := d.st.ReadSlide(id)
		if err != nil {
			fmt.Fprintf(h, "|%s:!", id)
			out = append(out, summary{ID: id})
			continue
		}
		fmt.Fprintf(h, "|%s:%d", sl.ID, sl.Version)
		out = append(out, summary{ID: sl.ID, Title: sl.Title, Hidden: sl.Hidden, HideInPrint: sl.HideInPrint, HideInView: sl.HideInView, Template: sl.Template, HasAutoplay: slideHasAutoplay(sl)})
	}
	if writeETagIfMatch(w, r, fmt.Sprintf("l-%016x", h.Sum64())) {
		return
	}
	writeJSON(w, out)
}

// slideHasAutoplay reports whether any audio, video, or TTS element on the
// slide has autoplay enabled. Element.Content is json.RawMessage, so we
// decode the minimal shape we need rather than the full type.
func slideHasAutoplay(sl model.Slide) bool {
	for _, el := range sl.Elements {
		switch el.Type {
		case "audio", "video", "tts":
			var probe struct {
				Autoplay bool `json:"autoplay"`
			}
			if err := json.Unmarshal(el.Content, &probe); err == nil && probe.Autoplay {
				return true
			}
		}
	}
	return false
}

func (d *deps) createSlide(w http.ResponseWriter, r *http.Request) {
	var sl model.Slide
	if r.ContentLength > 0 {
		// Body is optional; ignore decode errors but still cap the size.
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyLarge)
		_ = json.NewDecoder(r.Body).Decode(&sl)
	}
	sl.ID = store.NewID()
	if sl.Elements == nil {
		sl.Elements = []model.Element{}
	}
	written, err := d.st.WriteSlide(sl)
	if err != nil {
		httpErr(w, err)
		return
	}
	author, _ := d.usernameFromRequest(r)
	if err := d.st.AppendSlideHistoryMeta(written.ID, written.Version, author); err != nil {
		log.Printf("warn: history meta append %s v%d: %v", written.ID, written.Version, err)
	}
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	after := r.URL.Query().Get("after")
	idx := -1
	if after != "" {
		for i, sid := range deck.Slides {
			if sid == after {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		deck.Slides = append(deck.Slides, written.ID)
	} else {
		deck.Slides = append(deck.Slides[:idx+1], append([]string{written.ID}, deck.Slides[idx+1:]...)...)
	}
	if _, err := d.st.WriteDeck(deck); err != nil {
		httpErr(w, err)
		return
	}
	d.notifyDeck(r, "slide-create", written.ID)
	writeJSON(w, written)
}

func (d *deps) getSlide(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	sl, err := d.st.ReadSlide(id)
	if err != nil {
		httpErr(w, err)
		return
	}
	if writeETagIfMatch(w, r, fmt.Sprintf("s-%s-v%d", sl.ID, sl.Version)) {
		return
	}
	writeJSON(w, sl)
}

func (d *deps) putSlide(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	var sl model.Slide
	if !decodeJSON(w, r, maxBodyLarge, &sl) {
		return
	}
	sl.ID = id
	expected := parseIfMatch(r) // 0 = skip check (legacy clients)
	written, report, err := d.st.MergeSlide(sl, expected)
	if errors.Is(err, store.ErrSlideDeleted) {
		// 410 lets the client decide whether to recreate; never silently re-add.
		http.Error(w, "slide deleted concurrently", http.StatusGone)
		return
	}
	if err != nil {
		httpErr(w, err)
		return
	}
	if report.HasConflicts() {
		w.Header().Set("X-Slides-Conflicts", encodeConflictReport(report))
	}
	// Record who saved this version for the change log (best-effort; never
	// blocks the save). Author is the session/no-admin username, or "" if none.
	author, _ := d.usernameFromRequest(r)
	if err := d.st.AppendSlideHistoryMeta(written.ID, written.Version, author); err != nil {
		log.Printf("warn: history meta append %s v%d: %v", written.ID, written.Version, err)
	}
	d.notifyDeck(r, "slide-update", id)
	writeJSON(w, written)
}

func (d *deps) deleteSlide(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if err := d.st.DeleteSlide(id); err != nil {
		httpErr(w, err)
		return
	}
	d.forgetSlideRuns(id)
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	out := deck.Slides[:0]
	for _, sid := range deck.Slides {
		if sid != id {
			out = append(out, sid)
		}
	}
	deck.Slides = out
	if _, err := d.st.WriteDeck(deck); err != nil {
		httpErr(w, err)
		return
	}
	d.notifyDeck(r, "slide-delete", id)
	w.WriteHeader(http.StatusNoContent)
}

func (d *deps) duplicateSlide(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	src, err := d.st.ReadSlide(id)
	if err != nil {
		httpErr(w, err)
		return
	}
	src.ID = store.NewID()
	src.Version = 0 // let writeSlideLocked start fresh at 1
	written, err := d.st.WriteSlide(src)
	if err != nil {
		httpErr(w, err)
		return
	}
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	idx := -1
	for i, sid := range deck.Slides {
		if sid == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		deck.Slides = append(deck.Slides, written.ID)
	} else {
		deck.Slides = append(deck.Slides[:idx+1], append([]string{written.ID}, deck.Slides[idx+1:]...)...)
	}
	if _, err := d.st.WriteDeck(deck); err != nil {
		httpErr(w, err)
		return
	}
	d.notifyDeck(r, "slide-create", written.ID)
	writeJSON(w, written)
}

func (d *deps) moveSlide(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
		To int    `json:"to"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	from := -1
	for i, sid := range deck.Slides {
		if sid == req.ID {
			from = i
			break
		}
	}
	if from < 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	to := req.To
	if to < 0 {
		to = 0
	}
	if to >= len(deck.Slides) {
		to = len(deck.Slides) - 1
	}
	out := append(deck.Slides[:from], deck.Slides[from+1:]...)
	out = append(out[:to], append([]string{req.ID}, out[to:]...)...)
	deck.Slides = out
	written, err := d.st.WriteDeck(deck)
	if err != nil {
		httpErr(w, err)
		return
	}
	d.notifyDeck(r, "slide-order", req.ID)
	writeJSON(w, written)
}

func (d *deps) upload(w http.ResponseWriter, r *http.Request) {
	// MaxBytesReader caps raw body; ParseMultipartForm caps in-memory buffer.
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyUpload)
	if err := r.ParseMultipartForm(maxBodyUpload); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			http.Error(w, "upload too large", http.StatusRequestEntityTooLarge)
			return
		}
		httpErrCode(w, err, http.StatusBadRequest, "bad multipart")
		return
	}
	f, fh, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "missing file field", http.StatusBadRequest)
		return
	}
	defer f.Close()

	name := safeAssetName(fh.Filename)
	if name == "" {
		http.Error(w, "invalid filename", http.StatusBadRequest)
		return
	}
	targetPath := r.FormValue("path")
	if targetPath != "" {
		cleanPath := safeAssetName(targetPath + "/" + name)
		if cleanPath != "" {
			name = cleanPath
		}
	}
	root := d.st.AssetsRoot()
	// Append -1, -2, ... if needed to avoid clobbering.
	name = uniqueRootName(root, name)

	if dir := filepath.Dir(name); dir != "" && dir != "." {
		if err := root.MkdirAll(dir, 0755); err != nil {
			httpErr(w, err)
			return
		}
	}

	out, err := root.Create(name)
	if err != nil {
		httpErr(w, err)
		return
	}
	defer out.Close()
	if _, err := io.Copy(out, f); err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, map[string]string{"path": "assets/" + name, "name": name})
}

func (d *deps) listAssets(w http.ResponseWriter, _ *http.Request) {
	type asset struct {
		Name    string `json:"name"`
		Path    string `json:"path"`
		Size    int64  `json:"size"`
		IsImage bool   `json:"isImage"`
		ModTime int64  `json:"modTime"`
	}
	var out []asset

	// Walk via os.Root's fs.FS so symlink escapes are kernel-rejected.
	err := fs.WalkDir(d.st.AssetsRoot().FS(), ".", func(rel string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if e.IsDir() {
			rel = rel + "/"
		}

		info, err := e.Info()
		if err != nil {
			return nil
		}

		out = append(out, asset{
			Name:    rel,
			Path:    "assets/" + rel,
			Size:    info.Size(),
			IsImage: isImageExt(e.Name()),
			ModTime: info.ModTime().Unix(),
		})
		return nil
	})

	if err != nil && !os.IsNotExist(err) {
		httpErr(w, err)
		return
	}

	// Newest first.
	sort.Slice(out, func(i, j int) bool { return out[i].ModTime > out[j].ModTime })
	writeJSON(w, out)
}

func (d *deps) renameAsset(w http.ResponseWriter, r *http.Request) {
	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	from := safeAssetName(req.From)
	to := safeAssetName(req.To)
	if from == "" || from != req.From {
		http.Error(w, "invalid from name", http.StatusBadRequest)
		return
	}
	if to == "" || to != req.To {
		http.Error(w, "invalid to name", http.StatusBadRequest)
		return
	}
	if from == to {
		writeJSON(w, map[string]any{"name": to, "path": "assets/" + to, "updatedSlides": 0})
		return
	}
	root := d.st.AssetsRoot()
	if _, err := root.Stat(from); errors.Is(err, os.ErrNotExist) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	} else if err != nil {
		httpErr(w, err)
		return
	}
	if _, err := root.Stat(to); err == nil {
		http.Error(w, "destination exists", http.StatusConflict)
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		httpErr(w, err)
		return
	}

	if dir := filepath.Dir(to); dir != "" && dir != "." {
		if err := root.MkdirAll(dir, 0755); err != nil {
			httpErr(w, err)
			return
		}
	}

	if err := root.Rename(from, to); err != nil {
		httpErr(w, err)
		return
	}

	updated, err := d.st.RewriteAssetRefs(from, to)
	if err != nil {
		// File renamed but ref rewrite failed; surface a correlation id only.
		httpErrCode(w, err, http.StatusInternalServerError,
			"renamed but reference rewrite failed")
		return
	}
	writeJSON(w, map[string]any{
		"name":          to,
		"path":          "assets/" + to,
		"updatedSlides": updated,
	})
}

func (d *deps) deleteAsset(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	clean := safeAssetName(name)
	if clean == "" || clean != name {
		http.Error(w, "invalid name", http.StatusBadRequest)
		return
	}
	if err := d.st.AssetsRoot().Remove(clean); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		httpErr(w, err)
		return
	}
	// Clear slide refs so dangling links don't render as broken images.
	updated, err := d.st.RewriteAssetRefs(clean, "")
	if err != nil {
		httpErrCode(w, fmt.Errorf("asset=%s: %w", clean, err),
			http.StatusInternalServerError,
			"asset removed but reference cleanup failed")
		return
	}
	writeJSON(w, map[string]any{"name": clean, "updatedSlides": updated})
}

// readFile serves the contents of a file inside the deck's assets/ directory
// as text/plain. Public (unauthenticated) by design — the viewer needs it to
// render dynamic code elements before the audience has any session — but
// confined to the assets os.Root so deck.json, slide JSON, and .passcode.json
// (which lives outside assets/) are unreachable. The kernel rejects "..",
// absolute paths, and symlinks pointing outside the root.
func (d *deps) readFile(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	rel, err := resolveAssetPath(path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	b, err := d.st.AssetsRoot().ReadFile(rel)
	if err != nil {
		// Don't echo the underlying error: leaks the absolute path.
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(b)
}

func (d *deps) createFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}

	clean := safeAssetName(req.Name)
	if clean == "" {
		http.Error(w, "invalid folder name", http.StatusBadRequest)
		return
	}

	if err := d.st.AssetsRoot().MkdirAll(clean, 0755); err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, map[string]string{"name": clean, "path": "assets/" + clean})
}

func (d *deps) countAssetRefs(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	clean := safeAssetName(name)
	if clean == "" || clean != name {
		http.Error(w, "invalid name", http.StatusBadRequest)
		return
	}
	n, err := d.st.CountAssetRefs(clean)
	if err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"name": clean, "refs": n})
}

func isImageExt(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".avif", ".bmp":
		return true
	}
	return false
}

func safeAssetName(in string) string {
	in = filepath.ToSlash(filepath.Clean(in))
	if in == "" || in == "." || in == ".." || strings.HasPrefix(in, "../") || strings.HasPrefix(in, "/") {
		return ""
	}
	var b strings.Builder
	for _, r := range in {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '.' || r == '-' || r == '_' || r == '/':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	s := b.String()
	if s == "" || strings.HasPrefix(s, ".") {
		return ""
	}
	for _, part := range strings.Split(s, "/") {
		if part == ".." || part == "." || part == "" {
			return ""
		}
	}
	return s
}

func uniquePath(dir, name string) (string, string) {
	full := filepath.Join(dir, name)
	if _, err := os.Stat(full); errors.Is(err, os.ErrNotExist) {
		return full, name
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d%s", stem, i, ext)
		full = filepath.Join(dir, cand)
		if _, err := os.Stat(full); errors.Is(err, os.ErrNotExist) {
			return full, cand
		}
	}
	return full, name
}

// pathInRoot returns p expressed relative to root, or ("", false) if p does
// not lie inside the root. interp's handlers receive paths that are either
// absolute (because we set interp.Dir to root.Name()+sub) or already cwd-
// joined to absolute, so we strip the root prefix here. Symlink-escapes are
// caught at the os.Root call sites — this helper only handles textual paths.
func pathInRoot(root *os.Root, p string) (string, bool) {
	base := root.Name()
	if p == base {
		return ".", true
	}
	rel, err := filepath.Rel(base, p)
	if err != nil {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	if rel == ".." || strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) {
		return "", false
	}
	return rel, true
}

// rootOpenHandler returns an interp.OpenHandlerFunc that confines every shell
// file open to the os.Root: redirections like `> /etc/passwd`, `cat ../../x`,
// and symlink escapes are all rejected by the kernel rather than by string
// checks. Returns *os.PathError so the interpreter prints "permission denied"
// style messages instead of halting the run.
func rootOpenHandler(root *os.Root) interp.OpenHandlerFunc {
	return func(ctx context.Context, path string, flag int, perm os.FileMode) (io.ReadWriteCloser, error) {
		// /dev/null is the one path outside the root a script may open: it
		// can't leak or change anything, and `>/dev/null` / `</dev/null` are
		// everywhere (a refused open fails the whole command silently).
		if path == os.DevNull {
			return os.OpenFile(os.DevNull, flag, 0)
		}
		hc := interp.HandlerCtx(ctx)
		full := path
		if full != "" && !filepath.IsAbs(full) {
			full = filepath.Join(hc.Dir, full)
		}
		rel, ok := pathInRoot(root, full)
		if !ok {
			return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
		}
		return root.OpenFile(rel, flag, perm)
	}
}

// rootStatHandler is the Stat counterpart of rootOpenHandler.
func rootStatHandler(root *os.Root) interp.StatHandlerFunc {
	return func(ctx context.Context, name string, followSymlinks bool) (fs.FileInfo, error) {
		hc := interp.HandlerCtx(ctx)
		full := name
		if full != "" && !filepath.IsAbs(full) {
			full = filepath.Join(hc.Dir, full)
		}
		rel, ok := pathInRoot(root, full)
		if !ok {
			return nil, &os.PathError{Op: "stat", Path: name, Err: os.ErrPermission}
		}
		if followSymlinks {
			return root.Stat(rel)
		}
		return root.Lstat(rel)
	}
}

// rootReadDirHandler is the ReadDir counterpart of rootOpenHandler — used for
// shell globbing (`echo *.png`) so glob expansion can never enumerate files
// outside the assets tree.
func rootReadDirHandler(root *os.Root) interp.ReadDirHandlerFunc2 {
	return func(ctx context.Context, path string) ([]fs.DirEntry, error) {
		hc := interp.HandlerCtx(ctx)
		full := path
		if full != "" && !filepath.IsAbs(full) {
			full = filepath.Join(hc.Dir, full)
		}
		rel, ok := pathInRoot(root, full)
		if !ok {
			return nil, &os.PathError{Op: "readdir", Path: path, Err: os.ErrPermission}
		}
		f, err := root.Open(rel)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return f.ReadDir(-1)
	}
}

// uniqueRootName is uniquePath confined to an os.Root: returns name unchanged
// if it doesn't yet exist inside root, otherwise appends -1, -2, … to the
// stem. The returned name is always relative to root.
func uniqueRootName(root *os.Root, name string) string {
	if _, err := root.Stat(name); errors.Is(err, os.ErrNotExist) {
		return name
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d%s", stem, i, ext)
		if _, err := root.Stat(cand); errors.Is(err, os.ErrNotExist) {
			return cand
		}
	}
	return name
}

// resolveAssetPath normalises a user-supplied path so it can be passed to the
// assets os.Root. Accepts both the editor's `assets/foo.go` form (the asset
// picker prefixes everything with `assets/`) and bare `foo.go`. Rejects "..",
// absolute paths, and empty strings; the os.Root call will additionally
// reject any symlink that escapes the assets tree.
//
// Returning the relative form means the snapshot map (used by spliceCode /
// restoreCode) gets a stable key regardless of which form the client sent —
// `assets/foo.go` and `foo.go` map to the same snapshot.
func resolveAssetPath(rel string) (string, error) {
	if rel == "" {
		return "", errors.New("missing path")
	}
	clean := filepath.Clean(filepath.ToSlash(rel))
	if strings.HasPrefix(clean, "../") || clean == ".." || filepath.IsAbs(clean) {
		return "", errors.New("invalid path")
	}
	// Normalize `assets/foo` and `foo` to the same key; bare `assets` is not writable.
	clean = strings.TrimPrefix(clean, "assets/")
	if clean == "" || clean == "assets" {
		return "", errors.New("invalid path")
	}
	return clean, nil
}

// saveCode writes content to a deck-relative path. Used by the code element's
// "Save to file" button (non-dynamic mode). Writes are confined to the deck's
// assets/ directory via os.Root: deck.json, slide JSON, .passcode.json, and
// anything outside the deck are unreachable. The kernel rejects "..",
// absolute paths, and symlinks pointing outside the root.
func (d *deps) saveCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if !decodeJSON(w, r, maxBodyLarge, &req) {
		return
	}
	rel, err := resolveAssetPath(req.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	root := d.st.AssetsRoot()
	if dir := filepath.Dir(rel); dir != "" && dir != "." {
		if err := root.MkdirAll(dir, 0755); err != nil {
			httpErr(w, err)
			return
		}
	}
	if err := root.WriteFile(rel, []byte(req.Content), 0644); err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "bytes": len(req.Content)})
}

// spliceCode writes content into an assets-relative file. If startLine > 0 and
// lines > 0, only that range is replaced; otherwise the whole file is overwritten.
// On first splice for a given path, the original file bytes are stashed in memory
// for restoreCode to put back later. Confined to <deck>/assets via os.Root.
func (d *deps) spliceCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path      string `json:"path"`
		Content   string `json:"content"`
		StartLine int    `json:"startLine"`
		Lines     int    `json:"lines"`
		// Placeholders: the code element opted into session placeholders.
		Placeholders bool `json:"placeholders"`
		// Vars: the caller's own session.* values (see placeholders.go).
		Vars map[string]string `json:"vars"`
	}
	if !decodeJSON(w, r, maxBodyLarge, &req) {
		return
	}
	// Unique sessions never write the shared assets: runs carry their code
	// (runTerminal's Splice). Only a tab with a stale deck gets here.
	if _, on := d.uniqueSession(); on {
		http.Error(w, "unique sessions are enabled for this deck: reload the page", http.StatusConflict)
		return
	}
	// Spliced code is about to run: for an opted-in code element, fill
	// {{user.*}} / {{header.*}} from the caller's session. The stashed
	// original keeps the raw tokens.
	if req.Placeholders {
		req.Content = d.expandDeckVars(req.Content)
		req.Content, _ = expandPlaceholders(req.Content, d.runVars(r, req.Vars))
	}
	rel, err := resolveAssetPath(req.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	root := d.st.AssetsRoot()

	original, readErr := root.ReadFile(rel)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		httpErr(w, readErr)
		return
	}

	// Stash once per path so restore always returns to the pre-modification state.
	d.snapMu.Lock()
	if _, stashed := d.snapshots[rel]; !stashed {
		// nil for missing file is fine — restore will delete the file then.
		if readErr == nil {
			cp := make([]byte, len(original))
			copy(cp, original)
			d.snapshots[rel] = cp
		} else {
			d.snapshots[rel] = nil
		}
	}
	d.snapMu.Unlock()

	newContent := splicedBytes(original, readErr == nil, req.Content, req.StartLine, req.Lines)

	if dir := filepath.Dir(rel); dir != "" && dir != "." {
		if err := root.MkdirAll(dir, 0755); err != nil {
			httpErr(w, err)
			return
		}
	}
	if err := root.WriteFile(rel, newContent, 0644); err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "bytes": len(newContent)})
}

// splicedBytes returns the file content after splicing content into it:
// with a line window (startLine 1-based, lines > 0) on an existing file only
// that range is replaced, otherwise content becomes the whole file.
func splicedBytes(original []byte, exists bool, content string, startLine, lines int) []byte {
	if startLine <= 0 || lines <= 0 || !exists {
		return []byte(content)
	}
	ls := strings.Split(string(original), "\n")
	start := min(max(startLine-1, 0), len(ls))
	end := min(start+lines, len(ls))
	replacement := strings.Split(content, "\n")
	out := make([]string, 0, len(ls)-(end-start)+len(replacement))
	out = append(out, ls[:start]...)
	out = append(out, replacement...)
	out = append(out, ls[end:]...)
	return []byte(strings.Join(out, "\n"))
}

// restoreCode writes the stashed original bytes back to a path and drops the
// stash entry. If no snapshot exists, returns 404. Confined to assets/.
func (d *deps) restoreCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	rel, err := resolveAssetPath(req.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	d.snapMu.Lock()
	original, ok := d.snapshots[rel]
	delete(d.snapshots, rel)
	d.snapMu.Unlock()
	if !ok {
		http.Error(w, "no snapshot", http.StatusNotFound)
		return
	}
	root := d.st.AssetsRoot()
	if original == nil {
		// File didn't exist pre-splice — restore by removing it.
		if err := root.Remove(rel); err != nil && !errors.Is(err, os.ErrNotExist) {
			httpErr(w, err)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "removed": true})
		return
	}
	if err := root.WriteFile(rel, original, 0644); err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "bytes": len(original)})
}

// ensureTmpRoot returns the /tmp/slides-<ID> dir that hosts every
// named-context terminal run. Mode is driven by deck.json's TempContext:
//
//   - Persistent (default): ID lives in deck.json and the same dir is reused
//     across server restarts. The first call allocates a fresh ULID, mkdirs
//     the dir, and writes the ID back to deck.json. Subsequent boots pick
//     that ID up and skip allocation. Not cleaned on Shutdown.
//   - Ephemeral: every boot picks a throwaway ULID, mkdirs it, and queues it
//     for removal on Shutdown via tmpDirs.
//
// If the deck setting flips between persistent and ephemeral while the
// server is running, the next call here re-aligns by dropping the cached
// root (without removing it from disk).
func (d *deps) ensureTmpRoot() (string, error) {
	deck, err := d.st.ReadDeck()
	if err != nil {
		return "", err
	}
	persistent := deck.TempContextPersistent()

	d.tmpMu.Lock()
	defer d.tmpMu.Unlock()

	if persistent {
		// Expected path is determined by the ID in deck.json (may be empty
		// if we haven't allocated yet).
		var expected string
		if deck.TempContext != nil && deck.TempContext.ID != "" {
			expected = filepath.Join(os.TempDir(), "slides-"+deck.TempContext.ID)
		}
		if d.tmpRoot != "" && d.tmpRootPersistent && expected != "" && d.tmpRoot == expected {
			// Still aligned; just make sure the dir is on disk (someone may
			// have wiped /tmp behind our back).
			if err := os.MkdirAll(expected, 0o755); err != nil {
				return "", err
			}
			return expected, nil
		}
		// Need to (re-)align. Drop the cached ref; we don't remove the dir
		// here — that's the reset endpoint's job.
		d.tmpRoot = ""
		d.tmpRootPersistent = false

		if expected == "" {
			id := store.NewID()
			expected = filepath.Join(os.TempDir(), "slides-"+id)
			if deck.TempContext == nil {
				deck.TempContext = &model.TempContext{Persistent: true}
			}
			deck.TempContext.ID = id
			if _, err := d.st.WriteDeck(deck); err != nil {
				return "", err
			}
			log.Printf("slides: allocated persistent tmp root for named contexts: %s (id stored in deck.json)", expected)
		} else {
			log.Printf("slides: reusing persistent tmp root for named contexts: %s", expected)
		}
		if err := os.MkdirAll(expected, 0o755); err != nil {
			return "", err
		}
		d.tmpRoot = expected
		d.tmpRootPersistent = true
		return expected, nil
	}

	// Ephemeral.
	if d.tmpRoot != "" && !d.tmpRootPersistent {
		return d.tmpRoot, nil
	}
	d.tmpRoot = ""
	d.tmpRootPersistent = false
	p := filepath.Join(os.TempDir(), "slides-"+store.NewID())
	if err := os.MkdirAll(p, 0o755); err != nil {
		return "", err
	}
	d.tmpRoot = p
	d.tmpRootPersistent = false
	d.tmpDirs = append(d.tmpDirs, p)
	log.Printf("slides: allocated ephemeral shared tmp root for named contexts: %s", p)
	return p, nil
}

// resetTempContext wipes the deck's persistent tmp root (if any) and allocates
// a fresh one, persisting the new ID into deck.json. Used to clear named
// context state without having to delete the dir by hand. Editor-only.
//
// When TempContext.Persistent is false on the deck, this just clears whatever
// ephemeral root the running process happens to be holding so the next run
// gets a brand-new throwaway dir.
func (d *deps) resetTempContext(w http.ResponseWriter, r *http.Request) {
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	persistent := deck.TempContextPersistent()

	d.tmpMu.Lock()
	oldPath := ""
	if deck.TempContext != nil && deck.TempContext.ID != "" {
		oldPath = filepath.Join(os.TempDir(), "slides-"+deck.TempContext.ID)
	}
	// Also wipe the cached ephemeral root if that's what we're holding; the
	// next ensureTmpRoot will allocate a new one. We don't RemoveAll it here
	// because shutdown already covers it (it's on d.tmpDirs).
	d.tmpRoot = ""
	d.tmpRootPersistent = false
	d.tmpMu.Unlock()

	// Wipe the persistent dir on disk before assigning a new ID. Best-effort:
	// if it doesn't exist (e.g. /tmp got cleared) that's fine.
	if oldPath != "" {
		_ = os.RemoveAll(oldPath)
	}

	resp := map[string]any{"ok": true, "persistent": persistent}
	if persistent {
		if deck.TempContext == nil {
			deck.TempContext = &model.TempContext{Persistent: true}
		}
		deck.TempContext.ID = store.NewID()
		newPath := filepath.Join(os.TempDir(), "slides-"+deck.TempContext.ID)
		if err := os.MkdirAll(newPath, 0o755); err != nil {
			httpErr(w, err)
			return
		}
		updated, err := d.st.WriteDeck(deck)
		if err != nil {
			httpErr(w, err)
			return
		}
		d.tmpMu.Lock()
		d.tmpRoot = newPath
		d.tmpRootPersistent = true
		d.tmpMu.Unlock()
		log.Printf("slides: reset persistent tmp root for named contexts: %s", newPath)
		resp["id"] = updated.TempContext.ID
		resp["path"] = newPath
		// Fan out so other editor tabs refresh their deck and pick up the
		// new ID without needing a manual reload.
		d.notifyDeck(r, "deck", "")
	} else {
		log.Printf("slides: reset ephemeral tmp root for named contexts (next run allocates a fresh dir)")
	}
	writeJSON(w, resp)
}

// clearHistory deletes all retained version snapshots for the deck (.history).
// Destructive and editor-gated. Current slides/deck are untouched.
func (d *deps) clearHistory(w http.ResponseWriter, _ *http.Request) {
	if err := d.st.ClearHistory(); err != nil {
		httpErr(w, err)
		return
	}
	log.Printf("slides: cleared version history")
	writeJSON(w, map[string]any{"ok": true})
}

// clearTerminalCache forgets all saved terminal-run output — both the on-disk
// cache and the in-memory copy — so terminals read as "nothing has run yet"
// until run again. Destructive and editor-gated.
func (d *deps) clearTerminalCache(w http.ResponseWriter, _ *http.Request) {
	if err := d.st.ClearTerminalRuns(); err != nil {
		httpErr(w, err)
		return
	}
	d.runMu.Lock()
	n := len(d.runs)
	d.runs = map[string]TerminalRun{}
	d.runMu.Unlock()
	log.Printf("slides: cleared terminal cache (%d run(s))", n)
	writeJSON(w, map[string]any{"ok": true, "cleared": n})
}

// validContextName allows only filename-safe characters so a context name
// can be used directly as a subdirectory under the shared tmp root.
func validContextName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == '-':
		default:
			return false
		}
	}
	// Reject "." and ".." since those have special meaning in path joins.
	if s == "." || s == ".." {
		return false
	}
	return true
}

// runTerminal executes a shell command and streams stdout+stderr to the client
// over Server-Sent Events. Each output line becomes a `data:` event; on exit
// the server emits an `event: done` frame with the exit code.
//
// SECURITY: this runs arbitrary shell on the host. The slides server is a
// local dev tool; do not expose it to untrusted networks.
func (d *deps) runTerminal(w http.ResponseWriter, r *http.Request) {
	// A client disconnecting mid-run can make the response writer panic on the
	// next write/flush. safeFlush handles the common flush case; this recover is
	// the backstop for any other write-after-close so one dropped viewer can
	// never take down the server for everyone else.
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("slides: terminal run aborted (client gone?): %v", rec)
		}
	}()
	var req struct {
		Command string `json:"command"`
		Prepare string `json:"prepare"` // setup; runs before Command, not streamed
		Cleanup string `json:"cleanup"` // teardown; runs after Command, not streamed
		Cwd     string `json:"cwd"`
		SlideID string `json:"slideId"`
		ElID    string `json:"elId"`
		UseTmp  bool   `json:"useTmp"`
		Context string `json:"context"`
		// Private marks a run as personal to the caller (the client sets it
		// when it spliced placeholder-bearing code first): its output is
		// neither broadcast to other tabs nor persisted.
		Private bool `json:"private"`
		// Placeholders: the terminal element opted into session
		// placeholders, so tokens in command/prepare/cleanup are expanded.
		Placeholders bool `json:"placeholders"`
		// Splice, when set, runs isolated: the assets folder holding Cwd and
		// Splice.Path is copied to a throwaway dir, the code is written into
		// the copy, and the run happens there. The shared assets file is never
		// touched, so concurrent runs (different admins, different values)
		// cannot see each other's code. Always private. Not with UseTmp.
		Splice *isolatedSplice `json:"splice"`
		// Vars: the caller's own session.* values (see placeholders.go).
		Vars map[string]string `json:"vars"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	// Expand {{user.*}} / {{header.*}} from the caller's own session, only
	// for opted-in terminals (literal braces stay literal otherwise). Any
	// token makes the run private: its output is specific to this admin.
	if req.Placeholders {
		vars := d.runVars(r, req.Vars)
		// Deck values are public, so they do not make the run private.
		req.Command = d.expandDeckVars(req.Command)
		req.Prepare = d.expandDeckVars(req.Prepare)
		req.Cleanup = d.expandDeckVars(req.Cleanup)
		var f1, f2, f3 bool
		req.Command, f1 = expandPlaceholders(req.Command, vars)
		req.Prepare, f2 = expandPlaceholders(req.Prepare, vars)
		req.Cleanup, f3 = expandPlaceholders(req.Cleanup, vars)
		req.Private = req.Private || f1 || f2 || f3
	}
	// Unique sessions: every run happens in the caller's own workspace and
	// is private. ws is nil when the deck doesn't enable them.
	ws, err := d.workspaceFor(r, true)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	if ws != nil {
		req.Private = true
		_ = ws.sync(d.st.AssetsRoot().FS()) // pull in author edits to assets/
	}
	if req.Splice != nil {
		if req.UseTmp && ws == nil {
			http.Error(w, "splice: not supported with useTmp", http.StatusBadRequest)
			return
		}
		req.Private = true
		if req.Splice.Placeholders {
			req.Splice.Content = d.expandDeckVars(req.Splice.Content)
			req.Splice.Content, _ = expandPlaceholders(req.Splice.Content, d.runVars(r, req.Vars))
		}
	}
	persistRun := d.persistRun
	if req.Private {
		persistRun = func(string, string, string, []TerminalLine, int) {}
	}
	if ws != nil {
		// The workspace keeps its own last run per terminal, so the output is
		// still there when this visitor comes back to the slide.
		persistRun = ws.saveRun
	}
	if strings.TrimSpace(req.Command) == "" {
		http.Error(w, "empty command", http.StatusBadRequest)
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	// Confine shell FS to either <deck>/assets or a fresh per-run tmp dir, via
	// os.Root; kernel rejects escapes. Dir is absolute (sh/v3 requires that)
	// but all built-in file ops go through root. External binaries (go, git,
	// sh, …) are spawned as normal OS processes that inherit workDir as cwd —
	// unless --bwrap is on, when they run inside a bubblewrap sandbox that
	// confines them to root as well (see sandbox_exec.go).
	var root *os.Root
	if req.UseTmp {
		var tmpPath string
		if req.Context != "" {
			if !validContextName(req.Context) {
				sseWrite(w, flusher, "error", "invalid context name (allowed: letters, digits, dot, dash, underscore; max 64 chars)")
				return
			}
			rootDir := ""
			if ws != nil {
				rootDir = ws.ctx // this identity's own named contexts
			} else if rootDir, err = d.ensureTmpRoot(); err != nil {
				sseWrite(w, flusher, "error", "tmp dir: "+err.Error())
				return
			}
			tmpPath = filepath.Join(rootDir, req.Context)
		} else {
			tmpPath = filepath.Join(os.TempDir(), "slides-"+store.NewID())
		}
		if err := os.MkdirAll(tmpPath, 0o755); err != nil {
			sseWrite(w, flusher, "error", "tmp dir: "+err.Error())
			return
		}
		r2, err := os.OpenRoot(tmpPath)
		if err != nil {
			if req.Context == "" {
				_ = os.RemoveAll(tmpPath)
			}
			sseWrite(w, flusher, "error", "tmp dir: "+err.Error())
			return
		}
		defer r2.Close()
		d.tmpMu.Lock()
		// Non-context dirs go on the cleanup list individually. Context dirs
		// live inside d.tmpRoot, which is already on the list, so we skip
		// them here to avoid duplicate RemoveAll on shutdown.
		if req.Context == "" {
			d.tmpDirs = append(d.tmpDirs, tmpPath)
		}
		if req.SlideID != "" && req.ElID != "" && ws == nil {
			d.tmpCurrent[req.SlideID+":"+req.ElID] = tmpPath
		}
		d.tmpMu.Unlock()
		if ws != nil && req.SlideID != "" && req.ElID != "" {
			ws.setCurrent(req.SlideID+":"+req.ElID, tmpPath)
		}
		log.Printf("slides: useTmp run slide=%s el=%s ctx=%q cwd=%s -> %s", req.SlideID, req.ElID, req.Context, req.Cwd, tmpPath)
		root = r2
	} else if ws != nil {
		root = ws.assets // the identity's own copy of assets/
	} else if req.Splice != nil {
		r2, cwd, err := d.isolatedRunDir(req.Cwd, req.Splice)
		if err != nil {
			sseWrite(w, flusher, "error", "isolated run: "+err.Error())
			return
		}
		defer func() {
			name := r2.Name()
			r2.Close()
			_ = os.RemoveAll(name)
		}()
		root, req.Cwd = r2, cwd
	} else {
		root = d.st.AssetsRoot()
	}
	// Unique session: spliced code goes into the workspace's assets copy
	// (where the shared flow would have written assets/) for this run only.
	if ws != nil && req.Splice != nil {
		restore, err := ws.spliceInto(req.Splice)
		if err != nil {
			sseWrite(w, flusher, "error", "splice: "+err.Error())
			return
		}
		defer restore()
	}
	workDir := root.Name()
	if req.Cwd != "" {
		clean := filepath.Clean(filepath.ToSlash(req.Cwd))
		if strings.HasPrefix(clean, "../") || clean == ".." || filepath.IsAbs(clean) {
			sseWrite(w, flusher, "error", "invalid cwd")
			return
		}
		// Stat through the root so dangling-symlink cwds get rejected.
		if clean != "." {
			if _, err := root.Stat(clean); err != nil {
				sseWrite(w, flusher, "error", "invalid cwd")
				return
			}
			workDir = filepath.Join(root.Name(), clean)
		}
	}

	// Capture for post-run persistence + live fan-out so other tabs see
	// in-progress output, not just the final reconciliation.
	var capMu sync.Mutex
	captured := make([]TerminalLine, 0, 64)
	live := req.SlideID != "" && req.ElID != "" && !req.Private
	// Lines for other tabs are batched: capture queues them and
	// flushLive broadcasts whatever is queued as one "lines" event. A
	// 10k-line burst becomes a few hundred frames per subscriber instead of
	// 10k (each its own marshal + flush, and enough to overflow the
	// subscriber channel and get dropped).
	var pendingLive []TerminalLine
	flushLive := func() {
		capMu.Lock()
		batch := pendingLive
		pendingLive = nil
		capMu.Unlock()
		if len(batch) > 0 {
			d.broadcast(TerminalEvent{Kind: "lines", SlideID: req.SlideID, ElID: req.ElID, Lines: batch, Context: req.Context})
		}
	}
	capture := func(stream, line string) {
		capMu.Lock()
		captured = append(captured, TerminalLine{Stream: stream, Text: line})
		if live {
			pendingLive = append(pendingLive, TerminalLine{Stream: stream, Text: line})
		}
		capMu.Unlock()
	}
	if live {
		d.broadcast(TerminalEvent{
			Kind:    "begin",
			SlideID: req.SlideID,
			ElID:    req.ElID,
			Ts:      time.Now().UnixMilli(),
			Context: req.Context,
		})
	}

	prog, err := syntax.NewParser().Parse(strings.NewReader(req.Command), "")
	if err != nil {
		sseWriteJSON(w, flusher, "stderr", map[string]string{"line": "parse error: " + err.Error()})
		capture("stderr", "parse error: "+err.Error())
		persistRun(req.SlideID, req.ElID, req.Context, captured, 2)
		sseWriteJSON(w, flusher, "done", map[string]int{"code": 2})
		return
	}

	// Line writers queue frames on w without flushing; the ticker below
	// flushes the runner's stream and broadcasts queued lines to other tabs
	// at most once per terminalStreamTick. stopTicker must run before this
	// handler writes to w on its own again (no lock is held there).
	var mu sync.Mutex
	stdoutW := newSSELineWriter(w, flusher, &mu, "stdout", capture)
	stderrW := newSSELineWriter(w, flusher, &mu, "stderr", capture)
	tickDone := make(chan struct{})
	tickStopped := make(chan struct{})
	go func() {
		defer close(tickStopped)
		t := time.NewTicker(terminalStreamTick)
		defer t.Stop()
		for {
			select {
			case <-tickDone:
				return
			case <-t.C:
				mu.Lock()
				if stdoutW.dirty || stderrW.dirty {
					stdoutW.dirty, stderrW.dirty = false, false
					safeFlush(flusher)
				}
				mu.Unlock()
				if live {
					flushLive()
				}
			}
		}
	}()
	tickerStopped := false
	stopTicker := func() {
		if tickerStopped {
			return
		}
		tickerStopped = true
		close(tickDone)
		<-tickStopped
	}
	defer stopTicker()

	// Prepare and Cleanup run on the SAME runner as Command (so a `cd`/`export`
	// in prepare is visible to the command), but their output is neither
	// streamed nor persisted. The gate below feeds the SSE line writers only
	// while the command phase is active; prepare/cleanup bytes are dropped.
	// This avoids re-applying interp options after Run (unsupported) — we wire
	// the gate in once at construction and just flip the flag between phases.
	var streaming atomic.Bool
	gate := func(dst io.Writer) io.Writer {
		return writerFunc(func(p []byte) (int, error) {
			if !streaming.Load() {
				return len(p), nil // discard prepare/cleanup output
			}
			return dst.Write(p)
		})
	}

	sandboxed := d.bwrap == "isolate" || d.bwrap == "net"
	envOpt := interp.Env(nil)
	if sandboxed {
		// A sandboxed shell must not inherit the server's environment:
		// slide scripts could read host tokens through shell builtins.
		envOpt = interp.Env(bwrapRunnerEnv())
	}
	runnerOpts := []interp.RunnerOption{
		interp.Dir(workDir),
		envOpt,
		interp.StdIO(nil, gate(stdoutW), gate(stderrW)),
		interp.OpenHandler(rootOpenHandler(root)),
		interp.StatHandler(rootStatHandler(root)),
		interp.ReadDirHandler2(rootReadDirHandler(root)),
	}
	if sandboxed {
		// --bwrap=isolate/net: every external command runs sandboxed;
		// --bwrap=net additionally allows external network access.
		runnerOpts = append(runnerOpts, interp.ExecHandlers(sandboxExecMiddleware(root.Name(), d.bwrap == "net", splitPaths(d.bwrapRO), splitPaths(d.bwrapRW))))
	}
	runner, err := interp.New(runnerOpts...)
	if err != nil {
		sseWriteJSON(w, flusher, "stderr", map[string]string{"line": "init error: " + err.Error()})
		capture("stderr", "init error: "+err.Error())
		persistRun(req.SlideID, req.ElID, req.Context, captured, 2)
		sseWriteJSON(w, flusher, "done", map[string]int{"code": 2})
		return
	}

	runCtx, stop := context.WithCancel(r.Context())
	defer stop()
	go func() {
		select {
		case <-d.shutdownCtx.Done():
			stop()
		case <-runCtx.Done():
		}
	}()

	// runAux parses and runs an auxiliary (prepare/cleanup) script on the shared
	// runner. Output is gated off, so nothing reaches the client or the persisted
	// run; parse/run failures are logged server-side, not surfaced to the viewer.
	runAux := func(ctx context.Context, label, script string) {
		if strings.TrimSpace(script) == "" {
			return
		}
		aux, perr := syntax.NewParser().Parse(strings.NewReader(script), "")
		if perr != nil {
			log.Printf("slides: terminal %s parse error slide=%s el=%s: %v", label, req.SlideID, req.ElID, perr)
			return
		}
		if rerr := runner.Run(ctx, aux); rerr != nil {
			log.Printf("slides: terminal %s slide=%s el=%s: %v", label, req.SlideID, req.ElID, rerr)
		}
	}

	// 1) Setup — same shell session, output discarded. Bounded by the client/
	// shutdown context like the command.
	runAux(runCtx, "prepare", req.Prepare)

	// 2) Command — the only streamed + persisted phase.
	streaming.Store(true)
	exitCode := 0
	runErr := runner.Run(runCtx, prog)
	// Partial last lines, then stop the ticker: from here on the handler
	// writes to w directly. The final queued lines go out before "run".
	stdoutW.flush()
	stderrW.flush()
	streaming.Store(false)
	stopTicker()
	safeFlush(flusher)
	if err := runErr; err != nil {
		var status interp.ExitStatus
		if errors.As(err, &status) {
			exitCode = int(status)
		} else {
			exitCode = 1
			sseWriteJSON(w, flusher, "stderr", map[string]string{"line": err.Error()})
			capture("stderr", err.Error())
		}
	}
	if live {
		flushLive()
	}
	persistRun(req.SlideID, req.ElID, req.Context, captured, exitCode)

	// 3) Teardown — same shell session, output discarded. Runs even if the
	// command failed or the client already disconnected (runCtx is cancelled on
	// disconnect, so cleanup gets its own context derived from shutdown), so a
	// terminal that mutates a shared context can reliably undo itself. Bounded by
	// a timeout so a hung teardown can't pin the request open forever.
	cleanupCtx, cleanupCancel := context.WithTimeout(d.shutdownCtx, terminalCleanupTimeout)
	defer cleanupCancel()
	runAux(cleanupCtx, "cleanup", req.Cleanup)

	sseWriteJSON(w, flusher, "done", map[string]int{"code": exitCode})
}

// terminalCleanupTimeout bounds a terminal element's cleanup script. Cleanup
// runs detached from the client request (so a disconnect doesn't skip teardown),
// so it needs its own ceiling; it is still cancelled early on server shutdown.
const terminalCleanupTimeout = 2 * time.Minute

// terminalStreamTick is how often a running terminal's output is flushed to
// the runner and broadcast to other tabs. ~40 updates/s reads as live while
// collapsing line bursts into a handful of frames.
const terminalStreamTick = 25 * time.Millisecond

// writerFunc adapts a function to io.Writer.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// readTerminalFile resolves a path under the most recent useTmp run for the
// given (slide, terminal-element) pair and returns its bytes. Returns
// os.ErrNotExist if no run has happened yet or the file isn't there. Path is
// validated and read through an os.Root so symlink escapes and "../" are
// rejected by the kernel.
func (d *deps) readTerminalFile(slideID, terminalElID, path string) ([]byte, error) {
	d.tmpMu.Lock()
	tmpPath := d.tmpCurrent[slideID+":"+terminalElID]
	d.tmpMu.Unlock()
	if tmpPath == "" {
		return nil, os.ErrNotExist
	}
	clean := filepath.ToSlash(filepath.Clean(path))
	if clean == "" || clean == "." || clean == ".." ||
		strings.HasPrefix(clean, "../") || filepath.IsAbs(clean) {
		return nil, fs.ErrInvalid
	}
	// Cached os.Root: same kernel-enforced confinement as a per-request
	// OpenRoot, without a fresh openat/close on every render/poll tick.
	return d.tmpRoots.readFile(tmpPath, clean)
}

// readTerminalRun is the render-side bridge into the in-memory runs cache.
// Returns the latest captured run for (slideID, elID) in the render package's
// neutral shape so render/ doesn't need to import handlers.
func (d *deps) readTerminalRun(slideID, elID string) (model.TerminalRunOutput, bool) {
	if slideID == "" || elID == "" {
		return model.TerminalRunOutput{}, false
	}
	d.runMu.RLock()
	run, ok := d.runs[slideID+":"+elID]
	d.runMu.RUnlock()
	if !ok {
		return model.TerminalRunOutput{}, false
	}
	out := model.TerminalRunOutput{Exit: run.Exit, Lines: make([]model.TerminalRunLine, len(run.Lines))}
	for i, ln := range run.Lines {
		out.Lines[i] = model.TerminalRunLine{Stream: ln.Stream, Text: ln.Text, Color: ln.Color}
	}
	return out, true
}

// readContextFile resolves a path under the named shared tmp context (created
// by useTmp+context terminal runs) and returns its bytes. Returns
// os.ErrNotExist when no run has populated the context yet. Path safety is
// enforced via os.Root the same way readTerminalFile is.
func (d *deps) readContextFile(context, path string) ([]byte, error) {
	if !validContextName(context) {
		return nil, fs.ErrInvalid
	}
	d.tmpMu.Lock()
	root := d.tmpRoot
	d.tmpMu.Unlock()
	if root == "" {
		return nil, os.ErrNotExist
	}
	ctxPath := filepath.Join(root, context)
	clean := filepath.ToSlash(filepath.Clean(path))
	if clean == "" || clean == "." || clean == ".." ||
		strings.HasPrefix(clean, "../") || filepath.IsAbs(clean) {
		return nil, fs.ErrInvalid
	}
	return d.tmpRoots.readFile(ctxPath, clean)
}

// getContextFile is the HTTP face of readContextFile. Viewer-gated so any
// audience tab can fetch the file when a fromContext code element refreshes.
func (d *deps) getContextFile(w http.ResponseWriter, r *http.Request) {
	context := r.URL.Query().Get("context")
	path := r.URL.Query().Get("path")
	if context == "" || path == "" {
		http.Error(w, "missing context or path", http.StatusBadRequest)
		return
	}
	var b []byte
	var err error
	if ws, on := d.readWorkspace(r); on {
		b, err = d.readUnder(ws.contextDir(context), path)
	} else {
		b, err = d.readContextFile(context, path)
	}
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

// getTerminalFile is the HTTP face of readTerminalFile. Public (viewer-gated)
// because dynamic code elements pointing at a terminal need to refresh as the
// audience watches a run finish. Returns 404 when the tmp dir doesn't exist
// yet (i.e. before the first run), letting the client display empty content.
func (d *deps) getTerminalFile(w http.ResponseWriter, r *http.Request) {
	slideID := r.URL.Query().Get("slideId")
	terminalElID := r.URL.Query().Get("terminalElId")
	path := r.URL.Query().Get("path")
	if slideID == "" || terminalElID == "" || path == "" {
		http.Error(w, "missing slideId, terminalElId, or path", http.StatusBadRequest)
		return
	}
	var b []byte
	var err error
	if ws, on := d.readWorkspace(r); on {
		b, err = d.readUnder(ws.terminalDir(slideID, terminalElID), path)
	} else {
		b, err = d.readTerminalFile(slideID, terminalElID, path)
	}
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}

// dynamicFile is one entry in a tmp/context directory listing. Shape mirrors
// /api/assets closely enough that the editor's asset picker can render it: Name
// is the path relative to the listing root, with directories suffixed "/".
type dynamicFile struct {
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"modTime"`
	IsImage bool   `json:"isImage"`
}

// maxDynamicFiles bounds how many entries a tmp/context listing returns. Unlike
// the curated assets dir, these roots hold the output of arbitrary terminal
// commands (build caches, clones, node_modules…), so an unbounded walk could be
// huge. The walk stops once the cap is hit; authors who need a deeper file just
// type its path by hand.
const maxDynamicFiles = 5000

// listRootFiles lists the tree under dir through an os.Root — so symlink
// escapes and "../" are kernel-rejected the same way readTerminalFile /
// readContextFile are — returning files and directories flattened with slash
// separators (dirs suffixed "/"). A missing dir is reported as an empty
// listing, not an error: tmp roots don't exist until the first run populates
// them.
//
// The traversal is breadth-first on purpose. A depth-first walk that simply
// stops at maxDynamicFiles can be entirely consumed by one early, enormous
// subtree (a .git or node_modules dir sorts ahead of everything), so its
// sibling top-level entries never get listed and the picker's root view comes
// up missing the very dirs the author wants. Breadth-first guarantees every
// shallow entry is captured before the cap bites; truncation then only ever
// drops the deepest leaves, never a root-level sibling.
func listRootFiles(dir string) ([]dynamicFile, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []dynamicFile{}, nil
		}
		return nil, err
	}
	defer root.Close()
	fsys := root.FS()

	out := []dynamicFile{}
	queue := []string{"."}
	for len(queue) > 0 && len(out) < maxDynamicFiles {
		cur := queue[0]
		queue = queue[1:]
		entries, err := fs.ReadDir(fsys, cur)
		if err != nil {
			// Unreadable dir (perms, races): skip its contents, keep going.
			continue
		}
		for _, e := range entries {
			if len(out) >= maxDynamicFiles {
				break
			}
			rel := e.Name()
			if cur != "." {
				rel = cur + "/" + e.Name()
			}
			rel = filepath.ToSlash(rel)
			name := rel
			if e.IsDir() {
				name += "/"
				queue = append(queue, rel) // descend later, after this level
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			out = append(out, dynamicFile{
				Name:    name,
				Size:    info.Size(),
				ModTime: info.ModTime().Unix(),
				IsImage: isImageExt(e.Name()),
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// listTerminalFiles lists the files produced by the most recent useTmp run for
// the given (slide, terminal-element) pair. The HTTP face of the same tmp dir
// readTerminalFile reads from; powers the editor's "Browse…" picker for code
// elements bound to a terminal. Returns an empty list (not 404) before the
// first run so the picker can say "nothing here yet" rather than erroring.
func (d *deps) listTerminalFiles(w http.ResponseWriter, r *http.Request) {
	slideID := r.URL.Query().Get("slideId")
	terminalElID := r.URL.Query().Get("terminalElId")
	if slideID == "" || terminalElID == "" {
		http.Error(w, "missing slideId or terminalElId", http.StatusBadRequest)
		return
	}
	var tmpPath string
	if ws, on := d.readWorkspace(r); on {
		tmpPath = ws.terminalDir(slideID, terminalElID)
	} else {
		d.tmpMu.Lock()
		tmpPath = d.tmpCurrent[slideID+":"+terminalElID]
		d.tmpMu.Unlock()
	}
	if tmpPath == "" {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, []dynamicFile{})
		return
	}
	out, err := listRootFiles(tmpPath)
	if err != nil {
		httpErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, out)
}

// listContextFiles lists the files under a named shared tmp context. Companion
// to readContextFile / the "Browse…" picker for fromContext code elements.
func (d *deps) listContextFiles(w http.ResponseWriter, r *http.Request) {
	context := r.URL.Query().Get("context")
	if !validContextName(context) {
		http.Error(w, "invalid context", http.StatusBadRequest)
		return
	}
	root := d.contextRootForList()
	if ws, on := d.readWorkspace(r); on {
		root = ""
		if ws != nil {
			root = ws.ctx
		}
	}
	if root == "" {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, []dynamicFile{})
		return
	}
	out, err := listRootFiles(filepath.Join(root, context))
	if err != nil {
		httpErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, out)
}

// contextRootForList resolves the shared tmp root for a read-only listing
// without the allocate-and-persist side effects of ensureTmpRoot. If a root is
// already cached this session it's used directly; otherwise, for a persistent
// context, the path is derived from the ID in deck.json so files survive a
// server restart and stay browsable (listRootFiles tolerates it not existing).
// Returns "" when nothing is resolvable yet (ephemeral context, no run).
func (d *deps) contextRootForList() string {
	d.tmpMu.Lock()
	root := d.tmpRoot
	d.tmpMu.Unlock()
	if root != "" {
		return root
	}
	deck, err := d.st.ReadDeck()
	if err != nil || !deck.TempContextPersistent() ||
		deck.TempContext == nil || deck.TempContext.ID == "" {
		return ""
	}
	return filepath.Join(os.TempDir(), "slides-"+deck.TempContext.ID)
}

// persistRun stores the most recent completed run in the in-memory cache and
// notifies every SSE subscriber so other viewers can replay it. Skips when no
// slide/element id was provided (e.g. editor "Test run" — local-only).
func (d *deps) persistRun(slideID, elID, context string, lines []TerminalLine, exit int) {
	if slideID == "" || elID == "" {
		return
	}
	run := TerminalRun{
		SlideID: slideID,
		ElID:    elID,
		Lines:   append([]TerminalLine(nil), lines...),
		Exit:    exit,
		Ts:      time.Now().UnixMilli(),
	}
	key := slideID + ":" + elID
	d.runMu.Lock()
	d.runs[key] = run
	d.runMu.Unlock()
	// Persist so the output survives a server restart (best-effort — a failed
	// write only costs the cached copy, the live run already streamed out).
	if err := d.st.SaveTerminalRun(slideID, elID, run); err != nil {
		log.Printf("terminal runs cache: save %s: %v", key, err)
	}
	d.broadcast(TerminalEvent{Kind: "run", SlideID: slideID, ElID: elID, Ts: run.Ts, Context: context})
}

// loadCachedRuns repopulates the in-memory run cache from <deck>/.cache on
// startup, so terminal output that other tabs/users were seeing survives a
// server restart. Re-keys each entry by the slide/element ids inside the
// payload (authoritative over the filename). Called once during Register before
// the server serves requests, so no lock is needed.
func (d *deps) loadCachedRuns() {
	blobs, err := d.st.LoadTerminalRuns()
	if err != nil {
		log.Printf("terminal runs cache: load: %v", err)
		return
	}
	for _, b := range blobs {
		var run TerminalRun
		if err := json.Unmarshal(b, &run); err != nil {
			log.Printf("terminal runs cache: skip bad entry: %v", err)
			continue
		}
		if run.SlideID == "" || run.ElID == "" {
			continue
		}
		d.runs[run.SlideID+":"+run.ElID] = run
	}
	if n := len(d.runs); n > 0 {
		log.Printf("terminal runs cache: restored %d run(s)", n)
	}
}

// forgetSlideRuns drops every cached terminal run belonging to a slide, in
// memory and on disk. Called when the slide is deleted so its output doesn't
// linger as an orphan after the slide is gone.
func (d *deps) forgetSlideRuns(slideID string) {
	prefix := slideID + ":"
	d.runMu.Lock()
	for k := range d.runs {
		if strings.HasPrefix(k, prefix) {
			delete(d.runs, k)
		}
	}
	d.runMu.Unlock()
	if err := d.st.DeleteTerminalRunsForSlide(slideID); err != nil {
		log.Printf("terminal runs cache: purge slide %s: %v", slideID, err)
	}
}

func (d *deps) broadcast(ev TerminalEvent) {
	kind := ev.Kind
	if kind == "" {
		kind = "run"
	}
	frame := sseFrame(kind, ev)
	if frame == nil {
		return
	}
	d.subMu.Lock()
	defer d.subMu.Unlock()
	for ch := range d.subscribers {
		select {
		case ch <- frame:
		default:
			// Drop on slow consumer; they can poll /api/terminal/output.
		}
	}
}

// getTerminalOutput returns the most recent cached run for one terminal,
// or JSON null if nothing is cached. Public read endpoint; viewers call this
// both on slide entry and after an SSE event to materialize the latest output.
//
// A cache miss is not "not found" — the endpoint exists and the answer is
// well-defined ("nothing has run yet"). Returning 200 null avoids intermediate
// proxies that rewrite 4xx into custom error pages (e.g. an HAProxy
// `http-response return status 503 if status 404` policy) from masking the
// legitimate empty state.
func (d *deps) getTerminalOutput(w http.ResponseWriter, r *http.Request) {
	slideID := r.URL.Query().Get("slide")
	elID := r.URL.Query().Get("el")
	if slideID == "" || elID == "" {
		http.Error(w, "slide and el required", http.StatusBadRequest)
		return
	}
	// Unique sessions: runs are private, so there is no shared replay; an
	// old shared run from before the setting was enabled must not leak in.
	if _, on := d.uniqueSession(); on {
		// Only the caller's own workspace is replayed, never another visitor's.
		if ws, err := d.workspaceFor(r, false); err == nil && ws != nil {
			if run, ok := ws.loadRun(slideID, elID); ok {
				writeJSON(w, run)
				return
			}
		}
		writeJSON(w, nil)
		return
	}
	d.runMu.RLock()
	run, ok := d.runs[slideID+":"+elID]
	d.runMu.RUnlock()
	if !ok {
		writeJSON(w, nil)
		return
	}
	writeJSON(w, run)
}

// terminalEvents is an SSE stream of {slideId, elId, ts} pings — one frame per
// completed run. Clients fetch /api/terminal/output to get the full payload.
// Public read endpoint.
func (d *deps) terminalEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	release, sseOK := d.acquireSSESlot(w, r)
	if !sseOK {
		return
	}
	defer release()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := make(chan []byte, 16)
	d.subMu.Lock()
	d.subscribers[ch] = struct{}{}
	d.subMu.Unlock()
	defer func() {
		d.subMu.Lock()
		delete(d.subscribers, ch)
		d.subMu.Unlock()
	}()

	// Heartbeat so the client knows the connection is live.
	fmt.Fprintf(w, ": connected\n\n")
	flusher.Flush()

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-d.shutdownCtx.Done():
			return
		case <-ticker.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case frame, ok := <-ch:
			if !ok {
				return
			}
			w.Write(frame)
			flusher.Flush()
		}
	}
}

// gotoSlide accepts a {"index": n} body from an authenticated viewer and
// fans the navigation out to every connected viewer through slideEvents,
// so a presenter driving one tab moves every audience tab in lockstep.
func (d *deps) gotoSlide(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Index int    `json:"index"`
		Step  int    `json:"step"`
		Blank bool   `json:"blank"`
		From  string `json:"from"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	if len(req.From) > 64 {
		req.From = ""
	}
	if req.Index < 0 {
		http.Error(w, "negative index", http.StatusBadRequest)
		return
	}
	if req.Step < 0 {
		req.Step = 0
	}
	ev := SlideEvent{Index: req.Index, Step: req.Step, Blank: req.Blank, Ts: time.Now().UnixMilli(), From: req.From}
	scope := d.slideScope(r)
	d.lastSlideEvMu.Lock()
	d.lastSlideEv[scope] = &ev
	d.lastSlideEvMu.Unlock()
	d.broadcastSlide(scope, ev)
	w.WriteHeader(http.StatusNoContent)
}

// slideCurrentState returns the last broadcast slide+step state so that
// late-joining viewers can catch up without waiting for the next goto event.
func (d *deps) slideCurrentState(w http.ResponseWriter, r *http.Request) {
	d.lastSlideEvMu.RLock()
	ev := d.lastSlideEv[d.slideScope(r)]
	d.lastSlideEvMu.RUnlock()
	w.Header().Set("Content-Type", "application/json")
	if ev == nil {
		w.Write([]byte(`{"slide":0,"step":0}`))
		return
	}
	b, _ := json.Marshal(struct {
		Slide int  `json:"slide"`
		Step  int  `json:"step"`
		Blank bool `json:"blank,omitempty"`
	}{Slide: ev.Index, Step: ev.Step, Blank: ev.Blank})
	w.Write(b)
}

// slideScope names who shares slide positions with the caller: everybody,
// or with unique sessions only the caller's own tabs. Visitors of such a
// deck each work at their own pace and must not move each other.
func (d *deps) slideScope(r *http.Request) string {
	cfg, on := d.uniqueSession()
	if !on {
		return ""
	}
	key, err := d.workspaceKey(r, cfg)
	if err != nil {
		return "?"
	}
	return key
}

func (d *deps) broadcastSlide(scope string, ev SlideEvent) {
	frame := sseFrame("goto", ev)
	if frame == nil {
		return
	}
	d.slideSubMu.Lock()
	defer d.slideSubMu.Unlock()
	for ch, sub := range d.slideSubs {
		if sub != scope {
			continue
		}
		select {
		case ch <- frame:
		default:
		}
	}
}

// slideEvents is an SSE stream of slide-navigation pings. Public read endpoint
// — any viewer (admin or not) follows whichever index was last broadcast.
func (d *deps) slideEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	release, sseOK := d.acquireSSESlot(w, r)
	if !sseOK {
		return
	}
	defer release()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := make(chan []byte, 16)
	d.slideSubMu.Lock()
	d.slideSubs[ch] = d.slideScope(r)
	d.slideSubMu.Unlock()
	defer func() {
		d.slideSubMu.Lock()
		delete(d.slideSubs, ch)
		d.slideSubMu.Unlock()
	}()

	fmt.Fprintf(w, ": connected\n\n")
	flusher.Flush()

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-d.shutdownCtx.Done():
			return
		case <-ticker.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case frame, ok := <-ch:
			if !ok {
				return
			}
			w.Write(frame)
			flusher.Flush()
		}
	}
}

// notifyDeck broadcasts a deck-mutation ping to every subscriber. Origin is
// taken from the X-Slides-Origin header so the originating tab can suppress
// its own echo.
func (d *deps) notifyDeck(r *http.Request, kind, slideID string) {
	d.broadcastDeck(DeckEvent{
		Kind:    kind,
		SlideID: slideID,
		Origin:  r.Header.Get("X-Slides-Origin"),
		Ts:      time.Now().UnixMilli(),
	})
}

func (d *deps) broadcastDeck(ev DeckEvent) {
	frame := sseFrame("deck", ev)
	if frame == nil {
		return
	}
	d.deckSubMu.Lock()
	defer d.deckSubMu.Unlock()
	for ch := range d.deckSubs {
		select {
		case ch <- frame:
		default:
		}
	}
}

// deckEvents is an SSE stream of deck-mutation pings. Public read endpoint —
// every viewer/editor follows along.
func (d *deps) deckEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	release, sseOK := d.acquireSSESlot(w, r)
	if !sseOK {
		return
	}
	defer release()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := make(chan []byte, 32)
	d.deckSubMu.Lock()
	d.deckSubs[ch] = struct{}{}
	d.deckSubMu.Unlock()
	defer func() {
		d.deckSubMu.Lock()
		delete(d.deckSubs, ch)
		d.deckSubMu.Unlock()
	}()

	fmt.Fprintf(w, ": connected\n\n")
	flusher.Flush()

	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-d.shutdownCtx.Done():
			return
		case <-ticker.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case frame, ok := <-ch:
			if !ok {
				return
			}
			w.Write(frame)
			flusher.Flush()
		}
	}
}

// sseLineWriter buffers writes from the interpreter and emits one SSE event
// per newline-delimited line. The mutex is shared between stdout and stderr
// writers so SSE frames don't interleave on the wire.
type sseLineWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
	mu      *sync.Mutex
	stream  string
	buf     []byte
	capture func(stream, line string) // optional: invoked for each emitted line
	dirty   bool                      // frames written since the last flush; guarded by mu
}

func newSSELineWriter(w http.ResponseWriter, f http.Flusher, mu *sync.Mutex, stream string, capture func(stream, line string)) *sseLineWriter {
	return &sseLineWriter{w: w, flusher: f, mu: mu, stream: stream, capture: capture}
}

func (s *sseLineWriter) Write(p []byte) (int, error) {
	s.buf = append(s.buf, p...)
	for {
		i := -1
		for j, b := range s.buf {
			if b == '\n' {
				i = j
				break
			}
		}
		if i < 0 {
			break
		}
		line := string(s.buf[:i])
		s.buf = s.buf[i+1:]
		s.emit(line)
	}
	return len(p), nil
}

func (s *sseLineWriter) flush() {
	if len(s.buf) == 0 {
		return
	}
	line := string(s.buf)
	s.buf = s.buf[:0]
	s.emit(line)
}

// emit writes one frame without flushing; the owner flushes on a tick.
func (s *sseLineWriter) emit(line string) {
	b, err := json.Marshal(map[string]string{"line": line})
	s.mu.Lock()
	if err == nil {
		_, _ = s.w.Write(sseFrameBytes(s.stream, b))
		s.dirty = true
	}
	s.mu.Unlock()
	if s.capture != nil {
		s.capture(s.stream, line)
	}
}

// safeFlush flushes f but swallows the panic the net/http response writer can
// raise once the client connection is torn down (a nil internal bufio.Writer →
// SIGSEGV). Without this guard a viewer closing its tab mid terminal-run would
// crash the whole server. Returns false if the connection looks dead so callers
// can stop writing.
func safeFlush(f http.Flusher) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	f.Flush()
	return true
}

func sseWrite(w http.ResponseWriter, f http.Flusher, event, data string) {
	if event != "" {
		fmt.Fprintf(w, "event: %s\n", event)
	}
	for _, line := range strings.Split(data, "\n") {
		fmt.Fprintf(w, "data: %s\n", line)
	}
	fmt.Fprint(w, "\n")
	safeFlush(f)
}

// sseFrame serializes payload once into a complete SSE frame —
// "event: <event>\ndata: <json>\n\n" — so broadcast paths marshal per event
// rather than per subscriber and the fan-out loops just write bytes.
// Returns nil when the payload can't marshal (never for the event structs
// used here; the check is belt and braces).
func sseFrame(event string, payload any) []byte {
	b, err := json.Marshal(payload)
	if err != nil {
		return nil
	}
	return sseFrameBytes(event, b)
}

// sseFrameBytes wraps already-marshalled JSON as an SSE frame.
func sseFrameBytes(event string, b []byte) []byte {
	buf := make([]byte, 0, len("event: \ndata: \n\n")+len(event)+len(b))
	buf = append(buf, "event: "...)
	buf = append(buf, event...)
	buf = append(buf, "\ndata: "...)
	buf = append(buf, b...)
	buf = append(buf, "\n\n"...)
	return buf
}

func sseWriteJSON(w http.ResponseWriter, f http.Flusher, event string, payload any) {
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	if event != "" {
		fmt.Fprintf(w, "event: %s\n", event)
	}
	fmt.Fprintf(w, "data: %s\n\n", b)
	safeFlush(f)
}

func (d *deps) renderSlide(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	sl, err := d.st.ReadSlide(id)
	if err != nil {
		httpErr(w, err)
		return
	}
	// live=1 keeps actions intact for runtime animations; default collapses
	// to end-state for thumbnails and print.
	mode := "print"
	if r.URL.Query().Get("live") == "1" {
		mode = "live"
	}
	// Caching policy:
	//   - mode=live: served to the viewer and mixes in tmp-dir content + the
	//     latest terminal-run output, neither of which bumps sl.Version. ETag
	//     would silently serve stale HTML after a terminal run, so we mark
	//     no-store and skip the ETag entirely.
	//   - mode=print (thumbnails for the menu overlay): we still bake the
	//     same dynamic content, but thumbnails are tiny previews where a
	//     slightly-stale paint is fine and the deck-wide menu open fires
	//     N parallel requests where 304s pay off. Keep ETag here.
	if mode == "live" {
		w.Header().Set("Cache-Control", "no-store")
	} else {
		// Deck.Version captures theme changes that affect HTML beyond sl.Version.
		tag := fmt.Sprintf("s-%s-v%d-d%d-%s", sl.ID, sl.Version, deck.Version, mode)
		if writeETagIfMatch(w, r, tag) {
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	deck.TmpFileReader = d.readTerminalFile
	deck.TmpContextReader = d.readContextFile
	deck.TerminalRunReader = d.readTerminalRun
	deck.TakePoster = d.takePoster
	if mode == "live" {
		render.WriteSlide(w, deck, sl)
		return
	}
	render.WriteSlideForPrint(w, deck, sl)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	_ = enc.Encode(v)
}

// Per-endpoint request-body size limits. Anything larger is short-circuited
// by http.MaxBytesReader before the JSON decoder allocates, so a malicious
// client can't OOM the server with a 10 GB body.
//
// Sized in three buckets:
//   - small:  control-plane and reference-only payloads (auth, ids, splice
//     coords, presence, slide-goto, terminal command). 64 KiB is
//     plenty for any of these.
//   - large:  slide / deck JSON and code-file content. 4 MiB easily fits a
//     dense slide with hundreds of elements or a multi-thousand-line
//     code file; legitimate use never reaches it.
//   - upload: multipart asset uploads (images, audio, video). Already capped
//     via ParseMultipartForm; same cap reused here for consistency.
const (
	maxBodySmall  int64 = 64 << 10 // 64 KiB
	maxBodyLarge  int64 = 4 << 20  // 4 MiB
	maxBodyUpload int64 = 64 << 20 // 64 MiB
)

// decodeJSON wraps r.Body with http.MaxBytesReader, then decodes into out.
// Returns true on success. On failure it has already written an HTTP error
// (400 for malformed JSON, 413 for over-limit) — caller just returns.
//
// Use this instead of bare `json.NewDecoder(r.Body).Decode(...)` so the
// request body has a hard size cap and a single, consistent error path.
func decodeJSON(w http.ResponseWriter, r *http.Request, max int64, out any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, max)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(out); err != nil {
		// MaxBytesReader sets *http.MaxBytesError when the cap is hit.
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return false
		}
		http.Error(w, "bad json", http.StatusBadRequest)
		return false
	}
	return true
}

// etagEpoch is unique per server process; see writeETagIfMatch.
var etagEpoch = strconv.FormatInt(time.Now().UnixNano(), 36)

// writeETagIfMatch sets w's ETag header and short-circuits with 304 Not
// Modified when the client's If-None-Match header contains the same
// tag (or "*"). The caller passes the *unquoted* tag value (e.g.
// "v42-live"); we wrap it in RFC-7232 double quotes here so callers
// don't need to think about syntax.
//
// Returns true if a 304 was written — caller should return immediately.
// Returns false otherwise — caller proceeds with the full response;
// the ETag header is set so a subsequent request can hit the 304 path.
//
// Every tag carries etagEpoch, so a server restart invalidates them all.
// Most tags derive from a version number, which only means "unchanged" while
// one process owns the files: the deck files can be rewritten while the server
// is stopped without the version moving, and a version-only tag would then
// have browsers keep serving their pre-restart copy (a reload doesn't help:
// the page's own fetches still revalidate and get a 304).
//
// Caveat for slides with dynamic code elements: the tag is derived
// from the slide's `Version`, which doesn't change when the referenced
// on-disk asset is rewritten. A force-reload (Cmd/Ctrl-Shift-R)
// bypasses If-None-Match and is the documented escape hatch.
func writeETagIfMatch(w http.ResponseWriter, r *http.Request, tag string) bool {
	quoted := `"` + etagEpoch + "-" + tag + `"`
	w.Header().Set("ETag", quoted)
	inm := r.Header.Get("If-None-Match")
	if inm == "" {
		return false
	}
	// If-None-Match: "tag1", W/"tag2", "tag3"  or  *
	for _, candidate := range strings.Split(inm, ",") {
		candidate = strings.TrimSpace(candidate)
		// Accept weak validators: bodies are still bit-identical.
		candidate = strings.TrimPrefix(candidate, "W/")
		if candidate == "*" || candidate == quoted {
			w.WriteHeader(http.StatusNotModified)
			return true
		}
	}
	return false
}

// parseIfMatch reads the optional If-Match header as a base-10 version number.
// 0 means "no header / unparseable" → caller should fall back to an
// unconditional write so legacy clients without versioning still work.
func parseIfMatch(r *http.Request) int64 {
	raw := strings.TrimSpace(r.Header.Get("If-Match"))
	if raw == "" {
		return 0
	}
	// Accept both bare and quoted ints (RFC 7232 ETag form).
	raw = strings.Trim(raw, `"`)
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

// encodeConflictReport packs a ConflictReport into a single header-safe
// string. Format: "el=id1,id2;fields=title,notes;slides=ID1,ID2;deckFields=author".
// Sections without entries are omitted; the parser on the client side splits
// on ';' then '=' then ','.
func encodeConflictReport(r store.ConflictReport) string {
	var parts []string
	if len(r.ElementIDs) > 0 {
		parts = append(parts, "el="+strings.Join(r.ElementIDs, ","))
	}
	if len(r.Fields) > 0 {
		parts = append(parts, "fields="+strings.Join(r.Fields, ","))
	}
	if len(r.SlideIDs) > 0 {
		parts = append(parts, "slides="+strings.Join(r.SlideIDs, ","))
	}
	if len(r.DeckFields) > 0 {
		parts = append(parts, "deckFields="+strings.Join(r.DeckFields, ","))
	}
	return strings.Join(parts, ";")
}

// newErrID returns a short opaque token used to correlate a server-side
// log entry with the message returned to the client. 8 hex chars (32 bits)
// is plenty for a local-tool deployment where collisions inside a single
// log file are vanishingly unlikely. crypto/rand is overkill for this but
// it's already imported and the cost is negligible.
func newErrID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Fall back to ns clock on broken /dev/urandom.
		return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(b[:])
}

// httpErr maps an internal error to an HTTP response. ErrNotFound is
// surfaced as a plain 404 (it carries no sensitive detail). Everything
// else is logged in full server-side under an opaque error ID; the client
// gets a generic 500 with that ID so a user can quote it when reporting
// an issue without us leaking filesystem paths, permission bits, or
// "file does not exist" vs. "permission denied" distinctions.
func httpErr(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	id := newErrID()
	log.Printf("err [%s]: %v", id, err)
	http.Error(w, "internal error (id: "+id+")", http.StatusInternalServerError)
}

// httpErrCode is the same idea as httpErr but for cases where the caller
// already knows the status code and wants a custom user-facing summary.
// The full err is logged with an opaque ID; the client receives
// "<msg> (id: <id>)".
func httpErrCode(w http.ResponseWriter, err error, status int, msg string) {
	id := newErrID()
	log.Printf("err [%s] %d %s: %v", id, status, msg, err)
	http.Error(w, msg+" (id: "+id+")", status)
}

// Replacers hoisted to package scope so the print path doesn't rebuild
// them on every render. customCSSReplacer mirrors render.customCSSReplacer
// (kept local to avoid exporting render internals); htmlEscapeReplacer
// powers htmlEscape, which the print path calls ~once per template marker.
var (
	customCSSReplacer  = strings.NewReplacer(`"`, "", `<`, "", `>`, "")
	htmlEscapeReplacer = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
)

func htmlEscape(s string) string {
	return htmlEscapeReplacer.Replace(s)
}

var (
	markerOpen  = []byte("<!--")
	markerClose = []byte("-->")
)

// writePrintTemplate walks tmpl once, streaming the result to w. For each
// <!--KEY--> marker it calls substitute(key, w); substitute returns true
// if it handled the marker (and wrote its replacement to w). If false the
// original comment is written verbatim so real HTML comments in the
// template survive untouched. Replaces a chain of strings.ReplaceAll
// calls that each allocated a fresh copy of the full template.
//
// The writer-form callback (vs returning a string) lets a marker like
// SLIDES stream its body directly through w without first materialising
// it as one giant string.
func writePrintTemplate(w io.Writer, tmpl []byte, substitute func(key string, w io.Writer) bool) {
	for {
		idx := bytes.Index(tmpl, markerOpen)
		if idx < 0 {
			_, _ = w.Write(tmpl)
			return
		}
		rest := tmpl[idx+len(markerOpen):]
		endRel := bytes.Index(rest, markerClose)
		if endRel < 0 {
			_, _ = w.Write(tmpl)
			return
		}
		_, _ = w.Write(tmpl[:idx])
		keyStart := idx + len(markerOpen)
		keyEnd := keyStart + endRel
		key := string(tmpl[keyStart:keyEnd])
		if !substitute(key, w) {
			_, _ = w.Write(tmpl[idx : keyEnd+len(markerClose)])
		}
		tmpl = tmpl[keyEnd+len(markerClose):]
	}
}
