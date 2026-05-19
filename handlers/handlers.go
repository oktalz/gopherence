package handlers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/oktalz/slides/model"
	"github.com/oktalz/slides/render"
	"github.com/oktalz/slides/store"
	"github.com/oktalz/slides/ui"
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
}

type deps struct {
	st *store.Store

	// shutdownCtx is cancelled when the server starts shutting down.
	// SSE handlers listen to this to exit immediately.
	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc

	// noAdmin mirrors Options.NoAdmin; checked by the auth middleware.
	noAdmin bool

	// snapshots holds the original file contents (keyed by absolute path) the
	// first time a splice modifies them, so /api/code/restore can put them back.
	// Lives in memory only — on server restart, originals are gone.
	snapMu    sync.Mutex
	snapshots map[string][]byte

	// Auth: tokens issued by /api/passcode/verify. In-memory only — restarting
	// the server invalidates every active session, which is the right default
	// for a local dev tool with infrequent restarts.
	authMu sync.RWMutex
	tokens map[string]authToken

	// Server-side cache of the last completed terminal run, keyed by
	// "<slideID>:<elID>". Replayed by GET /api/terminal/output and pushed to
	// every connected viewer through the SSE event bus below.
	runMu sync.RWMutex
	runs  map[string]TerminalRun

	// SSE subscribers for terminal-run events. Each entry is a goroutine that
	// owns its channel; broadcast() does a non-blocking send (drops on slow
	// consumers rather than stalling the writer).
	subMu       sync.Mutex
	subscribers map[chan TerminalEvent]struct{}

	// SSE subscribers for slide-navigation events. An admin moving to a new
	// slide in the viewer pushes a SlideEvent that every connected viewer
	// follows, so a presenter can drive every audience tab from one place.
	slideSubMu    sync.Mutex
	slideSubs     map[chan SlideEvent]struct{}
	lastSlideEvMu sync.RWMutex
	lastSlideEv   *SlideEvent // last broadcast event; nil until first goto

	// SSE subscribers for deck-mutation events. Editors and viewers listen so
	// that any create/update/delete/reorder triggers a refresh in every other
	// open tab. The originating tab passes its X-Slides-Origin header through
	// in DeckEvent.Origin so it can suppress its own echo.
	deckSubMu sync.Mutex
	deckSubs  map[chan DeckEvent]struct{}

	// Presence: which editor sessions are connected and what they're looking
	// at. presStates is keyed by sessionId (per-tab); presSubs are SSE
	// listeners that get every update. See presence.go.
	presMu     sync.Mutex
	presStates map[string]PresenceState

	presSubMu sync.Mutex
	presSubs  map[chan PresenceEvent]struct{}

	// Per-IP rate limiter for POST /api/passcode/verify. In-memory only.
	verifyRL *rateLimiter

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
}

