package handlers

import (
	"fmt"
	"net/http"
	"time"
)

// presenceTTL is how long a user is considered "present" after their last
// heartbeat. Editor heartbeats every 30s, viewer every 60s, so 120s gives
// each side ~2 missed beats of slack before we drop them. Tuned for a low-
// chatter audience workflow — the heartbeats are deliberately coarse so a
// long-running deck doesn't generate constant background traffic.
const presenceTTL = 120 * time.Second

// presenceJanitor sweeps expired entries this often. Doesn't need to be
// tight — the read path filters by expiration anyway.
const presenceJanitor = 3 * time.Second

// PresenceState is one user's last broadcast position in the deck. Sent
// verbatim to every subscriber on every change.
type PresenceState struct {
	// Fields holds the extra inputs (phone, ID, etc.) the viewer entered
	// at login. Pulled from the auth token server-side so a heartbeat
	// can't add or change them — they're sealed at login time.
	Fields map[string]string `json:"fields,omitempty"`
	// UA is the best-effort parsed User-Agent (device / OS / browser). Set
	// server-side from the request header so clients can't spoof it.
	UA UAInfo `json:"ua"`
	// SessionID is unique per browser tab — distinguishes multiple tabs of
	// the same user. Generated client-side, propagated unchanged.
	SessionID string `json:"sessionId"`
	// Username is the audit-only identifier the user logged in with.
	Username string `json:"username"`
	// DisplayName is the named admin's configured display name, looked up
	// server-side from the username. Empty for shared-passcode/viewer logins
	// or admins who haven't set one — clients fall back to Username.
	DisplayName string `json:"displayName,omitempty"`
	// Image is the named admin's configured avatar URL, looked up server-side
	// from the username. Empty falls back to a Gravatar derived from Username.
	Image string `json:"image,omitempty"`
	// Color is the deterministic per-user color (hex), picked client-side
	// from a hash of the username so all of a user's tabs share it.
	Color string `json:"color,omitempty"`
	// SlideID is which slide they have open (empty = no slide focused).
	SlideID string `json:"slideId,omitempty"`
	// Role is "editor" | "viewer" | "noadmin" — recorded server-side from
	// the session token's role so a heartbeat can't claim a role it doesn't
	// hold. Drives the admin connections list.
	Role string `json:"role,omitempty"`
	// Page is which UI the heartbeat came from: "editor" | "viewer" (empty
	// for older clients and scripts). Client-declared, unlike Role, so it's
	// informational only and whitelisted — an editor-role session watching
	// the public viewer shows as role "editor", page "viewer".
	Page string `json:"page,omitempty"`
	// Selection is the list of element IDs the user has selected on SlideID.
	// Multi-select is supported; primary selection is index 0.
	Selection []string `json:"selection,omitempty"`
	// LastSeen is the server's wall-clock time of the most recent heartbeat,
	// in unix milliseconds. Subscribers don't strictly need it (the server
	// drops expired entries) but it's useful for debugging.
	LastSeen int64 `json:"lastSeen"`
}

// PresenceEvent wraps a state change for SSE delivery. Kind is "update"
// (state should be applied) or "leave" (sessionId should be removed).
type PresenceEvent struct {
	Kind  string        `json:"kind"`
	State PresenceState `json:"state"`
}

// initPresence wires up the in-memory presence hub on d. Called once from
// Register.
func (d *deps) initPresence() {
	d.presStates = map[string]PresenceState{}
	d.presSubs = map[chan []byte]struct{}{}
	go d.presenceJanitor()
}

// presenceJanitor periodically expires stale entries and broadcasts a leave
// event for each. Runs until shutdown.
func (d *deps) presenceJanitor() {
	t := time.NewTicker(presenceJanitor)
	defer t.Stop()
	for {
		select {
		case <-d.shutdownCtx.Done():
			return
		case <-t.C:
			d.expirePresence()
		}
	}
}

func (d *deps) expirePresence() {
	cutoffMs := time.Now().Add(-presenceTTL).UnixMilli()
	expired := []PresenceState{}
	d.presMu.Lock()
	for sid, st := range d.presStates {
		if st.LastSeen < cutoffMs {
			expired = append(expired, st)
			delete(d.presStates, sid)
		}
	}
	d.presMu.Unlock()
	for _, st := range expired {
		d.broadcastPresence(PresenceEvent{Kind: "leave", State: st})
	}
}

