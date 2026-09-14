package handlers

import "net/http"

// SSE connection limits. The four event streams (terminal, slide, deck,
// presence) are long-lived, reachable without auth in the default
// viewer-auth-off configuration, and necessarily exempt from the server's
// WriteTimeout — so without a cap every connection pins a goroutine and a
// subscriber-map entry for as long as the client holds the socket open,
// making connection exhaustion trivial. The caps below are far above any
// legitimate load (shared-sse.js gives one connection per channel per
// BROWSER, so even a 500-viewer session sits around 2k) while bounding the
// damage a flood can do.
//
// The per-IP cap is keyed on clientIP(), which honors forwarding headers;
// on deployments where those are spoofable the global cap is the real
// backstop.
const (
	maxSSETotal = 4096 // across all streams
	maxSSEPerIP = 64   // a browser needs ≤4; 64 leaves room for NAT'd sites
)

// acquireSSESlot reserves one long-lived stream slot for this request. On
// success the caller must invoke release exactly once when the stream ends.
// On failure the 503 (with Retry-After) has already been written.
func (d *deps) acquireSSESlot(w http.ResponseWriter, r *http.Request) (release func(), ok bool) {
	ip := clientIP(r)
	d.sseMu.Lock()
	if d.sseTotal >= maxSSETotal || d.ssePerIP[ip] >= maxSSEPerIP {
		d.sseMu.Unlock()
		w.Header().Set("Retry-After", "30")
		http.Error(w, "too many concurrent event streams", http.StatusServiceUnavailable)
		return nil, false
	}
	d.sseTotal++
	d.ssePerIP[ip]++
	d.sseMu.Unlock()
	return func() {
		d.sseMu.Lock()
		d.sseTotal--
		if n := d.ssePerIP[ip]; n <= 1 {
			delete(d.ssePerIP, ip)
		} else {
			d.ssePerIP[ip] = n - 1
		}
		d.sseMu.Unlock()
	}, true
}
