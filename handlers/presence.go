package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// presenceTTL is how long a user is considered "present" after their last
// heartbeat. Editor heartbeats every ~2-3s while active so 10s gives plenty
// of slack across network blips without making stale entries linger.
const presenceTTL = 10 * time.Second

// presenceJanitor sweeps expired entries this often. Doesn't need to be
// tight — the read path filters by expiration anyway.
const presenceJanitor = 3 * time.Second

// PresenceState is one user's last broadcast position in the deck. Sent
// verbatim to every subscriber on every change.
type PresenceState struct {
	// SessionID is unique per browser tab — distinguishes multiple tabs of
	// the same user. Generated client-side, propagated unchanged.
	SessionID string `json:"sessionId"`
	// Username is the audit-only identifier the user logged in with.
	Username string `json:"username"`
	// Color is the deterministic per-user color (hex), picked client-side
	// from a hash of the username so all of a user's tabs share it.
	Color string `json:"color,omitempty"`
	// SlideID is which slide they have open (empty = no slide focused).
	SlideID string `json:"slideId,omitempty"`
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
	d.presSubs = map[chan PresenceEvent]struct{}{}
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
	cutoff := time.Now().Add(-presenceTTL).UnixMilli()
	expired := []PresenceState{}
	d.presMu.Lock()
	for sid, st := range d.presStates {
		if st.LastSeen < cutoff {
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
	d.presSubMu.Lock()
	defer d.presSubMu.Unlock()
	for ch := range d.presSubs {
		select {
		case ch <- ev:
		default: // drop on slow consumer
		}
	}
}

// presenceHeartbeat updates one session's state and broadcasts the change.
// Body shape: { sessionId, color, slideId, selection[] }. Username is taken
// from the authenticated session, never from the body — preserves the audit
// guarantee that you can't spoof someone else's name in presence either.
func (d *deps) presenceHeartbeat(w http.ResponseWriter, r *http.Request) {
	username, ok := d.usernameFromRequest(r)
	if !ok {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	var req struct {
		SessionID string   `json:"sessionId"`
		Color     string   `json:"color"`
		SlideID   string   `json:"slideId"`
		Selection []string `json:"selection"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.SessionID == "" {
		http.Error(w, "missing sessionId", http.StatusBadRequest)
		return
	}
	st := PresenceState{
		SessionID: req.SessionID,
		Username:  username,
		Color:     req.Color,
		SlideID:   req.SlideID,
		Selection: req.Selection,
		LastSeen:  time.Now().UnixMilli(),
	}
	d.presMu.Lock()
	d.presStates[req.SessionID] = st
	d.presMu.Unlock()
	d.broadcastPresence(PresenceEvent{Kind: "update", State: st})
	w.WriteHeader(http.StatusNoContent)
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
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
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
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := make(chan PresenceEvent, 64)
	d.presSubMu.Lock()
	d.presSubs[ch] = struct{}{}
	d.presSubMu.Unlock()
	defer func() {
		d.presSubMu.Lock()
		delete(d.presSubs, ch)
		d.presSubMu.Unlock()
	}()

	fmt.Fprintf(w, ": connected\n\n")
	flusher.Flush()

	// Replay current state for late joiners. Snapshot under the lock so we
	// don't iterate the live map.
	d.presMu.Lock()
	snapshot := make([]PresenceState, 0, len(d.presStates))
	for _, st := range d.presStates {
		snapshot = append(snapshot, st)
	}
	d.presMu.Unlock()
	for _, st := range snapshot {
		b, _ := json.Marshal(PresenceEvent{Kind: "update", State: st})
		fmt.Fprintf(w, "event: presence\ndata: %s\n\n", b)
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
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case ev, ok := <-ch:
			if !ok {
				return
			}
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "event: presence\ndata: %s\n\n", b)
			flusher.Flush()
		}
	}
}

