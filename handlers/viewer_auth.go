package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/oktalz/slides/model"
	"github.com/oktalz/slides/store"
	"golang.org/x/crypto/bcrypt"
)

// viewerPageGateCookie is the page-load marker dropped after a successful
// viewer login. Distinct from pageGateCookie (which gates /editor and
// /presenter) so an editor session is not silently promoted to viewer
// access for the public pages — they're separate populations.
const viewerPageGateCookie = "slides_viewer_ok"

// deckViewerMode reads the current deck and returns its viewer-auth mode,
// treating any read error or missing config as "off" — failing open here
// would invert the security posture, but failing closed would mean a
// transient ReadDeck error breaks every public page. Log loudly on error
// and stay open (the editor-side admin still works to investigate).
func (d *deps) deckViewerMode() string {
	deck, err := d.st.ReadDeck()
	if err != nil {
		log.Printf("viewer-auth: deck read failed, treating as off: %v", err)
		return model.ViewerAuthOff
	}
	return deck.ViewerAuthMode()
}

// viewerPageGate guards public HTML pages (/, /view, /print). When
// viewer-auth is off, it's a pass-through. Otherwise it checks the
// slides_viewer_ok cookie and redirects to /login on miss.
//
// --no-admin forces off too, matching the rest of the auth surface.
func (d *deps) viewerPageGate(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.noAdmin {
			h.ServeHTTP(w, r)
			return
		}
		if d.deckViewerMode() == model.ViewerAuthOff {
			h.ServeHTTP(w, r)
			return
		}
		c, err := r.Cookie(viewerPageGateCookie)
		if err != nil || c.Value == "" {
			redirectToLogin(w, r)
			return
		}
		d.viewerGateMu.RLock()
		_, ok := d.viewerGateOK[c.Value]
		d.viewerGateMu.RUnlock()
		if !ok {
			redirectToLogin(w, r)
			return
		}
		h.ServeHTTP(w, r)
	}
}