type SlideEvent struct {
	Index int   `json:"index"`
	Step  int   `json:"step"`
	Blank bool  `json:"blank,omitempty"` // audience black-out flag, additive
	Ts    int64 `json:"ts"`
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
//   - 'unsafe-inline' is required for script-src and style-src because the
//     editor/viewer/print pages contain inline <script> blocks (mermaid init,
//     bootstrap glue) and the slide renderer emits inline `style=`
//     attributes for every absolutely-positioned element. Tightening this
//     to nonces is a future-work item — for now CSP still blocks the much
//     larger problem (cross-origin script injection, mixed-content fetch,
//     clickjacking via iframe).
//   - img-src/media-src allow https: so Gravatar avatars and remote video/
//     audio assets keep working. data: and blob: cover canvas/image exports.
//   - frame-ancestors 'self' replaces X-Frame-Options for clickjacking
//     defense; X-Frame-Options is still emitted as a fallback for old UAs.
//   - frame-src https: 'self' lets the new "iframe" element render
//     author-provided external URLs (YouTube, Google Docs, deployed
//     demos). http: is excluded so mixed-content protection still
//     applies. data:/blob: are excluded because the iframe element
//     accepts URLs, not data URIs.
//   - object-src 'self' https: tracks frame-src so the iframe element's
//     "render as object/embed" mode can load the same external URLs.
const cspPolicy = "default-src 'self'; " +
	"script-src 'self' 'unsafe-inline'; " +
	"style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: blob: https:; " +
	"font-src 'self' data:; " +
	"media-src 'self' https:; " +
	"connect-src 'self'; " +
	"frame-src 'self' https:; " +
	"object-src 'self' https:; " +
	"base-uri 'self'; " +
	"form-action 'self'; " +
	"frame-ancestors 'self'"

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
		snapshots:      map[string][]byte{},
		tokens:         map[string]authToken{},
		runs:           map[string]TerminalRun{},
		subscribers:    map[chan TerminalEvent]struct{}{},
		slideSubs:      map[chan SlideEvent]struct{}{},
		deckSubs:       map[chan DeckEvent]struct{}{},
		verifyRL:       newRateLimiter(),
		pageGateOK:     map[string]struct{}{},
		viewerGateOK:   map[string]struct{}{},
	}
	d.initPresence()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	})

	mux.HandleFunc("GET /{$}", d.viewerPageGate(d.serveViewer))
	mux.HandleFunc("GET /view", d.viewerPageGate(d.serveViewer))
	mux.HandleFunc("GET /print", d.viewerPageGate(d.servePrint))
	mux.HandleFunc("GET /presenter", d.pageGate(d.servePresenter))
	mux.HandleFunc("GET /admin", d.pageGate(d.serveAdmin))
	mux.HandleFunc("GET /login", d.serveLogin)
	// /editor is gated via a "page-load" cookie (slides_page_ok) issued by
	// /api/passcode/verify. The cookie is intentionally not used as a session
	// — sessions for API calls live in sessionStorage so each tab is
	// independent — it's only "this browser has knownthe passcode at some
	// point recently". An attacker who steals the cookie can load the static
	// HTML shell (which contains no deck data) but can't make any API call.
	mux.HandleFunc("GET /editor", d.pageGate(d.serveEditor))

	mux.HandleFunc("GET /assets/", d.serveAsset)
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

	// Read-only endpoints. When the deck has viewer-auth off (the default),
	// d.viewerAPI is a pass-through so these stay publicly readable. When
	// the deck opts in, the same wrapper enforces a session.
	mux.HandleFunc("GET /api/deck", d.viewerAPI(d.getDeck))
	mux.HandleFunc("GET /api/slides", d.viewerAPI(d.listSlides))
	mux.HandleFunc("GET /api/slide", d.viewerAPI(d.getSlide))
	mux.HandleFunc("GET /api/slide/render", d.viewerAPI(d.renderSlide))
	mux.HandleFunc("GET /api/assets", d.viewerAPI(d.listAssets))
	mux.HandleFunc("GET /api/asset/refs", d.viewerAPI(d.countAssetRefs))
	mux.HandleFunc("GET /api/file", d.viewerAPI(d.readFile))
	mux.HandleFunc("GET /api/terminal/output", d.viewerAPI(d.getTerminalOutput))
	mux.HandleFunc("GET /api/terminal/events", d.viewerAPI(d.terminalEvents))
	mux.HandleFunc("GET /api/slide/events", d.viewerAPI(d.slideEvents))
	mux.HandleFunc("GET /api/slide/current", d.viewerAPI(d.slideCurrentState))
	mux.HandleFunc("GET /api/deck/events", d.viewerAPI(d.deckEvents))
	mux.HandleFunc("GET /api/presence/events", d.presenceEvents)
	mux.HandleFunc("POST /api/presence/heartbeat", d.authAny(d.presenceHeartbeat))
	mux.HandleFunc("POST /api/presence/leave", d.authAny(d.presenceLeave))

	// Admin: list connected sessions. Editor-only.
	mux.HandleFunc("GET /api/admin/connections", d.auth(d.adminConnections))

	// Viewer-auth administration (editor-only).
	mux.HandleFunc("PUT /api/deck/viewer-auth", d.auth(d.putViewerAuthMode))
	mux.HandleFunc("POST /api/viewer/passcode", d.auth(d.putViewerPasscode))
	mux.HandleFunc("GET /api/viewer/users", d.auth(d.listViewerUsers))
	mux.HandleFunc("POST /api/viewer/users", d.auth(d.addViewerUser))
	mux.HandleFunc("DELETE /api/viewer/users", d.auth(d.deleteViewerUser))

	// Gated endpoints — anything that writes to disk, runs code, or executes
	// shell commands. Wrapped in d.auth which checks Authorization: Bearer.
	mux.HandleFunc("PUT /api/deck", d.auth(d.putDeck))
	mux.HandleFunc("POST /api/deck/canvas", d.auth(d.rescaleCanvas))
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

	return d.Shutdown
}

