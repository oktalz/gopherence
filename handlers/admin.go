package handlers

import (
	"cmp"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/oktalz/gopherence/model"
	"github.com/oktalz/gopherence/store"
	"golang.org/x/crypto/bcrypt"
)

// serveAdmin renders the /admin page. Gated by pageGate, so it requires an
// editor session — viewers and unauthenticated callers never see it.
func (*deps) serveAdmin(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(adminHTML)
}

// adminConnections returns the current presence snapshot, augmented with
// each session's expiry (so the table can show "expires in 4h"). Editor-only.
//
// We compute everything under one set of locks to keep the view consistent;
// stale entries already get expired by presenceJanitor on its own cadence,
// so we don't try to filter here.
func (d *deps) adminConnections(w http.ResponseWriter, _ *http.Request) {
	d.presMu.Lock()
	snapshot := make([]PresenceState, 0, len(d.presStates))
	for _, st := range d.presStates {
		snapshot = append(snapshot, st)
	}
	d.presMu.Unlock()
	// Newest activity first — matches the operator's mental model.
	slices.SortFunc(snapshot, func(a, b PresenceState) int { return cmp.Compare(b.LastSeen, a.LastSeen) })
	writeJSON(w, map[string]any{
		"connections": snapshot,
		"now":         time.Now().UnixMilli(),
	})
}

