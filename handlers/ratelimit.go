package handlers

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// passcode-verify rate limiting. Per-IP token bucket plus exponential
// backoff after a streak of consecutive failures. In-memory only — losing
// the state on restart is acceptable per PLAN-security M3.
const (
	// Bucket: 5 attempts per minute, refilled at 1 token / 12s.
	rlCapacity   = 5.0
	rlRefillRate = rlCapacity / 60.0 // tokens per second

	// Exponential backoff kicks in once the consecutive-failure streak from
	// a single IP reaches this threshold. Block duration doubles per extra
	// failure beyond the threshold, capped at rlBackoffMax.
	rlBackoffStart = 10
	rlBackoffBase  = 1 * time.Second
	rlBackoffMax   = 1 * time.Hour

	// Entries idle longer than this are reaped by the GC goroutine so the
	// map can't grow without bound under sustained scanning.
	rlEntryTTL = 30 * time.Minute
	rlGCEvery  = 5 * time.Minute
)

type rlEntry struct {
	tokens       float64   // current bucket level
	lastRefill   time.Time // last time the bucket was refilled
	failStreak   int       // consecutive failures from this IP
	blockedUntil time.Time // backoff window — bucket is irrelevant while in effect
	lastSeen     time.Time // for GC
}

type rateLimiter struct {
	mu   sync.Mutex
	ips  map[string]*rlEntry
	stop chan struct{}
}

func newRateLimiter() *rateLimiter {
	rl := &rateLimiter{
		ips:  map[string]*rlEntry{},
		stop: make(chan struct{}),
	}
	go rl.gcLoop()
	return rl
}

func (rl *rateLimiter) shutdown() {
	close(rl.stop)
}

func (rl *rateLimiter) gcLoop() {
	t := time.NewTicker(rlGCEvery)
	defer t.Stop()
	for {
		select {
		case <-rl.stop:
			return
		case now := <-t.C:
			rl.mu.Lock()
			for k, e := range rl.ips {
				if now.Sub(e.lastSeen) > rlEntryTTL && now.After(e.blockedUntil) {
					delete(rl.ips, k)
				}
			}
			rl.mu.Unlock()
		}
	}
}

// allow checks whether `ip` may attempt a passcode verify right now.
// Returns (true, 0) if the attempt may proceed (consuming one token).
// Returns (false, retryAfter) if the caller should be rejected with 429;
// retryAfter is a non-negative duration the client should wait.
func (rl *rateLimiter) allow(ip string, now time.Time) (bool, time.Duration) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	e := rl.ips[ip]
	if e == nil {
		e = &rlEntry{tokens: rlCapacity, lastRefill: now}
		rl.ips[ip] = e
	}
	e.lastSeen = now

	// Backoff window — blocks unconditionally until expiry.
	if now.Before(e.blockedUntil) {
		return false, e.blockedUntil.Sub(now)
	}

	// Refill: add (elapsed * rate) tokens, capped at capacity.
	elapsed := now.Sub(e.lastRefill).Seconds()
	if elapsed > 0 {
		e.tokens += elapsed * rlRefillRate
		if e.tokens > rlCapacity {
			e.tokens = rlCapacity
		}
		e.lastRefill = now
	}

	if e.tokens < 1 {
		// Time until the bucket gains one full token.
		need := 1 - e.tokens
		wait := time.Duration(need/rlRefillRate*float64(time.Second)) + time.Millisecond
		return false, wait
	}
	e.tokens--
	return true, 0
}

// recordFailure bumps the consecutive-failure streak for ip and, once the
// streak crosses rlBackoffStart, sets a blockedUntil window that grows
// exponentially with each further failure.
func (rl *rateLimiter) recordFailure(ip string, now time.Time) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	e := rl.ips[ip]
	if e == nil {
		e = &rlEntry{tokens: rlCapacity, lastRefill: now}
		rl.ips[ip] = e
	}
	e.lastSeen = now
	e.failStreak++
	if e.failStreak >= rlBackoffStart {
		// extra=0 → base; each extra failure doubles. Cap at rlBackoffMax.
		extra := e.failStreak - rlBackoffStart
		dur := rlBackoffBase << extra
		if extra >= 32 || dur <= 0 || dur > rlBackoffMax {
			dur = rlBackoffMax
		}
		e.blockedUntil = now.Add(dur)
	}
}