func (d *deps) Shutdown() {
	d.shutdownCancel()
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
		// Bearer-header only. We deliberately don't fall back to a cookie
		// because cookies are origin-wide — a second tab logging in would
		// clobber the first tab's session. sessionStorage on the client +
		// Authorization header on the wire keeps each tab independent.
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" {
			http.Error(w, "missing or invalid token", http.StatusUnauthorized)
			return
		}

		d.authMu.RLock()
		entry, ok := d.tokens[token]
		d.authMu.RUnlock()
		// A session is also "stale" if it predates CSRF wiring (entry.csrf
		// empty). Forcing it through the same expired-token path means the
		// browser drops it, the user re-logs in, and the new session has a
		// CSRF token attached. Otherwise the user would be stuck with 403
		// on every mutating request until they manually cleared cookies.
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
		// Editor-gated endpoint with a viewer-role token: 403, not 401, so
		// the client doesn't drop the session and retry — they have a valid
		// session, just for the wrong surface.
		if entry.role == roleViewer {
			http.Error(w, "editor session required", http.StatusForbidden)
			return
		}
		// CSRF double-submit check for mutating methods. GETs (HTML pages and
		// read APIs) are exempt — they have no side effects. The token is
		// bound 1:1 to the bearer session, so leaking the cookie alone is not
		// enough to forge requests from another origin.
		//
		// On mismatch we evict the session and return 401, not 403. Reasoning:
		// if a request reaches us with a valid bearer but a wrong/missing
		// CSRF token, the most common cause is that the client and server
		// got out of sync — e.g. the user logged in twice (or in another
		// tab) so the cookie now points to a newer session than the bearer
		// in sessionStorage. 403 leaves the client wedged because authedFetch
		// only retries on 401. 401 + eviction triggers the re-auth modal,
		// the user logs in fresh, both sides become consistent, and they
		// keep working. A real cross-origin CSRF attacker can't satisfy
		// re-auth either, so this is no weaker than rejecting outright.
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
			// Fall back to ?token= for the few non-fetch entry points (none
			// today, but the policy mirrors tokenFromRequest so it stays
			// internally consistent).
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
func (d *deps) issuePageGate(w http.ResponseWriter) {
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
		SameSite: http.SameSiteStrictMode,
	})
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

// passcodeStatus reports whether the deck has a passcode and (if so) the
// stored username. Audit-only — clients can prefill the username field.
// When --no-admin is on, reports {set:true, noAdmin:true} so the frontend
// skips the unlock dialog entirely.
func (d *deps) passcodeStatus(w http.ResponseWriter, _ *http.Request) {
	if d.noAdmin {
		writeJSON(w, map[string]any{"set": true, "noAdmin": true})
		return
	}
	p, set, err := d.st.ReadPasscode()
	if err != nil {
		httpErr(w, err)
		return
	}
	resp := map[string]any{"set": set}
	if set {
		resp["username"] = p.Username
	}
	writeJSON(w, resp)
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
		// Round up to whole seconds; never send 0 to avoid hot retry loops.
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
	p, set, err := d.st.ReadPasscode()
	if err != nil {
		httpErr(w, err)
		return
	}
	if !set {
		http.Error(w, "passcode not configured", http.StatusUnauthorized)
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(p.Hash), []byte(req.Passcode)); err != nil {
		// Constant-ish delay so timing differences between "no such user" and
		// "bad password" stay tiny. Bcrypt's own runtime dominates anyway.
		time.Sleep(150 * time.Millisecond)
		d.verifyRL.recordFailure(ip, time.Now())
		http.Error(w, "incorrect passcode", http.StatusUnauthorized)
		return
	}
	d.verifyRL.recordSuccess(ip, time.Now())
	username := strings.TrimSpace(req.Username)
	if username == "" {
		username = p.Username
	}
	log.Printf("auth: passcode accepted for user=%q (stored=%q)", username, p.Username)
	tok, csrf := d.issueToken(username)
	// Page-gate cookie so the browser can later load /editor without an API
	// call. NOT a session — sessions live in sessionStorage on the client and
	// in d.tokens here, keyed by the bearer above. The cookie just proves
	// "this browser knows the passcode".
	d.issuePageGate(w)
	// Drop the viewer page-gate cookie too — an authenticated editor is by
	// definition trusted enough to view the deck, so make /view, /print, /
	// reachable from the same tab without forcing a second login.
	d.issueViewerPageGate(w)
	// Evict any leftover legacy cookies (slides_token / slides_csrf) from
	// older versions where the session itself was stored in cookies.
	setAuthCookies(w, tok, csrf)
	writeJSON(w, map[string]string{"token": tok, "csrf": csrf, "username": username, "role": roleEditor})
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
		if name := strings.TrimSpace(r.Header.Get("X-Slides-Username")); name != "" {
			return name, "noadmin", true
		}
		if name := strings.TrimSpace(r.URL.Query().Get("username")); name != "" {
			return name, "noadmin", true
		}
		return "anonymous", "noadmin", true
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
		// Pre-role-field tokens (from before this change took effect): treat
		// as editor — that was the only kind that existed.
		role = roleEditor
	}
	return entry.username, role, true
}