func (d *deps) broadcastPresence(ev PresenceEvent) {
	frame := sseFrame("presence", ev)
	if frame == nil {
		return
	}
	d.presSubMu.Lock()
	defer d.presSubMu.Unlock()
	for ch := range d.presSubs {
		select {
		case ch <- frame:
		default: // drop on slow consumer
		}
	}
}

// presenceHeartbeat updates one session's state and broadcasts the change.
// Body shape: { sessionId, color, slideId, selection[] }. Username is taken
// from the authenticated session, never from the body — preserves the audit
// guarantee that you can't spoof someone else's name in presence either.
func (d *deps) presenceHeartbeat(w http.ResponseWriter, r *http.Request) {
	username, role, ok := d.identityFromRequest(r)
	if !ok {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	var req struct {
		SessionID string   `json:"sessionId"`
		Color     string   `json:"color"`
		SlideID   string   `json:"slideId"`
		Selection []string `json:"selection"`
		Page      string   `json:"page"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	if req.SessionID == "" {
		http.Error(w, "missing sessionId", http.StatusBadRequest)
		return
	}
	displayName, image := d.adminIdentity(username)
	st := PresenceState{
		SessionID:   req.SessionID,
		Username:    username,
		DisplayName: displayName,
		Image:       image,
		Color:       req.Color,
		SlideID:     req.SlideID,
		Selection:   req.Selection,
		LastSeen:    time.Now().UnixMilli(),
		Role:        role,
		Page:        presencePage(req.Page),
		UA:          ParseUA(r.Header.Get("User-Agent")),
		Fields:      d.fieldsFromRequest(r),
	}
	d.presMu.Lock()
	d.presStates[req.SessionID] = st
	d.presMu.Unlock()
	d.broadcastPresence(PresenceEvent{Kind: "update", State: st})
	w.WriteHeader(http.StatusNoContent)
}

// presencePage normalises the client-declared page type to a known value;
// anything else is dropped rather than echoed to every subscriber.
func presencePage(p string) string {
	switch p {
	case "editor", "viewer":
		return p
	}
	return ""
}

// presenceLeave removes a session immediately (rather than waiting for the
// TTL). Editor calls this on tab close via navigator.sendBeacon.
func (d *deps) presenceLeave(w http.ResponseWriter, r *http.Request) {
	if _, ok := d.usernameFromRequest(r); !ok {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	var req struct {
		SessionID string `json:"sessionId"`
	}
	if !decodeJSON(w, r, maxBodySmall, &req) {
		return
	}
	if req.SessionID == "" {
		http.Error(w, "missing sessionId", http.StatusBadRequest)
		return
	}
	d.presMu.Lock()
	st, ok := d.presStates[req.SessionID]
	delete(d.presStates, req.SessionID)
	d.presMu.Unlock()
	if ok {
		d.broadcastPresence(PresenceEvent{Kind: "leave", State: st})
	}
	w.WriteHeader(http.StatusNoContent)
}

// presenceEvents is the SSE stream every editor subscribes to. On connect,
// the server replays the current state of every active user so a late-joining
// tab doesn't have to wait for everyone else's next heartbeat.
func (d *deps) presenceEvents(w http.ResponseWriter, r *http.Request) {
	if _, ok := d.usernameFromRequest(r); !ok {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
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

	ch := make(chan []byte, 64)
	d.presSubMu.Lock()
	d.presSubs[ch] = struct{}{}
	d.presSubMu.Unlock()
	defer func() {
		d.presSubMu.Lock()
		delete(d.presSubs, ch)
		d.presSubMu.Unlock()
	}()

	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	// Snapshot under lock; replay to the new subscriber.
	d.presMu.Lock()
	snapshot := make([]PresenceState, 0, len(d.presStates))
	for _, st := range d.presStates {
		snapshot = append(snapshot, st)
	}
	d.presMu.Unlock()
	for _, st := range snapshot {
		if frame := sseFrame("presence", PresenceEvent{Kind: "update", State: st}); frame != nil {
			_, _ = w.Write(frame)
		}
	}
	flusher.Flush()

	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-d.shutdownCtx.Done():
			return
		case <-ticker.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case frame, ok := <-ch:
			if !ok {
				return
			}
			_, _ = w.Write(frame)
			flusher.Flush()
		}
	}
}