// issueViewerPageGate is the mirror of issuePageGate but for the viewer
// cookie. Editor sessions get both cookies on /api/passcode/verify so a
// signed-in editor doesn't have to re-auth as a viewer to hit /view.
func (d *deps) issueViewerPageGate(w http.ResponseWriter) {
	var b [16]byte
	_, _ = rand.Read(b[:])
	val := hex.EncodeToString(b[:])
	d.viewerGateMu.Lock()
	d.viewerGateOK[val] = struct{}{}
	d.viewerGateMu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name:     viewerPageGateCookie,
		Value:    val,
		Path:     "/",
		Expires:  time.Now().Add(30 * 24 * time.Hour),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

// viewerAPI wraps a read-only API handler. When viewer-auth is off it just
// forwards the request (preserving the historical "public read API"
// behavior); when on, it requires a valid editor- or viewer-role session
// token. This is the gate that prevents an unauthenticated client from
// pulling slide JSON by hitting GET /api/slide directly.
func (d *deps) viewerAPI(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if d.noAdmin || d.deckViewerMode() == model.ViewerAuthOff {
			h.ServeHTTP(w, r)
			return
		}
		if _, _, ok := d.identityFromRequest(r); !ok {
			http.Error(w, "viewer login required", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}
}

// viewerStatus reports the current viewer-auth mode so /login knows whether
// to render the shared-passcode form or the per-user form. For "users"
// mode we also return the list of usernames so the login page can prefill
// or autocomplete — usernames are not secrets, only their hashes are.
func (d *deps) viewerStatus(w http.ResponseWriter, _ *http.Request) {
	if d.noAdmin {
		writeJSON(w, map[string]any{"mode": model.ViewerAuthOff, "noAdmin": true})
		return
	}
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	mode := deck.ViewerAuthMode()
	resp := map[string]any{"mode": mode}
	// Extra fields are part of the public login form, so they're safe to
	// echo over an unauthenticated status call — the labels and types are
	// not secrets. Hashes / passcodes are not in this struct.
	if deck.ViewerAuth != nil && len(deck.ViewerAuth.Fields) > 0 {
		resp["fields"] = deck.ViewerAuth.Fields
	}
	switch mode {
	case model.ViewerAuthUsers:
		u, err := d.st.ReadViewerUsers()
		if err == nil {
			names := make([]string, 0, len(u.Users))
			for _, vu := range u.Users {
				names = append(names, vu.Username)
			}
			resp["users"] = names
		}
	}
	writeJSON(w, resp)
}

// viewerLogin verifies viewer credentials and mints a roleViewer token.
// Behavior is gated by the deck's mode:
//
//   - off:    400 — viewer auth isn't enabled, the client shouldn't be here.
//   - shared: passcode is compared against .viewer-passcode.json. Username
//             is accepted verbatim (audit-only) and shown in /admin.
//   - users:  username is the lookup key; passcode is compared against the
//             entry's bcrypt hash. Unknown usernames are rejected with the
//             same generic error to avoid leaking which usernames exist.
//
// Brute-force protection reuses the editor verifyRL token bucket — both
// flows share the rate budget per IP, which is the right behavior given
// they share a /login UI.
func (d *deps) viewerLogin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	now := time.Now()
	if ok, retry := d.verifyRL.allow(ip, now); !ok {
		secs := int(retry / time.Second)
		if retry%time.Second != 0 || secs == 0 {
			secs++
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		log.Printf("auth: rate limited viewer login ip=%s retry=%ds", ip, secs)
		http.Error(w, "too many attempts; try again later", http.StatusTooManyRequests)
		return
	}

	var req struct {
		Username string            `json:"username"`
		Passcode string            `json:"passcode"`
		Fields   map[string]string `json:"fields"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	mode := deck.ViewerAuthMode()
	if mode == model.ViewerAuthOff {
		http.Error(w, "viewer auth not enabled", http.StatusBadRequest)
		return
	}

	username := strings.ToLower(strings.TrimSpace(req.Username))
	switch mode {
	case model.ViewerAuthShared:
		p, set, err := d.st.ReadViewerPasscode()
		if err != nil {
			httpErr(w, err)
			return
		}
		if !set {
			http.Error(w, "viewer passcode not configured", http.StatusUnauthorized)
			return
		}
		if err := bcrypt.CompareHashAndPassword([]byte(p.Hash), []byte(req.Passcode)); err != nil {
			time.Sleep(150 * time.Millisecond)
			d.verifyRL.recordFailure(ip, time.Now())
			http.Error(w, "incorrect passcode", http.StatusUnauthorized)
			return
		}
		if username == "" {
			http.Error(w, "username required", http.StatusBadRequest)
			return
		}
	case model.ViewerAuthUsers:
		if username == "" {
			http.Error(w, "username required", http.StatusBadRequest)
			return
		}
		users, err := d.st.ReadViewerUsers()
		if err != nil {
			httpErr(w, err)
			return
		}
		var match *store.ViewerUser
		for i := range users.Users {
			if strings.EqualFold(users.Users[i].Username, username) {
				match = &users.Users[i]
				break
			}
		}
		// Generic error on both branches — we deliberately don't tell the
		// client whether the username exists. Bcrypt-compare a throwaway
		// hash on the unknown-user branch so timing stays similar.
		if match == nil {
			_ = bcrypt.CompareHashAndPassword([]byte("$2a$12$invalidinvalidinvalidinvalidinvalidinvalidinvalidinvalidi"), []byte(req.Passcode))
			d.verifyRL.recordFailure(ip, time.Now())
			http.Error(w, "incorrect username or passcode", http.StatusUnauthorized)
			return
		}
		if err := bcrypt.CompareHashAndPassword([]byte(match.Hash), []byte(req.Passcode)); err != nil {
			time.Sleep(150 * time.Millisecond)
			d.verifyRL.recordFailure(ip, time.Now())
			http.Error(w, "incorrect username or passcode", http.StatusUnauthorized)
			return
		}
		// Use the stored canonical case so /admin shows one identity, not
		// "Alice" and "alice" depending on what the user typed.
		username = match.Username
	default:
		http.Error(w, "unsupported viewer auth mode", http.StatusBadRequest)
		return
	}

	// Validate extra fields the deck configured (phone, ID, etc.).
	// Required fields must be non-empty; unknown keys are silently dropped
	// so a stale client doesn't fail closed if the field list shrinks.
	cleanFields := map[string]string{}
	if deck.ViewerAuth != nil {
		for _, f := range deck.ViewerAuth.Fields {
			v := strings.TrimSpace(req.Fields[f.Name])
			if f.Required && v == "" {
				http.Error(w, "missing required field: "+f.Label, http.StatusBadRequest)
				return
			}
			if v != "" {
				cleanFields[f.Name] = v
			}
		}
	}

	d.verifyRL.recordSuccess(ip, time.Now())
	log.Printf("auth: viewer login accepted for user=%q mode=%s", username, mode)
	tok, csrf := d.issueRoleTokenFields(username, roleViewer, cleanFields)
	d.issueViewerPageGate(w)
	writeJSON(w, map[string]string{"token": tok, "csrf": csrf, "username": username, "role": roleViewer})
}