// putViewerAuthMode sets the deck-level viewer-auth mode and extra-field
// list. Body: {mode: "off"|"shared"|"users", fields: [{name,label,type,
// required,placeholder}, ...]}. Either piece may be omitted to leave the
// other untouched — that way the admin page can save the mode without
// requiring the field list to be present in every request.
//
// Switching to "off" clears both the mode and the field list because
// neither makes sense without a gate.
func (d *deps) putViewerAuthMode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode   *string                  `json:"mode"`
		Fields *[]model.ViewerAuthField `json:"fields"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	deck, err := d.st.ReadDeck()
	if err != nil {
		httpErr(w, err)
		return
	}
	if req.Mode != nil {
		mode := strings.ToLower(strings.TrimSpace(*req.Mode))
		switch mode {
		case model.ViewerAuthOff, model.ViewerAuthShared, model.ViewerAuthUsers:
		default:
			http.Error(w, "invalid mode", http.StatusBadRequest)
			return
		}
		if mode == model.ViewerAuthOff {
			deck.ViewerAuth = nil
		} else {
			if deck.ViewerAuth == nil {
				deck.ViewerAuth = &model.ViewerAuth{Mode: mode}
			} else {
				deck.ViewerAuth.Mode = mode
			}
		}
	}
	if req.Fields != nil && deck.ViewerAuth != nil {
		fields := sanitizeAuthFields(*req.Fields)
		deck.ViewerAuth.Fields = fields
	}
	written, err := d.st.WriteDeck(deck)
	if err != nil {
		httpErr(w, err)
		return
	}
	d.notifyDeck(r, "deck", "")
	writeJSON(w, written)
}

// sanitizeAuthFields normalizes a user-supplied field list. Drops entries
// with empty names, lower-cases keys, defaults the type to "text" for
// anything we don't recognize, trims labels/placeholders. Returns a fresh
// slice so the caller doesn't have to worry about aliasing.
func sanitizeAuthFields(in []model.ViewerAuthField) []model.ViewerAuthField {
	out := make([]model.ViewerAuthField, 0, len(in))
	seen := map[string]bool{}
	for _, f := range in {
		name := strings.ToLower(strings.TrimSpace(f.Name))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		t := strings.ToLower(strings.TrimSpace(f.Type))
		switch t {
		case "text", "email", "tel", "number":
		default:
			t = "text"
		}
		label := strings.TrimSpace(f.Label)
		if label == "" {
			label = name
		}
		out = append(out, model.ViewerAuthField{
			Name:        name,
			Label:       label,
			Type:        t,
			Required:    f.Required,
			Placeholder: strings.TrimSpace(f.Placeholder),
		})
	}
	return out
}

// minPasscodeLen is the floor for every human-set passcode/password (admin
// rotation, admin users, viewer shared passcode, viewer users). The login
// rate limiter can be weakened by forwarding-header spoofing on exposed
// deployments, so entropy — not throttling — has to carry the brute-force
// defense. The bootstrap-generated passcode (32 hex chars) clears this
// easily; only human-chosen replacements are affected.
const minPasscodeLen = 10

// changeAdminPasscode rotates the admin (editor) passcode. Body shape:
// {oldPasscode: "...", newPasscode: "..."}. The caller must already be
// authenticated, AND must prove possession of the current passcode — that
// way a stolen session token alone can't lock the legitimate admin out by
// changing the on-disk passcode.
//
// The stored Username is preserved across the rotation. Existing sessions
// stay valid; if the admin wants to force a re-login on other tabs they
// should restart the server (cleans the in-memory token map).
func (d *deps) changeAdminPasscode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OldPasscode string `json:"oldPasscode"`
		NewPasscode string `json:"newPasscode"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	if len(req.NewPasscode) < minPasscodeLen {
		http.Error(w, "new passcode too short (min 10 chars)", http.StatusBadRequest)
		return
	}
	p, set, err := d.st.ReadPasscode()
	if err != nil {
		httpErr(w, err)
		return
	}
	if !set {
		http.Error(w, "passcode not configured", http.StatusBadRequest)
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(p.Hash), []byte(req.OldPasscode)); err != nil {
		// Match the timing-mask behavior of passcodeVerify so an attacker
		// with a hijacked session can't distinguish wrong-old from accepted.
		time.Sleep(150 * time.Millisecond)
		http.Error(w, "incorrect current passcode", http.StatusUnauthorized)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.NewPasscode), 12)
	if err != nil {
		httpErr(w, err)
		return
	}
	if err := d.st.WritePasscode(store.Passcode{Username: p.Username, Hash: string(hash)}); err != nil {
		httpErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// putViewerPasscode (re)sets the shared-mode viewer passcode. Body shape:
// {passcode: "..."}. Bcrypt-hashed on the way in. Idempotent — calling
// twice with the same input is fine.
func (d *deps) putViewerPasscode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Passcode string `json:"passcode"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	if len(req.Passcode) < minPasscodeLen {
		http.Error(w, "passcode too short (min 10 chars)", http.StatusBadRequest)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Passcode), 12)
	if err != nil {
		httpErr(w, err)
		return
	}
	if err := d.st.WriteViewerPasscode(store.Passcode{Username: "", Hash: string(hash)}); err != nil {
		httpErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listViewerUsers returns the per-user list, hash-stripped. The hash is
// never sent over the wire even to admins; rotating someone's password
// means setting a new one, not reading the old.
func (d *deps) listViewerUsers(w http.ResponseWriter, _ *http.Request) {
	u, err := d.st.ReadViewerUsers()
	if err != nil {
		httpErr(w, err)
		return
	}
	names := make([]string, 0, len(u.Users))
	for _, vu := range u.Users {
		names = append(names, vu.Username)
	}
	writeJSON(w, map[string]any{"users": names})
}

// addViewerUser creates or replaces a per-user entry. Idempotent —
// re-POSTing with the same username rotates the password.
func (d *deps) addViewerUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Passcode string `json:"passcode"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	username := strings.ToLower(strings.TrimSpace(req.Username))
	if username == "" {
		http.Error(w, "username required", http.StatusBadRequest)
		return
	}
	if len(req.Passcode) < minPasscodeLen {
		http.Error(w, "passcode too short (min 10 chars)", http.StatusBadRequest)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Passcode), 12)
	if err != nil {
		httpErr(w, err)
		return
	}
	u, err := d.st.ReadViewerUsers()
	if err != nil {
		httpErr(w, err)
		return
	}
	updated := false
	for i := range u.Users {
		if strings.EqualFold(u.Users[i].Username, username) {
			u.Users[i].Username = username
			u.Users[i].Hash = string(hash)
			updated = true
			break
		}
	}
	if !updated {
		u.Users = append(u.Users, store.ViewerUser{Username: username, Hash: string(hash)})
	}
	if err := d.st.WriteViewerUsers(u); err != nil {
		httpErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteViewerUser removes one user by username. Body: {username: "..."}.
// 404 when the user doesn't exist; 200/204 otherwise. Idempotent enough
// for an admin retry to be safe.
func (d *deps) deleteViewerUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	username := strings.ToLower(strings.TrimSpace(req.Username))
	if username == "" {
		http.Error(w, "username required", http.StatusBadRequest)
		return
	}
	u, err := d.st.ReadViewerUsers()
	if err != nil {
		httpErr(w, err)
		return
	}
	found := -1
	for i := range u.Users {
		if strings.EqualFold(u.Users[i].Username, username) {
			found = i
			break
		}
	}
	if found < 0 {
		http.Error(w, "no such user", http.StatusNotFound)
		return
	}
	u.Users = append(u.Users[:found], u.Users[found+1:]...)
	if err := d.st.WriteViewerUsers(u); err != nil {
		httpErr(w, err)
		return
	}
	// Evict active sessions so removal takes effect immediately.
	d.authMu.Lock()
	for tok, entry := range d.tokens {
		if entry.role == roleViewer && strings.EqualFold(entry.username, username) {
			delete(d.tokens, tok)
		}
	}
	d.authMu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// listAdminUsers returns the named-admin list, hash-stripped — the hash is
// never sent over the wire. Mirrors listViewerUsers.
func (d *deps) listAdminUsers(w http.ResponseWriter, _ *http.Request) {
	u, err := d.st.ReadAdminUsers()
	if err != nil {
		httpErr(w, err)
		return
	}
	type adminView struct {
		Username string `json:"username"`
		Name     string `json:"name,omitempty"`
		Image    string `json:"image,omitempty"`
	}
	views := make([]adminView, 0, len(u.Users))
	for _, au := range u.Users {
		views = append(views, adminView{Username: au.Username, Name: au.Name, Image: au.Image})
	}
	writeJSON(w, map[string]any{"users": views})
}

// addAdminUser creates or replaces a named-admin entry. Idempotent —
// re-POSTing with the same username rotates that admin's password and updates
// their display name / avatar. On an existing user a blank passcode keeps the
// current password (so name/image can be edited without re-typing it); a new
// user still requires one.
func (d *deps) addAdminUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Passcode string `json:"passcode"`
		Name     string `json:"name"`
		Image    string `json:"image"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	username := strings.ToLower(strings.TrimSpace(req.Username))
	if username == "" {
		http.Error(w, "username required", http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(req.Name)
	image := strings.TrimSpace(req.Image)
	if image != "" && !strings.HasPrefix(image, "http://") && !strings.HasPrefix(image, "https://") {
		// Not a URL → treat it as a path into the deck's assets/ directory.
		// Normalize `/assets/foo`, `assets/foo`, and `foo` to the canonical
		// `assets/foo` form the rest of the app stores and resolves. Reject
		// "../" escapes so the value can't point outside assets/.
		rel := strings.TrimPrefix(strings.TrimPrefix(image, "/"), "assets/")
		if rel == "" || strings.Contains(rel, "..") {
			http.Error(w, "image must be an http(s) URL or an assets/ path", http.StatusBadRequest)
			return
		}
		image = "assets/" + rel
	}
	u, err := d.st.ReadAdminUsers()
	if err != nil {
		httpErr(w, err)
		return
	}
	idx := -1
	for i := range u.Users {
		if strings.EqualFold(u.Users[i].Username, username) {
			idx = i
			break
		}
	}
	// Password rules: required for a new user; optional (keep existing) for an
	// edit of an already-present one.
	if req.Passcode == "" && idx < 0 {
		http.Error(w, "passcode required for a new user", http.StatusBadRequest)
		return
	}
	var hash string
	if req.Passcode != "" {
		if len(req.Passcode) < minPasscodeLen {
			http.Error(w, "passcode too short (min 10 chars)", http.StatusBadRequest)
			return
		}
		h, err := bcrypt.GenerateFromPassword([]byte(req.Passcode), 12)
		if err != nil {
			httpErr(w, err)
			return
		}
		hash = string(h)
	}
	if idx >= 0 {
		u.Users[idx].Username = username
		if hash != "" {
			u.Users[idx].Hash = hash
		}
		u.Users[idx].Name = name
		u.Users[idx].Image = image
	} else {
		u.Users = append(u.Users, store.AdminUser{Username: username, Hash: hash, Name: name, Image: image})
	}
	if err := d.st.WriteAdminUsers(u); err != nil {
		httpErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteAdminUser removes one named admin by username. Body: {username: "..."}.
// Active editor sessions for that user are evicted so removal takes effect at
// once. The shared passcode is unaffected, so the deck stays reachable.
func (d *deps) deleteAdminUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	username := strings.ToLower(strings.TrimSpace(req.Username))
	if username == "" {
		http.Error(w, "username required", http.StatusBadRequest)
		return
	}
	u, err := d.st.ReadAdminUsers()
	if err != nil {
		httpErr(w, err)
		return
	}
	found := -1
	for i := range u.Users {
		if strings.EqualFold(u.Users[i].Username, username) {
			found = i
			break
		}
	}
	if found < 0 {
		http.Error(w, "no such user", http.StatusNotFound)
		return
	}
	u.Users = append(u.Users[:found], u.Users[found+1:]...)
	if err := d.st.WriteAdminUsers(u); err != nil {
		httpErr(w, err)
		return
	}
	// Evict active editor sessions for this user so removal is immediate.
	d.authMu.Lock()
	for tok, entry := range d.tokens {
		if entry.role == roleEditor && strings.EqualFold(entry.username, username) {
			delete(d.tokens, tok)
		}
	}
	d.authMu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// adminHTML is the embedded /admin page. Kept here (rather than in ui/)
// because admin.go is the only place referring to it and bundling its own
// .html through embed adds more ceremony than it saves.
//
// The page is the operator's single console for the deck:
//   - "Connections" — live presence snapshot, refreshed every 3s.
//   - "Viewer Access" — mode picker (off/shared/users) + the credential UI
//     that matches the mode: a shared passcode field, or a user list.
//
// Style is intentionally plain — the same CSP that gates the rest of the
// app accepts inline styles today, but if that tightens later this page
// has no external CSS that needs migrating to nonces.
var adminHTML = []byte(`<!doctype html>
<html lang="en"><head>
<meta charset="utf-8">
<title>Gopherence — admin</title>
<link rel="icon" type="image/svg+xml" href="/favicon.svg">
<style>
  body { margin:0; font:14px/1.4 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif; background:#181818; color:#ddd; }
  header { padding:18px 24px; border-bottom:1px solid #2a2a2a; display:flex; align-items:center; gap:16px; }
  header h1 { margin:0; font-size:18px; font-weight:600; }
  header .links a { color:#7ab; margin-right:12px; text-decoration:none; }
  main { padding:18px 24px; display:flex; flex-direction:column; gap:32px; }
  section h2 { font-size:14px; text-transform:uppercase; letter-spacing:0.6px; color:#bbb; margin:0 0 12px; }
  table { border-collapse:collapse; width:100%; }
  th, td { padding:8px 10px; border-bottom:1px solid #2a2a2a; text-align:left; font-size:13px; }
  th { font-size:11px; text-transform:uppercase; color:#888; letter-spacing:0.5px; }
  tr.role-editor td.role-cell { color:#9c9; }
  tr.role-viewer td.role-cell { color:#9bf; }
  .badge { display:inline-block; padding:2px 6px; border-radius:3px; background:#2a2a2a; color:#bbb; font-size:11px; }
  .muted { color:#888; }
  .row { display:flex; gap:8px; align-items:center; margin-bottom:8px; }
  .row label { color:#aaa; font-size:12px; min-width:90px; }
  input[type=text], input[type=email], input[type=password], select { background:#111; color:#eee; border:1px solid #444;
    border-radius:4px; padding:6px 8px; font:inherit; font-size:13px; min-width:200px; }
  button { background:#2a2a2a; color:#eee; border:1px solid #444; border-radius:4px; padding:6px 12px; font:inherit; font-size:13px; cursor:pointer; }
  button.primary { background:#007acc; border-color:#007acc; color:#fff; }
  button.danger { background:#5a2222; border-color:#7a2a2a; color:#fff; }
  button:hover { filter:brightness(1.1); }
  #count { color:#888; font-size:13px; }
  .err { color:#ff8080; margin-bottom:8px; min-height:18px; }
  .ok  { color:#9c9; font-size:12px; margin-left:6px; }
  .mode-help { color:#888; font-size:12px; margin:-4px 0 12px; }
  /* Sortable headers: chevron after the active column indicates direction. */
  th.sortable { cursor:pointer; user-select:none; }
  th.sortable:hover { color:#ddd; }
  th.sortable .arrow { color:#888; margin-left:4px; font-size:10px; }
  /* Stale rows: heartbeat stopped; row stays visible but visually faded. */
  tr.stale td { color:#666; }
  tr.stale td .badge { opacity:0.5; }
  .toolbar { display:flex; gap:14px; align-items:center; margin-bottom:8px; font-size:13px; }
  .toolbar label { color:#aaa; cursor:pointer; }
  /* Asset picker modal — self-contained; mirrors the editor's "pick from
     assets/" flow but without pulling in the editor's shared component. */
  .modal-backdrop { position:fixed; inset:0; background:rgba(0,0,0,0.6); display:none; align-items:center; justify-content:center; z-index:50; }
  .modal-backdrop.open { display:flex; }
  .modal { background:#1e1e1e; border:1px solid #3a3a3a; border-radius:8px; width:min(720px,90vw); max-height:80vh; display:flex; flex-direction:column; }
  .modal header { padding:12px 16px; border-bottom:1px solid #2a2a2a; display:flex; align-items:center; gap:12px; }
  .modal header h3 { margin:0; font-size:14px; }
  .modal header .close { margin-left:auto; }
  .modal .body { padding:14px 16px; overflow:auto; }
  .asset-grid { display:grid; grid-template-columns:repeat(auto-fill,minmax(110px,1fr)); gap:10px; }
  .asset-tile { border:1px solid #333; border-radius:6px; padding:6px; cursor:pointer; background:#161616; display:flex; flex-direction:column; gap:6px; align-items:center; }
  .asset-tile:hover { border-color:#007acc; }
  .asset-tile img { width:96px; height:72px; object-fit:contain; background:#0c0c0c; border-radius:4px; }
  .asset-tile .nm { font-size:11px; color:#bbb; word-break:break-all; text-align:center; line-height:1.2; }
  .asset-empty { color:#888; font-size:13px; }
  /* --- polish: centered column, card-style sections, collapsible panels --- */
  body { background:#161616; }
  header { background:#1c1c1c; position:sticky; top:0; z-index:10; }
  main { max-width:1080px; margin:0 auto; gap:18px; }
  section.card { background:#1e1e1e; border:1px solid #2c2c2c; border-radius:10px; padding:0; }
  section.card > h2 { display:flex; align-items:center; gap:10px; margin:0; padding:14px 18px; border-bottom:1px solid #2a2a2a; }
  section.card > h2 .chev { color:#888; font-size:11px; transition:transform .15s ease; display:inline-block; width:10px; text-align:center; }
  section.card > h2 .h2-extra { margin-left:auto; display:flex; align-items:center; gap:10px; text-transform:none; letter-spacing:normal; }
  section.card > h2 .h2-hint { margin-left:auto; font-size:11px; color:#777; text-transform:none; letter-spacing:normal; font-weight:400; }
  section.collapsible > h2 { cursor:pointer; user-select:none; }
  section.collapsible > h2:hover { background:#242424; }
  section.collapsed > h2 { border-bottom:none; }
  section.collapsed > h2 .chev { transform:rotate(-90deg); }
  section:not(.collapsed) > h2 .h2-hint { display:none; }
  section.card .section-body { padding:16px 18px; }
  section.collapsed .section-body { display:none; }
</style>
</head><body>
<header>
  <h1>Admin</h1>
  <span class="links" style="margin-left:auto;">
    <a href="/editor" target="_blank">Editor</a>
    <a href="/presenter" target="_blank">Presenter</a>
    <a href="/view" target="_blank">Viewer</a>
  </span>
</header>
<main>
  <div id="noadmin-note" class="mode-help" hidden style="margin:0;padding:10px 12px;border:1px solid #5a4a1a;background:#2a2412;color:#e8d9a8;border-radius:6px;">
    Server is running with <code>--no-admin</code>: all passcode checks are disabled, so Admin Passcode, Admin Users and Viewer Access have no effect
    and are hidden. Restart without <code>--no-admin</code> to manage access.
  </div>
  <section class="card">
    <h2>Connections
      <span class="h2-extra"><span id="count"></span><button id="export-csv">Export CSV</button></span>
    </h2>
    <div class="section-body">
      <div id="conn-err" class="err"></div>
      <div class="toolbar">
        <label><input type="checkbox" id="keep-stale"> Keep entries after heartbeat stops</label>
      </div>
      <table>
        <thead><tr id="conn-head"></tr></thead>
        <tbody id="rows"></tbody>
      </table>
    </div>
  </section>

  <section class="card collapsible collapsed" id="sec-passcode">
    <h2><span class="chev">▾</span>Admin Passcode <span class="h2-hint">click to reveal</span></h2>
    <div class="section-body">
      <div id="ap-err" class="err"></div>
      <div class="mode-help" style="margin:-4px 0 12px;">Rotates the editor passcode stored in <code>.passcode.json</code>. You must enter the current passcode to confirm.</div>
      <div class="row">
        <label for="ap-old">Current</label>
        <input type="password" id="ap-old" autocomplete="current-password" placeholder="current passcode">
      </div>
      <div class="row">
        <label for="ap-new">New</label>
        <input type="password" id="ap-new" autocomplete="new-password" placeholder="new passcode (min 10)">
      </div>
      <div class="row">
        <label for="ap-new2">Confirm</label>
        <input type="password" id="ap-new2" autocomplete="new-password" placeholder="repeat new passcode">
        <button id="ap-save" class="primary">Change passcode</button>
        <span id="ap-saved" class="ok"></span>
      </div>
    </div>
  </section>

  <section class="card collapsible collapsed" id="sec-users">
    <h2><span class="chev">▾</span>Admin Users <span class="h2-hint">click to reveal</span></h2>
    <div class="section-body">
    <div id="au-err" class="err"></div>
    <div class="mode-help" style="margin:-4px 0 12px;">Named editors, each with their own password (stored hashed in
      <code>.admin-users.json</code>). They open a full editor session just like the shared passcode above,
      but can be revoked individually — safer than sharing one secret. The shared passcode keeps working
      regardless. <b>Name</b> is shown in place of the email, and <b>Image URL</b> replaces the Gravatar,
      on presence avatars and in the Connections table.</div>
    <div class="row">
      <label for="au-user">Username</label>
      <input type="text" id="au-user" placeholder="alice@example.com">
      <input type="password" id="au-pass" placeholder="password" autocomplete="new-password">
    </div>
    <div class="row">
      <label for="au-name">Name</label>
      <input type="text" id="au-name" placeholder="Alice Smith — shown instead of email">
    </div>
    <div class="row">
      <label for="au-image">Image</label>
      <input type="text" id="au-image" placeholder="https://… or assets/… — shown instead of Gravatar">
      <button id="au-image-browse" type="button" title="Pick from assets/">Browse…</button>
      <button id="au-add" class="primary">Add / update</button>
      <button id="au-clear">Clear</button>
      <span id="au-editing" class="muted" style="font-size:12px;"></span>
      <span id="au-saved" class="ok"></span>
    </div>
    <div class="mode-help" style="margin:-2px 0 10px;">New user: password required (min 10). Editing an existing user: leave password blank to keep it. Click a row to load it for editing.</div>
    <table>
      <thead><tr><th></th><th>Name</th><th>Username</th><th></th></tr></thead>
      <tbody id="au-rows"></tbody>
    </table>
    </div>
  </section>

  <section class="card collapsible collapsed" id="sec-viewer">
    <h2><span class="chev">▾</span>Viewer Access <span class="h2-hint">click to reveal</span></h2>
    <div class="section-body">
    <div id="va-err" class="err"></div>
    <div class="row">
      <label for="va-mode">Mode</label>
      <select id="va-mode">
        <option value="off">Off — anyone can view (default)</option>
        <option value="shared">Shared passcode — one secret for all viewers</option>
        <option value="users">Per-user accounts — each viewer logs in with their own username + password</option>
      </select>
      <span id="va-mode-saved" class="ok"></span>
    </div>
    <div class="mode-help" id="va-mode-help"></div>

    <div id="va-shared" hidden>
      <div class="row">
        <label for="va-shared-pass">Passcode</label>
        <input type="password" id="va-shared-pass" placeholder="(at least 10 chars)" autocomplete="new-password">
        <button id="va-shared-save" class="primary">Save passcode</button>
        <span id="va-shared-saved" class="ok"></span>
      </div>
    </div>

    <div id="va-users" hidden>
      <div class="row">
        <label for="va-user-name">Username</label>
        <input type="text" id="va-user-name" placeholder="alice@example.com">
        <input type="password" id="va-user-pass" placeholder="password (min 10)" autocomplete="new-password">
        <button id="va-user-add" class="primary">Add / update</button>
        <span id="va-user-saved" class="ok"></span>
      </div>
      <table>
        <thead><tr><th>Username</th><th></th></tr></thead>
        <tbody id="va-user-rows"></tbody>
      </table>
    </div>

    <div id="va-fields-section" hidden style="margin-top:18px;">
      <h3 style="font-size:13px;color:#bbb;margin:0 0 6px;">Extra inputs on login</h3>
      <div class="mode-help" style="margin:0 0 8px;">Collected per session and shown in the Connections table. Values are not persisted past the session.</div>
      <table>
        <thead><tr>
          <th>Name</th><th>Label</th><th>Type</th><th>Required</th><th>Placeholder</th><th></th>
        </tr></thead>
        <tbody id="va-fields-rows"></tbody>
      </table>
      <div style="margin-top:8px;display:flex;gap:8px;align-items:center;">
        <button id="va-fields-add">+ Add field</button>
        <button id="va-fields-save" class="primary">Save fields</button>
        <span id="va-fields-saved" class="ok"></span>
      </div>
    </div>
    </div>
  </section>
</main>

<div id="au-asset-modal" class="modal-backdrop">
  <div class="modal" role="dialog" aria-modal="true" aria-label="Pick image from assets">
    <header>
      <h3>Pick image from assets/</h3>
      <input type="file" id="au-asset-file" accept="image/*" style="display:none">
      <div style="margin-left:auto;display:flex;gap:8px;">
        <button id="au-asset-upload" class="primary">Upload image…</button>
        <button id="au-asset-close">Close</button>
      </div>
    </header>
    <div class="body">
      <div id="au-asset-err" class="err"></div>
      <div id="au-asset-grid" class="asset-grid"></div>
    </div>
  </div>
</div>

<script src="/static/auth.js"></script>
<script>
  const $ = id => document.getElementById(id);

  // ---------- Collapsible sections ----------
  // Admin Passcode, Admin Users and Viewer Access start collapsed (sensitive
  // or rarely touched); clicking the header toggles them. The data behind them
  // still loads on page load — it's just hidden until revealed. Per-section
  // open/closed state is remembered per browser in localStorage, keyed by the
  // section id, so a chosen layout sticks across reloads. Sections fall back to
  // their authored (collapsed) default when no preference is stored.
  const collapseKey = id => 'slides.admin.collapsed.' + id;
  document.querySelectorAll('section.collapsible').forEach(sec => {
    let saved = null;
    try { saved = localStorage.getItem(collapseKey(sec.id)); } catch {}
    if (saved === '1') sec.classList.add('collapsed');
    else if (saved === '0') sec.classList.remove('collapsed');
    const h = sec.querySelector('h2');
    if (h) h.addEventListener('click', () => {
      const collapsed = sec.classList.toggle('collapsed');
      try { localStorage.setItem(collapseKey(sec.id), collapsed ? '1' : '0'); } catch {}
    });
  });

  // ---------- Connections ----------
  // lastSnapshot is the freshest server response; CSV export reads from
  // it so the file matches what's on screen right now.
  let lastSnapshot = null;
  // currentFields are the deck's configured login extras. Populated from
  // /api/viewer/status on load (and after the admin saves new fields).
  // Each entry adds a sortable column to the connections table.
  let currentFields = [];

  // FIXED_COLS are the always-present columns in the connections table.
  // Field columns are appended dynamically per currentFields. Splitting
  // them this way keeps sort keys, CSV export, and table headers
  // generated from a single source of truth.
  const FIXED_COLS = [
    { key: 'username', label: 'User' },
    { key: 'role',     label: 'Role' },
    { key: 'page',     label: 'Page' },
    { key: 'device',   label: 'Device' },
    { key: 'os',       label: 'OS' },
    { key: 'browser',  label: 'Browser' },
    { key: 'slideId',  label: 'Slide' },
    { key: 'lastSeen', label: 'Last seen' },
  ];

  function allCols() {
    return FIXED_COLS.concat(
      currentFields.map(f => ({ key: 'field:' + f.name, label: f.label, fieldName: f.name }))
    );
  }

  // renderConnHeader rebuilds the <thead> row. Called on init and after
  // the field list changes; the click handlers attach to the freshly
  // built elements so we don't have to manage them piecemeal.
  function renderConnHeader() {
    const head = $('conn-head');
    head.innerHTML = '';
    allCols().forEach(c => {
      const th = document.createElement('th');
      th.className = 'sortable';
      th.dataset.key = c.key;
      th.textContent = c.label + ' ';
      const arrow = document.createElement('span');
      arrow.className = 'arrow';
      th.appendChild(arrow);
      th.addEventListener('click', () => {
        if (sortKey === c.key) {
          sortDir = sortDir === 'asc' ? 'desc' : 'asc';
        } else {
          sortKey = c.key;
          sortDir = (c.key === 'lastSeen') ? 'desc' : 'asc';
        }
        renderConnections();
      });
      head.appendChild(th);
    });
    updateSortIndicators();
  }
  // history is the union of every session we've seen since page load,
  // keyed by sessionId. Each entry carries a "live" flag (was in the
  // last server snapshot) plus the last connection payload we saw, so
  // "X ago" still renders accurately after a session expires server-
  // side. Used to support "keep entries after heartbeat stops" — without
  // it, the server's 10s TTL would silently drop rows.
  const history = new Map();
  // Sort state: column key + direction. Default mirrors what the server
  // already sorts by (newest activity first) so the initial render
  // matches operator expectations from before this change.
  let sortKey = 'lastSeen';
  let sortDir = 'desc';

  function fmtAgo(ms, now) {
    const d = Math.max(0, (now - ms) / 1000);
    if (d < 5) return 'just now';
    if (d < 60) return Math.floor(d) + 's ago';
    if (d < 3600) return Math.floor(d/60) + 'm ago';
    return Math.floor(d/3600) + 'h ago';
  }

  // sortValue extracts the comparable key for a connection row. Strings
  // are lowered for case-insensitive sort; numbers stay numeric so
  // "Last seen" orders correctly. Missing values land at the bottom on
  // both directions so "?" rows don't bubble to the top of an asc sort.
  // Keys of the form "field:<name>" select from the per-session fields
  // map sent by the server.
  function sortValue(c, key) {
    if (key && key.indexOf('field:') === 0) {
      const name = key.slice(6);
      return ((c.fields && c.fields[name]) || '').toLowerCase();
    }
    const ua = c.ua || {};
    switch (key) {
      case 'username': return (c.displayName || c.username || '').toLowerCase();
      case 'role':     return (c.role || '').toLowerCase();
      case 'page':     return (c.page || '').toLowerCase();
      case 'device':   return (ua.device || '').toLowerCase();
      case 'os':       return (ua.os || '').toLowerCase();
      case 'browser':  return (ua.browser || '').toLowerCase();
      case 'slideId':  return (c.slideId || '').toLowerCase();
      case 'lastSeen': return c.lastSeen || 0;
    }
    return '';
  }

  function cmp(a, b) {
    if (a === b) return 0;
    if (a === '' || a === null || a === undefined) return 1;
    if (b === '' || b === null || b === undefined) return -1;
    return a < b ? -1 : 1;
  }

  // updateSortIndicators paints the chevron on the active column header
  // and clears the others. Cheap to call on every render.
  function updateSortIndicators() {
    document.querySelectorAll('th.sortable').forEach(th => {
      const arrow = th.querySelector('.arrow');
      if (!arrow) return;
      arrow.textContent = th.dataset.key === sortKey
        ? (sortDir === 'asc' ? '▲' : '▼') : '';
    });
  }

  // renderConnections paints the table from the merged history map.
  // Filtering by keep-stale, sorting, and "X ago" rendering all happen
  // here — the fetch loop just feeds data in and asks for a redraw.
  function renderConnections() {
    const keepStale = $('keep-stale').checked;
    const now = (lastSnapshot && lastSnapshot.now) || Date.now();
    let entries = Array.from(history.values());
    if (!keepStale) entries = entries.filter(e => e.live);
    entries.sort((x, y) => {
      const r = cmp(sortValue(x, sortKey), sortValue(y, sortKey));
      return sortDir === 'asc' ? r : -r;
    });

    const rows = $('rows');
    rows.innerHTML = '';
    entries.forEach(c => {
      const tr = document.createElement('tr');
      tr.className = 'role-' + (c.role || 'unknown');
      if (!c.live) tr.classList.add('stale');
      const ua = c.ua || {};
      const make = (text, html) => {
        const td = document.createElement('td');
        if (html) td.innerHTML = html; else td.textContent = text;
        return td;
      };
      // Show the configured display name when present; keep the email as a
      // hover title so the operator can still see the underlying account.
      const userTd = make(c.displayName || c.username || '(anon)');
      if (c.displayName && c.username) userTd.title = c.username;
      tr.appendChild(userTd);
      const roleTd = make(null, '<span class="badge">' + (c.role || '?') + '</span>');
      roleTd.classList.add('role-cell');
      tr.appendChild(roleTd);
      tr.appendChild(make(c.page || '—'));
      tr.appendChild(make(ua.device || '?'));
      tr.appendChild(make(ua.os || '?'));
      tr.appendChild(make(ua.browser || '?'));
      tr.appendChild(make(c.slideId || '—'));
      const ago = fmtAgo(c.lastSeen, now);
      tr.appendChild(make(c.live ? ago : ago + ' (stale)'));
      // Dynamic field columns in the same order as the header.
      currentFields.forEach(f => {
        const v = (c.fields && c.fields[f.name]) || '';
        tr.appendChild(make(v || '—'));
      });
      rows.appendChild(tr);
    });

    const liveCount = Array.from(history.values()).filter(e => e.live).length;
    const total = entries.length;
    $('count').textContent = '· ' + liveCount + ' connected'
      + (keepStale && total > liveCount ? ' · ' + (total - liveCount) + ' stale' : '');
    updateSortIndicators();
  }

  async function tickConnections() {
    try {
      const r = await SlidesAuth.authedFetch('/api/admin/connections');
      if (!r.ok) { $('conn-err').textContent = 'fetch failed: ' + r.status; return; }
      $('conn-err').textContent = '';
      const j = await r.json();
      lastSnapshot = j;
      // Mark every history entry stale by default, then revive the ones
      // that appear in the snapshot. Anything that stays stale either
      // gets dropped on next render (keep-stale unchecked) or sticks
      // around with a faded row.
      history.forEach(e => { e.live = false; });
      (j.connections || []).forEach(c => {
        const copy = Object.assign({}, c, { live: true });
        history.set(c.sessionId, copy);
      });
      renderConnections();
    } catch (e) {
      $('conn-err').textContent = 'network error: ' + e.message;
    }
  }

  // Header click handlers are attached inside renderConnHeader since the
  // <th> elements are built dynamically (fixed cols + per-field cols).

  $('keep-stale').addEventListener('change', renderConnections);

  renderConnHeader();
  tickConnections();
  setInterval(tickConnections, 3000);

  // ---------- CSV export ----------
  //
  // The exported file mirrors the on-screen columns plus a couple of
  // raw fields the operator may want offline (raw UA, ISO timestamp).
  // RFC 4180 quoting: wrap a field in double quotes when it contains
  // a comma, quote, newline, or CR, and escape interior quotes by
  // doubling them. csvCell does that uniformly so every field is safe.
  function csvCell(v) {
    if (v === null || v === undefined) return '';
    const s = String(v);
    if (/[",\r\n]/.test(s)) return '"' + s.replace(/"/g, '""') + '"';
    return s;
  }
  function buildCSV(snap) {
    const fixedCols = ['username','name','role','page','device','os','browser','slideId','lastSeen','lastSeenISO','userAgent','sessionId'];
    const extraCols = currentFields.map(f => f.name);
    const lines = [fixedCols.concat(extraCols).join(',')];
    (snap && snap.connections || []).forEach(c => {
      const ua = c.ua || {};
      const iso = c.lastSeen ? new Date(c.lastSeen).toISOString() : '';
      const row = [
        csvCell(c.username),
        csvCell(c.displayName),
        csvCell(c.role),
        csvCell(c.page),
        csvCell(ua.device),
        csvCell(ua.os),
        csvCell(ua.browser),
        csvCell(c.slideId),
        csvCell(c.lastSeen),
        csvCell(iso),
        csvCell(ua.raw),
        csvCell(c.sessionId),
      ];
      currentFields.forEach(f => {
        row.push(csvCell(c.fields && c.fields[f.name]));
      });
      lines.push(row.join(','));
    });
    return lines.join('\r\n') + '\r\n';
  }
  $('export-csv').onclick = () => {
    if (!lastSnapshot) { $('conn-err').textContent = 'no snapshot yet — wait a moment'; return; }
    const csv = buildCSV(lastSnapshot);
    // BOM lets Excel auto-detect UTF-8 on open. Harmless for everything
    // else (Numbers, LibreOffice, command-line parsers all strip it).
    // Written as the \ufeff JS escape so this file stays plain ASCII —
    // a literal U+FEFF embedded in a Go source breaks the compiler.
    const blob = new Blob(['\ufeff' + csv], { type: 'text/csv;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    const stamp = new Date().toISOString().replace(/[:.]/g, '-').slice(0, 19);
    a.download = 'slides-connections-' + stamp + '.csv';
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  };

  // ---------- Viewer Access ----------
  const MODE_HELP = {
    off: 'Anyone with the deck URL can open the viewer. (Default.)',
    shared: 'All viewers share one passcode. Each viewer also picks a display name on login (used for the audit list above).',
    users: 'Provision each viewer below. Removing a user immediately ends their active sessions.',
  };

  function flash(elId, msg) {
    const el = $(elId);
    el.textContent = msg;
    setTimeout(() => { el.textContent = ''; }, 1500);
  }

  function applyModeUI(mode) {
    $('va-mode').value = mode;
    $('va-mode-help').textContent = MODE_HELP[mode] || '';
    $('va-shared').hidden = mode !== 'shared';
    $('va-users').hidden  = mode !== 'users';
    // Extra-input editor only makes sense when there's a gate at all,
    // so it's visible for any non-off mode.
    $('va-fields-section').hidden = mode === 'off';
    if (mode === 'users') refreshUsers();
  }

  async function loadStatus() {
    try {
      const r = await fetch('/api/viewer/status');
      if (!r.ok) return;
      const j = await r.json();
      if (j.noAdmin) {
        // Auth is disabled server-side: credential sections are dead controls.
        ['sec-passcode', 'sec-users', 'sec-viewer'].forEach(id => { $(id).hidden = true; });
        $('noadmin-note').hidden = false;
      }
      applyModeUI(j.mode || 'off');
      currentFields = (j.fields || []).map(f => Object.assign({}, f));
      renderFieldEditor();
      renderConnHeader();
      renderConnections();
    } catch {}
  }

  // ---------- Field editor ----------
  //
  // Local working copy: rows stay editable until the admin clicks "Save
  // fields". On save we POST the cleaned list and re-render — both so
  // the editor reflects server normalization (lower-cased names, trimmed
  // strings) and so a stale row index doesn't survive a server-side
  // dedupe.
  function renderFieldEditor() {
    const tbody = $('va-fields-rows');
    if (!tbody) return;
    tbody.innerHTML = '';
    currentFields.forEach((f, i) => {
      const tr = document.createElement('tr');
      tr.appendChild(td(inputEl('text', f.name, v => { currentFields[i].name = v; }, 'phone')));
      tr.appendChild(td(inputEl('text', f.label, v => { currentFields[i].label = v; }, 'Phone number')));
      tr.appendChild(td(selectEl(['text','email','tel','number'], f.type || 'text', v => { currentFields[i].type = v; })));
      tr.appendChild(td(checkboxEl(!!f.required, v => { currentFields[i].required = v; })));
      tr.appendChild(td(inputEl('text', f.placeholder || '', v => { currentFields[i].placeholder = v; }, 'optional hint')));
      const rm = document.createElement('button');
      rm.className = 'danger'; rm.textContent = 'Remove';
      rm.onclick = () => { currentFields.splice(i, 1); renderFieldEditor(); };
      tr.appendChild(td(rm));
      tbody.appendChild(tr);
    });
  }
  function td(child) { const e = document.createElement('td'); e.appendChild(child); return e; }
  function inputEl(type, value, onChange, placeholder) {
    const el = document.createElement('input');
    el.type = type; el.value = value || ''; if (placeholder) el.placeholder = placeholder;
    el.style.minWidth = '120px';
    el.oninput = () => onChange(el.value);
    return el;
  }
  function selectEl(opts, value, onChange) {
    const el = document.createElement('select');
    opts.forEach(o => {
      const opt = document.createElement('option');
      opt.value = o; opt.textContent = o;
      if (o === value) opt.selected = true;
      el.appendChild(opt);
    });
    el.onchange = () => onChange(el.value);
    return el;
  }
  function checkboxEl(value, onChange) {
    const el = document.createElement('input');
    el.type = 'checkbox'; el.checked = !!value;
    el.onchange = () => onChange(el.checked);
    return el;
  }

  $('va-fields-add').onclick = () => {
    currentFields.push({ name: '', label: '', type: 'text', required: false, placeholder: '' });
    renderFieldEditor();
  };

  $('va-fields-save').onclick = async () => {
    try {
      const r = await SlidesAuth.authedFetch('/api/deck/viewer-auth', {
        method: 'PUT', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ fields: currentFields }),
      });
      if (!r.ok) { $('va-err').textContent = await r.text(); return; }
      $('va-err').textContent = '';
      // Pull fresh state so server-side normalization (lower-casing,
      // dedupe, type fallback) is reflected back into the editor.
      await loadStatus();
      flash('va-fields-saved', 'saved');
    } catch (e) { $('va-err').textContent = e.message; }
  };

  $('va-mode').onchange = async () => {
    const mode = $('va-mode').value;
    try {
      const r = await SlidesAuth.authedFetch('/api/deck/viewer-auth', {
        method: 'PUT', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ mode }),
      });
      if (!r.ok) { $('va-err').textContent = await r.text(); return; }
      $('va-err').textContent = '';
      applyModeUI(mode);
      flash('va-mode-saved', 'saved');
    } catch (e) { $('va-err').textContent = e.message; }
  };

  $('ap-save').onclick = async () => {
    const oldPass = $('ap-old').value;
    const newPass = $('ap-new').value;
    const newPass2 = $('ap-new2').value;
    $('ap-err').textContent = '';
    if (!oldPass) { $('ap-err').textContent = 'Enter your current passcode.'; return; }
    if (!newPass || newPass.length < 10) { $('ap-err').textContent = 'New passcode must be at least 10 characters.'; return; }
    if (newPass !== newPass2) { $('ap-err').textContent = 'New passcode and confirmation do not match.'; return; }
    if (newPass === oldPass) { $('ap-err').textContent = 'New passcode is the same as the current one.'; return; }
    try {
      const r = await SlidesAuth.authedFetch('/api/passcode/change', {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ oldPasscode: oldPass, newPasscode: newPass }),
      });
      if (!r.ok) { $('ap-err').textContent = (await r.text()) || ('HTTP ' + r.status); return; }
      $('ap-old').value = '';
      $('ap-new').value = '';
      $('ap-new2').value = '';
      flash('ap-saved', 'changed');
    } catch (e) { $('ap-err').textContent = e.message; }
  };

  // ---------- Admin users ----------
  // Build the little round avatar shown in the admin-users table: the
  // explicit image when set, else a Gravatar from the email, else a colored
  // letter. Mirrors the editor's presence-avatar fallback chain.
  // resolveImg maps a stored avatar value to a fetchable URL: http(s)/data
  // and absolute paths pass through; everything else is an assets/ path
  // served under /assets/. Mirrors the editor's assetDisplayURL.
  function resolveImg(p) {
    if (!p) return '';
    if (/^(https?:|data:)/i.test(p)) return p;
    if (p.startsWith('/')) return p;
    return '/assets/' + p.replace(/^assets\//, '');
  }

  function auAvatar(u) {
    const span = document.createElement('span');
    span.style.cssText = 'display:inline-flex;align-items:center;justify-content:center;width:24px;height:24px;border-radius:50%;background:#2a2a2a;color:#ddd;font-size:11px;overflow:hidden;';
    span.textContent = ((u.name || u.username || '?').trim()[0] || '?').toUpperCase();
    const src = u.image ? resolveImg(u.image) : gravatarFor(u.username);
    if (src) {
      const img = document.createElement('img');
      img.src = src; img.alt = '';
      img.style.cssText = 'width:100%;height:100%;object-fit:cover;';
      img.onerror = () => img.remove();
      span.textContent = '';
      span.appendChild(img);
    }
    return span;
  }

  // gravatarFor returns a synchronous Gravatar URL when crypto.subtle is
  // available, else ''. The admin page is same-origin over the editor's
  // secure context, so this resolves in practice. Cached per email.
  const gravatarCache = new Map();
  function gravatarFor(email) {
    if (!email || !email.includes('@')) return '';
    const key = email.trim().toLowerCase();
    if (gravatarCache.has(key)) return gravatarCache.get(key);
    gravatarCache.set(key, '');
    if (!window.crypto || !window.crypto.subtle) return '';
    window.crypto.subtle.digest('SHA-256', new TextEncoder().encode(key)).then(buf => {
      const hex = Array.from(new Uint8Array(buf)).map(b => b.toString(16).padStart(2, '0')).join('');
      gravatarCache.set(key, 'https://www.gravatar.com/avatar/' + hex + '?s=48&d=mp');
      refreshAdminUsers();
    }).catch(() => {});
    return '';
  }

  function loadAdminUser(u) {
    $('au-user').value  = u.username || '';
    $('au-name').value  = u.name || '';
    $('au-image').value = u.image || '';
    $('au-pass').value  = '';
    $('au-pass').placeholder = 'leave blank to keep current';
    $('au-err').textContent = '';
    // Make it obvious we're editing, not adding: relabel the save button and
    // surface which user is being edited.
    $('au-add').textContent = 'Update';
    $('au-editing').textContent = 'editing ' + (u.name || u.username);
  }

  async function refreshAdminUsers() {
    try {
      const r = await SlidesAuth.authedFetch('/api/admin/users');
      if (!r.ok) { $('au-err').textContent = 'load users: ' + r.status; return; }
      const j = await r.json();
      const tbody = $('au-rows');
      tbody.innerHTML = '';
      (j.users || []).forEach(u => {
        // Tolerate the legacy bare-string shape just in case.
        if (typeof u === 'string') u = { username: u };
        const tr = document.createElement('tr');
        tr.style.cursor = 'pointer';
        tr.title = 'Click to edit';
        const tdAv = document.createElement('td'); tdAv.appendChild(auAvatar(u));
        const tdName = document.createElement('td'); tdName.textContent = u.name || '—';
        if (!u.name) tdName.className = 'muted';
        const tdUser = document.createElement('td'); tdUser.textContent = u.username;
        tr.onclick = (e) => { if (e.target.tagName !== 'BUTTON') loadAdminUser(u); };
        const tdA = document.createElement('td');
        const btn = document.createElement('button');
        btn.className = 'danger'; btn.textContent = 'Remove';
        btn.onclick = async () => {
          const ok = confirm('Remove admin "' + (u.name || u.username) + '"? Their active editor session ends immediately. The shared passcode still works.');
          if (!ok) return;
          const rr = await SlidesAuth.authedFetch('/api/admin/users', {
            method: 'DELETE', headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ username: u.username }),
          });
          if (rr.ok) refreshAdminUsers(); else $('au-err').textContent = await rr.text();
        };
        tdA.appendChild(btn);
        tr.appendChild(tdAv); tr.appendChild(tdName); tr.appendChild(tdUser); tr.appendChild(tdA);
        tbody.appendChild(tr);
      });
    } catch (e) { $('au-err').textContent = e.message; }
  }

  $('au-clear').onclick = () => {
    $('au-user').value = ''; $('au-name').value = ''; $('au-image').value = ''; $('au-pass').value = '';
    $('au-pass').placeholder = 'password'; $('au-err').textContent = '';
    $('au-add').textContent = 'Add / update'; $('au-editing').textContent = '';
  };

  $('au-add').onclick = async () => {
    const username = $('au-user').value.trim().toLowerCase();
    const pass     = $('au-pass').value;
    const name     = $('au-name').value.trim();
    const image    = $('au-image').value.trim();
    $('au-err').textContent = '';
    if (!username) { $('au-err').textContent = 'Username required.'; return; }
    // Allow http(s) URLs or assets/ paths; reject other schemes (data:, etc).
    if (image && /^[a-z][a-z0-9+.-]*:/i.test(image) && !/^https?:/i.test(image)) {
      $('au-err').textContent = 'Image must be an http(s) URL or an assets/ path.'; return;
    }
    if (pass && pass.length < 10) { $('au-err').textContent = 'Password too short (min 10).'; return; }
    try {
      const r = await SlidesAuth.authedFetch('/api/admin/users', {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username, passcode: pass, name, image }),
      });
      if (!r.ok) { $('au-err').textContent = await r.text(); return; }
      $('au-clear').onclick();
      flash('au-saved', 'saved');
      refreshAdminUsers();
    } catch (e) { $('au-err').textContent = e.message; }
  };

  // ---------- Admin-user avatar: pick from assets/ ----------
  // Self-contained image picker: lists the deck's image assets in a modal
  // grid; clicking one drops its assets/ path into the Image field.
  function closeAuAssets() { $('au-asset-modal').classList.remove('open'); }
  $('au-image-browse').onclick = () => openAuAssets();
  $('au-asset-close').onclick = closeAuAssets;
  // Upload straight into assets/ from the picker, then select the result.
  $('au-asset-upload').onclick = () => $('au-asset-file').click();
  $('au-asset-file').onchange = async () => {
    const inp = $('au-asset-file');
    const f = inp.files && inp.files[0];
    inp.value = '';
    if (!f) return;
    $('au-asset-err').textContent = 'Uploading ' + f.name + '…';
    try {
      const fd = new FormData();
      fd.append('file', f);
      const r = await SlidesAuth.authedFetch('/api/upload', { method: 'POST', body: fd });
      if (!r.ok) { $('au-asset-err').textContent = 'upload failed: ' + (await r.text() || r.status); return; }
      const j = await r.json();
      $('au-image').value = j.path || '';
      closeAuAssets();
    } catch (e) { $('au-asset-err').textContent = e.message; }
  };
  $('au-asset-modal').addEventListener('click', e => { if (e.target === $('au-asset-modal')) closeAuAssets(); });
  document.addEventListener('keydown', e => { if (e.key === 'Escape') closeAuAssets(); });

  async function openAuAssets() {
    const grid = $('au-asset-grid');
    $('au-asset-err').textContent = '';
    grid.innerHTML = '<div class="asset-empty">Loading…</div>';
    $('au-asset-modal').classList.add('open');
    try {
      const r = await SlidesAuth.authedFetch('/api/assets');
      if (!r.ok) { $('au-asset-err').textContent = 'load assets: ' + r.status; grid.innerHTML = ''; return; }
      const imgs = (await r.json() || []).filter(a => a.isImage);
      grid.innerHTML = '';
      if (imgs.length === 0) { grid.innerHTML = '<div class="asset-empty">No image assets in this deck. Add images via the editor first.</div>'; return; }
      imgs.forEach(a => {
        const tile = document.createElement('div');
        tile.className = 'asset-tile';
        tile.title = a.path;
        const img = document.createElement('img');
        img.src = resolveImg(a.path); img.alt = a.name; img.loading = 'lazy';
        img.onerror = () => { img.style.visibility = 'hidden'; };
        const nm = document.createElement('div'); nm.className = 'nm'; nm.textContent = a.name;
        tile.appendChild(img); tile.appendChild(nm);
        tile.onclick = () => { $('au-image').value = a.path; closeAuAssets(); };
        grid.appendChild(tile);
      });
    } catch (e) { $('au-asset-err').textContent = e.message; grid.innerHTML = ''; }
  }

  $('va-shared-save').onclick = async () => {
    const pass = $('va-shared-pass').value;
    if (!pass || pass.length < 10) { $('va-err').textContent = 'Passcode too short (min 10).'; return; }
    try {
      const r = await SlidesAuth.authedFetch('/api/viewer/passcode', {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ passcode: pass }),
      });
      if (!r.ok) { $('va-err').textContent = await r.text(); return; }
      $('va-err').textContent = '';
      $('va-shared-pass').value = '';
      flash('va-shared-saved', 'saved');
    } catch (e) { $('va-err').textContent = e.message; }
  };

  async function refreshUsers() {
    try {
      const r = await SlidesAuth.authedFetch('/api/viewer/users');
      if (!r.ok) { $('va-err').textContent = 'load users: ' + r.status; return; }
      const j = await r.json();
      const tbody = $('va-user-rows');
      tbody.innerHTML = '';
      (j.users || []).forEach(name => {
        const tr = document.createElement('tr');
        const tdN = document.createElement('td'); tdN.textContent = name;
        const tdA = document.createElement('td');
        const btn = document.createElement('button');
        btn.className = 'danger'; btn.textContent = 'Remove';
        btn.onclick = async () => {
          const ok = confirm('Remove viewer "' + name + '"? Their active session ends immediately.');
          if (!ok) return;
          const rr = await SlidesAuth.authedFetch('/api/viewer/users', {
            method: 'DELETE', headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ username: name }),
          });
          if (rr.ok) refreshUsers(); else $('va-err').textContent = await rr.text();
        };
        tdA.appendChild(btn);
        tr.appendChild(tdN); tr.appendChild(tdA);
        tbody.appendChild(tr);
      });
    } catch (e) { $('va-err').textContent = e.message; }
  }

  $('va-user-add').onclick = async () => {
    const username = $('va-user-name').value.trim().toLowerCase();
    const pass     = $('va-user-pass').value;
    if (!username) { $('va-err').textContent = 'Username required.'; return; }
    if (!pass || pass.length < 10) { $('va-err').textContent = 'Passcode too short (min 10).'; return; }
    try {
      const r = await SlidesAuth.authedFetch('/api/viewer/users', {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username, passcode: pass }),
      });
      if (!r.ok) { $('va-err').textContent = await r.text(); return; }
      $('va-err').textContent = '';
      $('va-user-name').value = '';
      $('va-user-pass').value = '';
      flash('va-user-saved', 'saved');
      refreshUsers();
    } catch (e) { $('va-err').textContent = e.message; }
  };

  loadStatus();
  refreshAdminUsers();
</script>
</body></html>`)
