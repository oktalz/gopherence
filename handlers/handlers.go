package handlers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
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
}

type authToken struct {
	username string
	expires  time.Time
}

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

type TerminalEvent struct {
	SlideID string `json:"slideId"`
	ElID    string `json:"elId"`
	Ts      int64  `json:"ts"`
}

type SlideEvent struct {
	Index int   `json:"index"`
	Step  int   `json:"step"`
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
	}
	d.initPresence()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
	})

	mux.HandleFunc("GET /{$}", d.serveViewer)
	mux.HandleFunc("GET /view", d.serveViewer)
	mux.HandleFunc("GET /print", d.servePrint)
	mux.HandleFunc("GET /login", d.serveLogin)
	mux.HandleFunc("GET /editor", d.auth(d.serveEditor))

	mux.HandleFunc("GET /assets/", d.serveAsset)
	mux.HandleFunc("GET /static/", ui.ServeStatic)

	// Auth surface (unauthenticated by design)
	mux.HandleFunc("GET /api/passcode/status", d.passcodeStatus)
	mux.HandleFunc("POST /api/passcode/set", d.passcodeSet)
	mux.HandleFunc("POST /api/passcode/verify", d.passcodeVerify)
	mux.HandleFunc("GET /api/me", d.me)

	// Read-only / public endpoints
	mux.HandleFunc("GET /api/deck", d.getDeck)
	mux.HandleFunc("GET /api/slides", d.listSlides)
	mux.HandleFunc("GET /api/slide", d.getSlide)
	mux.HandleFunc("POST /api/slide/render", d.renderSlide)
	mux.HandleFunc("GET /api/assets", d.listAssets)
	mux.HandleFunc("GET /api/asset/refs", d.countAssetRefs)
	mux.HandleFunc("GET /api/file", d.readFile)
	mux.HandleFunc("GET /api/terminal/output", d.getTerminalOutput)
	mux.HandleFunc("GET /api/terminal/events", d.terminalEvents)
	mux.HandleFunc("GET /api/slide/events", d.slideEvents)
	mux.HandleFunc("GET /api/slide/current", d.slideCurrentState)
	mux.HandleFunc("GET /api/deck/events", d.deckEvents)
	mux.HandleFunc("GET /api/presence/events", d.presenceEvents)
	mux.HandleFunc("POST /api/presence/heartbeat", d.auth(d.presenceHeartbeat))
	mux.HandleFunc("POST /api/presence/leave", d.auth(d.presenceLeave))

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
}