// me returns the authenticated user's identity. Used by the editor to
// label its presence broadcasts. Unauthenticated → 401.
func (d *deps) me(w http.ResponseWriter, r *http.Request) {
	name, ok := d.usernameFromRequest(r)
	if !ok {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	writeJSON(w, map[string]string{"username": name})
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
		expires:  time.Now().Add(12 * time.Hour),
		csrf:     csrf,
		role:     role,
		fields:   fields,
	}
	d.authMu.Unlock()
	return token, csrf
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
	_, _ = w.Write(ui.Viewer)
}

func (d *deps) servePresenter(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Match the static-asset cache policy: validate every load. The
	// presenter is iterated frequently and silent caching here costs more
	// than it saves.
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(ui.Presenter)
}

func (d *deps) servePrint(w http.ResponseWriter, r *http.Request) {
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}

	// Strategy: do NOT pre-pick a paper size. Modern Chrome ignores `@page size`
	// when a real printer is selected and uses the printer's currently-chosen
	// paper. So instead emit `@page { size: auto; margin: 0 }` and let CSS
	// viewport units (1vw / 1vh of the actual page) drive the canvas scale.
	// This way the slide always fills exactly one printer sheet, whatever its
	// physical size or orientation.

	fit := strings.ToLower(r.URL.Query().Get("fit"))
	if fit != "contain" && fit != "cover" {
		fit = "contain" // safe default: never crop
	}

	// preserveAspectRatio chooses fit. xMidYMid meet = contain (centered,
	// letterboxed). xMidYMid slice = cover (centered, may crop).
	preserve := "xMidYMid meet"
	if fit == "cover" {
		preserve = "xMidYMid slice"
	}
	cw, ch := deck.Canvas.Width, deck.Canvas.Height

	var body strings.Builder
	visibleSlides := make([]model.Slide, 0, len(deck.Slides))
	for _, id := range deck.Slides {
		sl, err := d.st.ReadSlide(id)
		if err != nil {
			log.Printf("print: skip slide %s: %v", id, err)
			continue
		}
		if sl.Hidden {
			continue
		}
		visibleSlides = append(visibleSlides, sl)
	}
	total := len(visibleSlides)
	for i, sl := range visibleSlides {
		body.WriteString(`<section class="page">`)
		fmt.Fprintf(&body,
			`<svg class="page-svg" xmlns="http://www.w3.org/2000/svg" `+
				`viewBox="0 0 %d %d" preserveAspectRatio="%s">`,
			cw, ch, preserve)
		fmt.Fprintf(&body, `<foreignObject x="0" y="0" width="%d" height="%d">`, cw, ch)
		body.WriteString(`<div xmlns="http://www.w3.org/1999/xhtml" style="width:100%;height:100%;">`)
		body.WriteString(render.SlideForPrint(deck, sl))
		body.WriteString(`</div>`)
		body.WriteString(`</foreignObject></svg>`)
		if deck.ShowSlideNumbers {
			fmt.Fprintf(&body, `<div class="page-num">%d / %d</div>`, i+1, total)
		}
		body.WriteString(`</section>`)
	}

	page := strings.ReplaceAll(string(ui.Print), "<!--SLIDES-->", body.String())
	title := strings.TrimSpace(deck.Title)
	if title == "" {
		title = "slides"
	}
	page = strings.ReplaceAll(page, "<!--TITLE-->", htmlEscape(title))
	page = strings.ReplaceAll(page, "<!--CW-->", fmt.Sprintf("%d", deck.Canvas.Width))
	page = strings.ReplaceAll(page, "<!--CH-->", fmt.Sprintf("%d", deck.Canvas.Height))

	prismTheme := deck.Theme.CodeTheme
	if prismTheme == "" {
		// Match the editor and viewer default — light Prism theme.
		prismTheme = "prism"
	}
	page = strings.ReplaceAll(page, "<!--PRISM_THEME-->", htmlEscape(prismTheme))
	page = strings.ReplaceAll(page, "<!--FIT-->", fit)
	outsideColor := strings.TrimSpace(deck.Theme.OutsideColor)
	if outsideColor == "" {
		outsideColor = "#555"
	}
	page = strings.ReplaceAll(page, "<!--OUTSIDE_COLOR-->", htmlEscape(outsideColor))
	// Outside custom CSS is rendered into the body's style="" attribute,
	// so we sanitize the same way render.sanitizeCustomCSS does (strip the
	// attribute-escape chars and guarantee a trailing `;`) before escaping.
	outsideCSS := strings.TrimSpace(deck.Theme.OutsideCustomCSS)
	if outsideCSS != "" {
		outsideCSS = strings.NewReplacer(`"`, "", `<`, "", `>`, "").Replace(outsideCSS)
		if !strings.HasSuffix(outsideCSS, ";") {
			outsideCSS += ";"
		}
	}
	page = strings.ReplaceAll(page, "<!--OUTSIDE_CUSTOM_CSS-->", htmlEscape(outsideCSS))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, page)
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