// recordSuccess clears the streak and refills the bucket. Called after a
// passcode actually verifies.
func (rl *rateLimiter) recordSuccess(ip string, now time.Time) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	e := rl.ips[ip]
	if e == nil {
		return
	}
	e.failStreak = 0
	e.blockedUntil = time.Time{}
	e.tokens = rlCapacity
	e.lastRefill = now
	e.lastSeen = now
}

// clientIP returns the best-effort client IP for rate-limit bucketing.
//
// Resolution order:
//  1. RFC 7239 `Forwarded:` header — the leftmost `for=` parameter.
//  2. `X-Forwarded-For:` — the leftmost entry (the original client; each
//     hop appends, so the first token is the furthest from us).
//  3. `r.RemoteAddr` host.
//
// Trust model: there is no configured trusted-proxy list, so a caller on a
// direct connection can spoof these headers and choose their own bucket
// key. That is acceptable for this app's documented deployments (loopback
// or trusted LAN); the headers are honored so that a real reverse proxy
// in front (nginx/caddy/Traefik) doesn't collapse every visitor onto the
// proxy's single source IP. If this ever fronts the public internet, add
// a `--trusted-proxy <cidr>` allowlist and only consult the headers when
// `r.RemoteAddr` matches.
func clientIP(r *http.Request) string {
	if v := r.Header.Get("Forwarded"); v != "" {
		if ip := parseForwardedFor(v); ip != "" {
			return ip
		}
	}
	if v := r.Header.Get("X-Forwarded-For"); v != "" {
		// XFF is a comma-separated list; the leftmost is the original client.
		if i := strings.IndexByte(v, ','); i >= 0 {
			v = v[:i]
		}
		v = strings.TrimSpace(v)
		if ip := normalizeIP(v); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// parseForwardedFor extracts the IP from the leftmost `for=` parameter of
// an RFC 7239 Forwarded header. The header may have multiple comma-
// separated forwarding elements (one per hop); we want the first. Each
// element is a sequence of `name=value` pairs separated by `;`. The value
// may be a quoted string and may include a port (and for IPv6, brackets).
//
// Examples handled:
//
//	for=192.0.2.43
//	for="[2001:db8::1]:4711"
//	for=192.0.2.43, for=198.51.100.17
//	by=10.0.0.1; for=192.0.2.43; proto=https
func parseForwardedFor(h string) string {
	// Take the first forwarding element (leftmost client).
	if i := strings.IndexByte(h, ','); i >= 0 {
		h = h[:i]
	}
	for _, part := range strings.Split(h, ";") {
		part = strings.TrimSpace(part)
		// Case-insensitive match on the `for` parameter name.
		eq := strings.IndexByte(part, '=')
		if eq < 0 {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(part[:eq]), "for") {
			continue
		}
		val := strings.TrimSpace(part[eq+1:])
		val = strings.Trim(val, `"`)
		// Drop "unknown" / "_obfuscated" sentinels per RFC 7239 §6.
		if val == "" || val == "unknown" || strings.HasPrefix(val, "_") {
			return ""
		}
		return normalizeIP(val)
	}
	return ""
}

// normalizeIP strips an optional port and IPv6 brackets, returning the bare
// IP. Returns "" if the input doesn't parse as an IP address — we'd rather
// fall through to the next source than bucket attackers under a literal
// "garbage" key.
func normalizeIP(s string) string {
	if s == "" {
		return ""
	}
	// Bracketed IPv6 with optional port: "[::1]:1234" or "[::1]".
	if strings.HasPrefix(s, "[") {
		if host, _, err := net.SplitHostPort(s); err == nil {
			s = host
		} else if end := strings.IndexByte(s, ']'); end > 0 {
			s = s[1:end]
		}
	} else if strings.Count(s, ":") == 1 {
		// IPv4 with port. (Bare IPv6 has multiple colons and no brackets,
		// so we leave it alone.)
		if host, _, err := net.SplitHostPort(s); err == nil {
			s = host
		}
	}
	if net.ParseIP(s) == nil {
		return ""
	}
	return s
}