// auth wraps a handler so it requires a valid bearer token issued by
// /api/passcode/verify. Returns 401 when no passcode has been set yet (the
// client should pop the "create passcode" dialog) or when the token is bad.
//
// When the server was started with --no-admin, this middleware is a no-op
// and just forwards every request.
func (d *deps) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.noAdmin {
			h.ServeHTTP(w, r)
			return
		}
		_, set, err := d.st.ReadPasscode()
		if err != nil {
			httpErr(w, err)
			return
		}
		if !set {
			// Even if not set, redirect /editor to /login so the user can
			// perform the initial "set passcode" flow there.
			if r.URL.Path == "/editor" {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
		}
		token := ""
		hdr := r.Header.Get("Authorization")
		const pfx = "Bearer "
		if strings.HasPrefix(hdr, pfx) {
			token = strings.TrimPrefix(hdr, pfx)
		} else if c, err := r.Cookie("slides_token"); err == nil {
			token = c.Value
		}

		if token == "" {
			if r.URL.Path == "/editor" {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
			http.Error(w, "missing or invalid token", http.StatusUnauthorized)
			return
		}

		d.authMu.RLock()
		entry, ok := d.tokens[token]
		d.authMu.RUnlock()
		if !ok || time.Now().After(entry.expires) {
			if ok {
				d.authMu.Lock()
				delete(d.tokens, token)
				d.authMu.Unlock()
			}
			if r.URL.Path == "/editor" {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
			http.Error(w, "invalid or expired token", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}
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

// passcodeSet creates the passcode the first time. Refuses if one already
// exists — rotating it would need a separate authenticated endpoint.
func (d *deps) passcodeSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Passcode string `json:"passcode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Username) == "" || len(req.Passcode) < 4 {
		http.Error(w, "username required, passcode min 4 chars", http.StatusBadRequest)
		return
	}
	if _, set, err := d.st.ReadPasscode(); err != nil {
		httpErr(w, err)
		return
	} else if set {
		http.Error(w, "passcode already set", http.StatusConflict)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Passcode), 12)
	if err != nil {
		httpErr(w, err)
		return
	}
	if err := d.st.WritePasscode(store.Passcode{Username: req.Username, Hash: string(hash)}); err != nil {
		httpErr(w, err)
		return
	}
	tok := d.issueToken(req.Username)
	http.SetCookie(w, &http.Cookie{
		Name:     "slides_token",
		Value:    tok,
		Path:     "/",
		Expires:  time.Now().Add(12 * time.Hour),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, map[string]string{"token": tok, "username": req.Username})
}

// passcodeVerify checks the passcode and (on success) issues a session token.
// The provided username is accepted as-is — the bcrypt comparison is the
// authoritative gate. Username is logged for audit.
func (d *deps) passcodeVerify(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Passcode string `json:"passcode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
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
		http.Error(w, "incorrect passcode", http.StatusUnauthorized)
		return
	}
	username := strings.TrimSpace(req.Username)
	if username == "" {
		username = p.Username
	}
	log.Printf("auth: passcode accepted for user=%q (stored=%q)", username, p.Username)
	tok := d.issueToken(username)
	http.SetCookie(w, &http.Cookie{
		Name:     "slides_token",
		Value:    tok,
		Path:     "/",
		Expires:  time.Now().Add(12 * time.Hour),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, map[string]string{"token": tok, "username": username})
}

// tokenFromRequest extracts the bearer token from either the Authorization
// header, the slides_token cookie, or a `token` query parameter (the last is
// for WebSocket handshakes — browsers can't set custom headers on `new
// WebSocket(url)`, so a query-string fallback is the standard workaround).
func tokenFromRequest(r *http.Request) string {
	hdr := r.Header.Get("Authorization")
	const pfx = "Bearer "
	if strings.HasPrefix(hdr, pfx) {
		return strings.TrimPrefix(hdr, pfx)
	}
	if c, err := r.Cookie("slides_token"); err == nil {
		return c.Value
	}
	return r.URL.Query().Get("token")
}

// usernameFromRequest returns the authenticated username (from the token's
// audit-only `username` field) and whether the token is valid + unexpired.
// When --no-admin is on there's no real session, so we return ("anonymous",
// true) and let the caller decide whether that's good enough.
func (d *deps) usernameFromRequest(r *http.Request) (string, bool) {
	if d.noAdmin {
		// Allow the client to provide a self-declared name via header so
		// presence avatars are still meaningful in trusted-network mode.
		if name := strings.TrimSpace(r.Header.Get("X-Slides-Username")); name != "" {
			return name, true
		}
		if name := strings.TrimSpace(r.URL.Query().Get("username")); name != "" {
			return name, true
		}
		return "anonymous", true
	}
	tok := tokenFromRequest(r)
	if tok == "" {
		return "", false
	}
	d.authMu.RLock()
	entry, ok := d.tokens[tok]
	d.authMu.RUnlock()
	if !ok || time.Now().After(entry.expires) {
		return "", false
	}
	return entry.username, true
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

func (d *deps) issueToken(username string) string {
	var b [24]byte
	_, _ = rand.Read(b[:])
	tok := hex.EncodeToString(b[:])
	d.authMu.Lock()
	d.tokens[tok] = authToken{username: username, expires: time.Now().Add(12 * time.Hour)}
	d.authMu.Unlock()
	return tok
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
	page = strings.ReplaceAll(page, "<!--TITLE-->", htmlEscape(deck.Title))
	page = strings.ReplaceAll(page, "<!--CW-->", fmt.Sprintf("%d", deck.Canvas.Width))
	page = strings.ReplaceAll(page, "<!--CH-->", fmt.Sprintf("%d", deck.Canvas.Height))

	prismTheme := deck.Theme.CodeTheme
	if prismTheme == "" {
		// Match the editor and viewer default — light Prism theme.
		prismTheme = "prism"
	}
	page = strings.ReplaceAll(page, "<!--PRISM_THEME-->", htmlEscape(prismTheme))
	page = strings.ReplaceAll(page, "<!--FIT-->", fit)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, page)
}

func (d *deps) serveAsset(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/assets/")
	if rel == "" || strings.Contains(rel, "..") {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, filepath.Join(d.st.AssetsDir(), rel))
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
	if err := json.NewDecoder(r.Body).Decode(&deck); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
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
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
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
	}
	out := make([]summary, 0, len(deck.Slides))
	for _, id := range deck.Slides {
		sl, err := d.st.ReadSlide(id)
		if err != nil {
			out = append(out, summary{ID: id})
			continue
		}
		out = append(out, summary{ID: sl.ID, Title: sl.Title, Hidden: sl.Hidden})
	}
	writeJSON(w, out)
}

func (d *deps) createSlide(w http.ResponseWriter, r *http.Request) {
	var sl model.Slide
	if r.ContentLength > 0 {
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
	if err := json.NewDecoder(r.Body).Decode(&sl); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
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
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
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
	if err := r.ParseMultipartForm(64 << 20); err != nil {
		http.Error(w, "bad multipart: "+err.Error(), http.StatusBadRequest)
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
	dst := filepath.Join(d.st.AssetsDir(), name)
	// avoid clobbering: append -1, -2, ... if needed
	dst, name = uniquePath(d.st.AssetsDir(), name)

	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		httpErr(w, err)
		return
	}

	out, err := os.Create(dst)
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

	baseDir := d.st.AssetsDir()
	err := filepath.WalkDir(baseDir, func(path string, e os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if path == baseDir {
			return nil
		}

		rel, err := filepath.Rel(baseDir, path)
		if err != nil {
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
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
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
	src := filepath.Join(d.st.AssetsDir(), from)
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	} else if err != nil {
		httpErr(w, err)
		return
	}
	dst := filepath.Join(d.st.AssetsDir(), to)
	if _, err := os.Stat(dst); err == nil {
		http.Error(w, "destination exists", http.StatusConflict)
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		httpErr(w, err)
		return
	}

	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		httpErr(w, err)
		return
	}

	if err := os.Rename(src, dst); err != nil {
		httpErr(w, err)
		return
	}

	updated, err := d.st.RewriteAssetRefs(from, to)
	if err != nil {
		// File was renamed but reference rewrite failed — surface the error,
		// the user can manually fix or rename back.
		log.Printf("rename: file moved but rewrite failed: %v", err)
		http.Error(w, "renamed but reference rewrite failed: "+err.Error(),
			http.StatusInternalServerError)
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
	full := filepath.Join(d.st.AssetsDir(), clean)
	if err := os.Remove(full); err != nil {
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
		log.Printf("delete asset %s: file removed but reference cleanup failed: %v", clean, err)
		http.Error(w, "asset removed but reference cleanup failed: "+err.Error(),
			http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"name": clean, "updatedSlides": updated})
}

// countAssetRefs powers the optional "preview impact before deleting" flow.
func (d *deps) readFile(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	// Basic security to avoid obvious absolute paths or deep escapes if we wanted to enforce it,
	// but the `slides` server is a local developer tool, so we allow reading relative to CWD.
	cleanPath := filepath.Clean(filepath.ToSlash(path))
	if strings.HasPrefix(cleanPath, "../") || cleanPath == ".." || filepath.IsAbs(cleanPath) {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}

	fullPath := filepath.Join(d.st.Root(), cleanPath)
	b, err := os.ReadFile(fullPath)
	if err != nil {
		http.Error(w, "failed to read file: "+err.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(b)
}

func (d *deps) createFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}

	clean := safeAssetName(req.Name)
	if clean == "" {
		http.Error(w, "invalid folder name", http.StatusBadRequest)
		return
	}

	dst := filepath.Join(d.st.AssetsDir(), clean)
	if err := os.MkdirAll(dst, 0755); err != nil {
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

// resolveDeckPath turns a deck-relative path into a vetted absolute path
// rooted at the deck dir. Rejects "..", absolute, or empty paths.
func (d *deps) resolveDeckPath(rel string) (string, error) {
	if rel == "" {
		return "", errors.New("missing path")
	}
	clean := filepath.Clean(filepath.ToSlash(rel))
	if strings.HasPrefix(clean, "../") || clean == ".." || filepath.IsAbs(clean) {
		return "", errors.New("invalid path")
	}
	return filepath.Join(d.st.Root(), clean), nil
}

// saveCode writes content to a deck-relative path. Used by the code element's
// "Save to file" button (non-dynamic mode).
func (d *deps) saveCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	full, err := d.resolveDeckPath(req.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		httpErr(w, err)
		return
	}
	if err := os.WriteFile(full, []byte(req.Content), 0644); err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "bytes": len(req.Content)})
}

// spliceCode writes content into a deck-relative file. If startLine > 0 and
// lines > 0, only that range is replaced; otherwise the whole file is overwritten.
// On first splice for a given path, the original file bytes are stashed in memory
// for restoreCode to put back later.
func (d *deps) spliceCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path      string `json:"path"`
		Content   string `json:"content"`
		StartLine int    `json:"startLine"`
		Lines     int    `json:"lines"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	full, err := d.resolveDeckPath(req.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	original, readErr := os.ReadFile(full)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		httpErr(w, readErr)
		return
	}

	// Stash original bytes once per path. Subsequent splices don't overwrite
	// the snapshot, so restore always returns to the pre-modification state.
	d.snapMu.Lock()
	if _, stashed := d.snapshots[full]; !stashed {
		// nil for missing file is fine — restore will delete the file then.
		if readErr == nil {
			cp := make([]byte, len(original))
			copy(cp, original)
			d.snapshots[full] = cp
		} else {
			d.snapshots[full] = nil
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

	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		httpErr(w, err)
		return
	}
	if err := os.WriteFile(full, newContent, 0644); err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "bytes": len(newContent)})
}

// restoreCode writes the stashed original bytes back to a path and drops the
// stash entry. If no snapshot exists, returns 404.
func (d *deps) restoreCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	full, err := d.resolveDeckPath(req.Path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	d.snapMu.Lock()
	original, ok := d.snapshots[full]
	delete(d.snapshots, full)
	d.snapMu.Unlock()
	if !ok {
		http.Error(w, "no snapshot", http.StatusNotFound)
		return
	}
	if original == nil {
		// File didn't exist when first spliced — restore by removing it.
		if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
			httpErr(w, err)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "removed": true})
		return
	}
	if err := os.WriteFile(full, original, 0644); err != nil {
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
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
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
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	workDir := d.st.Root()
	if req.Cwd != "" {
		clean := filepath.Clean(filepath.ToSlash(req.Cwd))
		if strings.HasPrefix(clean, "../") || clean == ".." || filepath.IsAbs(clean) {
			sseWrite(w, flusher, "error", "invalid cwd")
			return
		}
		workDir = filepath.Join(d.st.Root(), clean)
	}

	// Capture every emitted line so we can persist the run and broadcast it
	// to other connected viewers when the command finishes.
	var capMu sync.Mutex
	captured := make([]TerminalLine, 0, 64)
	capture := func(stream, line string) {
		capMu.Lock()
		captured = append(captured, TerminalLine{Stream: stream, Text: line})
		capMu.Unlock()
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
	d.broadcast(TerminalEvent{SlideID: slideID, ElID: elID, Ts: run.Ts})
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

// getTerminalOutput returns the most recent cached run for one terminal.
// Public read endpoint; viewers call this both on slide entry and after an
// SSE event to materialize the latest output.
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
		http.Error(w, "no run", http.StatusNotFound)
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
	w.Header().Set("Connection", "keep-alive")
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
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "event: run\ndata: %s\n\n", b)
			flusher.Flush()
		}
	}
}

// gotoSlide accepts a {"index": n} body from an authenticated viewer and
// fans the navigation out to every connected viewer through slideEvents,
// so a presenter driving one tab moves every audience tab in lockstep.
func (d *deps) gotoSlide(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Index int `json:"index"`
		Step  int `json:"step"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.Index < 0 {
		http.Error(w, "negative index", http.StatusBadRequest)
		return
	}
	if req.Step < 0 {
		req.Step = 0
	}
	ev := SlideEvent{Index: req.Index, Step: req.Step, Ts: time.Now().UnixMilli()}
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
		Slide int `json:"slide"`
		Step  int `json:"step"`
	}{Slide: ev.Index, Step: ev.Step})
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
	w.Header().Set("Connection", "keep-alive")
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
	w.Header().Set("Connection", "keep-alive")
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

func httpErr(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	log.Printf("err: %v", err)
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}