func (d *deps) serveAsset(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/assets/")
	if rel == "" {
		http.NotFound(w, r)
		return
	}
	// http.ServeFileFS through assetsRoot.FS() is what enforces the boundary —
	// the os.Root rejects any path that walks outside <deck>/assets via "..",
	// absolute paths, or symlink targets pointing outside the root. The
	// previous strings.Contains("..") check let symlinked escapes through.
	http.ServeFileFS(w, r, d.st.AssetsRoot().FS(), rel)
}

func (d *deps) getDeck(w http.ResponseWriter, _ *http.Request) {
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, deck)
}

func (d *deps) putDeck(w http.ResponseWriter, r *http.Request) {
	var deck model.Deck
	if !decodeJSON(w, r, maxBodyLarge, &deck) {
		return
	}
	expected := parseIfMatch(r) // 0 = no check (legacy clients)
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

func (d *deps) listSlides(w http.ResponseWriter, _ *http.Request) {
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	type summary struct {
		ID     string `json:"id"`
		Title  string `json:"title,omitempty"`
		Hidden bool   `json:"hidden,omitempty"`
		// HasAutoplay is true when the slide contains at least one audio or
		// video element with autoplay enabled. The viewer uses it to decide
		// whether to show the "enable audio" consent banner at startup.
		HasAutoplay bool `json:"hasAutoplay,omitempty"`
	}
	out := make([]summary, 0, len(deck.Slides))
	for _, id := range deck.Slides {
		sl, err := d.st.ReadSlide(id)
		if err != nil {
			out = append(out, summary{ID: id})
			continue
		}
		out = append(out, summary{ID: sl.ID, Title: sl.Title, Hidden: sl.Hidden, HasAutoplay: slideHasAutoplay(sl)})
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
		// Body is optional here (callers often POST empty), so don't surface
		// decode errors — but still cap the body so a hostile client can't
		// stream gigabytes "to seed a new slide".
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
	writeJSON(w, sl)
}

func (d *deps) putSlide(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	var sl model.Slide
	if !decodeJSON(w, r, maxBodyLarge, &sl) {
		return
	}
	sl.ID = id
	expected := parseIfMatch(r) // 0 = no check (legacy clients)
	written, report, err := d.st.MergeSlide(sl, expected)
	if errors.Is(err, store.ErrSlideDeleted) {
		// Slide was deleted on the server while the client edited it. 410
		// Gone communicates "your target is gone, decide whether to recreate
		// it" without us silently re-adding a slide the user expected dead.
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
	d.notifyDeck(r, "slide-update", id)
	writeJSON(w, written)
}

func (d *deps) deleteSlide(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if err := d.st.DeleteSlide(id); err != nil {
		httpErr(w, err)
		return
	}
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
	src.Version = 0 // new file; let writeSlideLocked start its version chain at 1
	if src.Title != "" {
		src.Title = src.Title + " (copy)"
	}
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
	// Two layers: MaxBytesReader caps the raw body (so streaming-to-disk can't
	// blow past the limit), ParseMultipartForm caps in-memory buffering. Same
	// number for both — the hard ceiling is what matters.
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
	// avoid clobbering: append -1, -2, ... if needed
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

	// Walk through the assets os.Root via its fs.FS view so the walker can
	// never follow a symlink out of the assets tree (the kernel rejects
	// escapes at the fs.FS layer).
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

	// newest first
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
		// File was renamed but reference rewrite failed — log full detail
		// server-side, surface a generic message + correlation id so the
		// user can manually fix or rename back without us leaking paths.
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
	// Clear any slide references so dangling links don't render as broken images.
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
		// Don't echo the underlying error — it leaks the absolute path.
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
	// Strip a leading "assets/" so `assets/foo.go` and `foo.go` both resolve
	// to the same root-relative key. `assets` alone is the root itself —
	// rejected as not a writable target.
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

	original, readErr := root.ReadFile(rel)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		httpErr(w, readErr)
		return
	}

	// Stash original bytes once per path. Subsequent splices don't overwrite
	// the snapshot, so restore always returns to the pre-modification state.
	// Snapshot key is the root-relative path so restore matches splice even
	// if the client sent `assets/foo.go` once and `foo.go` the next time.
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

	var newContent []byte
	if req.StartLine > 0 && req.Lines > 0 && readErr == nil {
		lines := strings.Split(string(original), "\n")
		start := req.StartLine - 1
		if start < 0 {
			start = 0
		}
		if start > len(lines) {
			start = len(lines)
		}
		end := start + req.Lines
		if end > len(lines) {
			end = len(lines)
		}
		replacement := strings.Split(req.Content, "\n")
		out := make([]string, 0, len(lines)-(end-start)+len(replacement))
		out = append(out, lines[:start]...)
		out = append(out, replacement...)
		out = append(out, lines[end:]...)
		newContent = []byte(strings.Join(out, "\n"))
	} else {
		newContent = []byte(req.Content)
	}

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
		// File didn't exist when first spliced — restore by removing it.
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

// runTerminal executes a shell command and streams stdout+stderr to the client
// over Server-Sent Events. Each output line becomes a `data:` event; on exit
// the server emits an `event: done` frame with the exit code.
//
// SECURITY: this runs arbitrary shell on the host. The slides server is a
// local dev tool; do not expose it to untrusted networks.
func (d *deps) runTerminal(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Command string `json:"command"`
		Cwd     string `json:"cwd"`
		SlideID string `json:"slideId"`
		ElID    string `json:"elId"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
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

	// Confine the shell's filesystem view to <deck>/assets via os.Root. The
	// kernel rejects "..", absolute paths, and symlink escapes for every
	// open/stat/readdir the interpreter performs through the handlers we
	// install below. The interpreter still receives an absolute string for
	// its Dir (mvdan.cc/sh/v3 expects one), but every file operation goes
	// through assetsRoot so what *that* string points to outside the root is
	// unreachable.
	root := d.st.AssetsRoot()
	workDir := root.Name()
	if req.Cwd != "" {
		clean := filepath.Clean(filepath.ToSlash(req.Cwd))
		if strings.HasPrefix(clean, "../") || clean == ".." || filepath.IsAbs(clean) {
			sseWrite(w, flusher, "error", "invalid cwd")
			return
		}
		// Validate the cwd is reachable inside the assets root before we hand
		// the absolute path to the interpreter. Stat through the root so a
		// dangling symlink cwd is rejected too.
		if clean != "." {
			if _, err := root.Stat(clean); err != nil {
				sseWrite(w, flusher, "error", "invalid cwd")
				return
			}
			workDir = filepath.Join(root.Name(), clean)
		}
	}

	// Capture every emitted line so we can persist the run and broadcast it
	// to other connected viewers when the command finishes. We also fan out
	// each line live on the terminal SSE bus so other tabs see in-progress
	// output, not just the final reconciliation.
	var capMu sync.Mutex
	captured := make([]TerminalLine, 0, 64)
	live := req.SlideID != "" && req.ElID != ""
	capture := func(stream, line string) {
		capMu.Lock()
		captured = append(captured, TerminalLine{Stream: stream, Text: line})
		capMu.Unlock()
		if live {
			d.broadcast(TerminalEvent{
				Kind:    "line",
				SlideID: req.SlideID,
				ElID:    req.ElID,
				Stream:  stream,
				Text:    line,
			})
		}
	}
	if live {
		d.broadcast(TerminalEvent{
			Kind:    "begin",
			SlideID: req.SlideID,
			ElID:    req.ElID,
			Ts:      time.Now().UnixMilli(),
		})
	}

	prog, err := syntax.NewParser().Parse(strings.NewReader(req.Command), "")
	if err != nil {
		sseWriteJSON(w, flusher, "stderr", map[string]string{"line": "parse error: " + err.Error()})
		capture("stderr", "parse error: "+err.Error())
		d.persistRun(req.SlideID, req.ElID, captured, 2)
		sseWriteJSON(w, flusher, "done", map[string]int{"code": 2})
		return
	}

	var mu sync.Mutex
	stdoutW := newSSELineWriter(w, flusher, &mu, "stdout", capture)
	stderrW := newSSELineWriter(w, flusher, &mu, "stderr", capture)

	runner, err := interp.New(
		interp.Dir(workDir),
		interp.Env(nil),
		interp.StdIO(nil, stdoutW, stderrW),
		interp.OpenHandler(rootOpenHandler(root)),
		interp.StatHandler(rootStatHandler(root)),
		interp.ReadDirHandler2(rootReadDirHandler(root)),
	)
	if err != nil {
		sseWriteJSON(w, flusher, "stderr", map[string]string{"line": "init error: " + err.Error()})
		capture("stderr", "init error: "+err.Error())
		d.persistRun(req.SlideID, req.ElID, captured, 2)
		sseWriteJSON(w, flusher, "done", map[string]int{"code": 2})
		return
	}

	exitCode := 0
	runCtx, stop := context.WithCancel(r.Context())
	defer stop()
	go func() {
		select {
		case <-d.shutdownCtx.Done():
			stop()
		case <-runCtx.Done():
		}
	}()

	if err := runner.Run(runCtx, prog); err != nil {
		var status interp.ExitStatus
		if errors.As(err, &status) {
			exitCode = int(status)
		} else {
			exitCode = 1
			sseWriteJSON(w, flusher, "stderr", map[string]string{"line": err.Error()})
			capture("stderr", err.Error())
		}
	}
	stdoutW.flush()
	stderrW.flush()
	d.persistRun(req.SlideID, req.ElID, captured, exitCode)
	sseWriteJSON(w, flusher, "done", map[string]int{"code": exitCode})
}

// persistRun stores the most recent completed run in the in-memory cache and
// notifies every SSE subscriber so other viewers can replay it. Skips when no
// slide/element id was provided (e.g. editor "Test run" — local-only).
func (d *deps) persistRun(slideID, elID string, lines []TerminalLine, exit int) {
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
	d.broadcast(TerminalEvent{Kind: "run", SlideID: slideID, ElID: elID, Ts: run.Ts})
}

func (d *deps) broadcast(ev TerminalEvent) {
	d.subMu.Lock()
	defer d.subMu.Unlock()
	for ch := range d.subscribers {
		select {
		case ch <- ev:
		default:
			// Slow consumer — drop. The next event will give them a chance to
			// catch up; they can also poll /api/terminal/output on demand.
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
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := make(chan TerminalEvent, 16)
	d.subMu.Lock()
	d.subscribers[ch] = struct{}{}
	d.subMu.Unlock()
	defer func() {
		d.subMu.Lock()
		delete(d.subscribers, ch)
		d.subMu.Unlock()
	}()

	// Initial heartbeat so the client knows the connection is live.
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
		case ev, ok := <-ch:
			if !ok {
				return
			}
			kind := ev.Kind
			if kind == "" {
				kind = "run"
			}
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, b)
			flusher.Flush()
		}
	}
}

// gotoSlide accepts a {"index": n} body from an authenticated viewer and
// fans the navigation out to every connected viewer through slideEvents,
// so a presenter driving one tab moves every audience tab in lockstep.
func (d *deps) gotoSlide(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Index int  `json:"index"`
		Step  int  `json:"step"`
		Blank bool `json:"blank"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	if req.Index < 0 {
		http.Error(w, "negative index", http.StatusBadRequest)
		return
	}
	if req.Step < 0 {
		req.Step = 0
	}
	ev := SlideEvent{Index: req.Index, Step: req.Step, Blank: req.Blank, Ts: time.Now().UnixMilli()}
	d.lastSlideEvMu.Lock()
	d.lastSlideEv = &ev
	d.lastSlideEvMu.Unlock()
	d.broadcastSlide(ev)
	w.WriteHeader(http.StatusNoContent)
}

// slideCurrentState returns the last broadcast slide+step state so that
// late-joining viewers can catch up without waiting for the next goto event.
func (d *deps) slideCurrentState(w http.ResponseWriter, r *http.Request) {
	d.lastSlideEvMu.RLock()
	ev := d.lastSlideEv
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

func (d *deps) broadcastSlide(ev SlideEvent) {
	d.slideSubMu.Lock()
	defer d.slideSubMu.Unlock()
	for ch := range d.slideSubs {
		select {
		case ch <- ev:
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
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := make(chan SlideEvent, 16)
	d.slideSubMu.Lock()
	d.slideSubs[ch] = struct{}{}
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
		case ev, ok := <-ch:
			if !ok {
				return
			}
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "event: goto\ndata: %s\n\n", b)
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
	d.deckSubMu.Lock()
	defer d.deckSubMu.Unlock()
	for ch := range d.deckSubs {
		select {
		case ch <- ev:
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
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := make(chan DeckEvent, 32)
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
		case ev, ok := <-ch:
			if !ok {
				return
			}
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "event: deck\ndata: %s\n\n", b)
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

func (s *sseLineWriter) emit(line string) {
	s.mu.Lock()
	sseWriteJSON(s.w, s.flusher, s.stream, map[string]string{"line": line})
	s.mu.Unlock()
	if s.capture != nil {
		s.capture(s.stream, line)
	}
}

func sseWrite(w http.ResponseWriter, f http.Flusher, event, data string) {
	if event != "" {
		fmt.Fprintf(w, "event: %s\n", event)
	}
	for _, line := range strings.Split(data, "\n") {
		fmt.Fprintf(w, "data: %s\n", line)
	}
	fmt.Fprint(w, "\n")
	f.Flush()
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
	f.Flush()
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
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// `live=1` returns the slide with actions intact (initActions applied as
	// the base state, data-actions emitted) — used by the viewer so the
	// runtime can play animations. The default form collapses all actions to
	// their end state, which is what thumbnails and the print view want.
	if r.URL.Query().Get("live") == "1" {
		_, _ = io.WriteString(w, render.Slide(deck, sl))
		return
	}
	_, _ = io.WriteString(w, render.SlideForPrint(deck, sl))
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

// Per-endpoint request-body size limits. Anything larger is short-circuited
// by http.MaxBytesReader before the JSON decoder allocates, so a malicious
// client can't OOM the server with a 10 GB body.
//
// Sized in three buckets:
//   - small:  control-plane and reference-only payloads (auth, ids, splice
//             coords, presence, slide-goto, terminal command). 64 KiB is
//             plenty for any of these.
//   - large:  slide / deck JSON and code-file content. 4 MiB easily fits a
//             dense slide with hundreds of elements or a multi-thousand-line
//             code file; legitimate use never reaches it.
//   - upload: multipart asset uploads (images, audio, video). Already capped
//             via ParseMultipartForm; same cap reused here for consistency.
const (
	maxBodySmall  int64 = 64 << 10  // 64 KiB
	maxBodyLarge  int64 = 4 << 20   // 4 MiB
	maxBodyUpload int64 = 64 << 20  // 64 MiB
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
		// http.MaxBytesReader sets *http.MaxBytesError when the cap is hit.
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

// parseIfMatch reads the optional If-Match header as a base-10 version number.
// 0 means "no header / unparseable" → caller should fall back to an
// unconditional write so legacy clients without versioning still work.
func parseIfMatch(r *http.Request) int64 {
	raw := strings.TrimSpace(r.Header.Get("If-Match"))
	if raw == "" {
		return 0
	}
	// Strip optional surrounding quotes (RFC 7232 ETags are quoted strings; we
	// accept both bare integers and quoted ones to keep the client trivial).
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
		// Fall back to the nanosecond clock — still unique enough for log
		// correlation; only ever hit on a broken /dev/urandom.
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

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}
