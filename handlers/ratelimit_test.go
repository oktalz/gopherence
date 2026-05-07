package handlers

import (
	"net/http"
	"testing"
	"time"
)

func newTestRL() *rateLimiter {
	// Don't start the GC goroutine — it just adds noise to the tests.
	return &rateLimiter{ips: map[string]*rlEntry{}, stop: make(chan struct{})}
}

func TestRateLimiterBucketBlocksAfterCapacity(t *testing.T) {
	rl := newTestRL()
	now := time.Unix(1_000_000, 0)
	for i := 0; i < int(rlCapacity); i++ {
		ok, _ := rl.allow("1.2.3.4", now)
		if !ok {
			t.Fatalf("attempt %d unexpectedly blocked", i+1)
		}
	}
	ok, retry := rl.allow("1.2.3.4", now)
	if ok {
		t.Fatal("6th attempt should have been blocked by the bucket")
	}
	if retry <= 0 {
		t.Fatalf("expected positive retry duration, got %v", retry)
	}
}

func TestRateLimiterBucketRefills(t *testing.T) {
	rl := newTestRL()
	ip := "1.2.3.4"
	t0 := time.Unix(1_000_000, 0)
	for i := 0; i < int(rlCapacity); i++ {
		rl.allow(ip, t0)
	}
	if ok, _ := rl.allow(ip, t0); ok {
		t.Fatal("bucket should be empty")
	}
	// Refill rate is 1 token / 12s; advance 13s and the next call should pass.
	if ok, _ := rl.allow(ip, t0.Add(13*time.Second)); !ok {
		t.Fatal("bucket should have refilled one token after 13s")
	}
}

func TestRateLimiterPerIP(t *testing.T) {
	rl := newTestRL()
	now := time.Unix(1_000_000, 0)
	for i := 0; i < int(rlCapacity); i++ {
		rl.allow("1.1.1.1", now)
	}
	if ok, _ := rl.allow("1.1.1.1", now); ok {
		t.Fatal("first IP should be capped")
	}
	if ok, _ := rl.allow("2.2.2.2", now); !ok {
		t.Fatal("second IP should not be affected by the first IP's bucket")
	}
}

func TestRateLimiterBackoffAfterStreak(t *testing.T) {
	rl := newTestRL()
	ip := "9.9.9.9"
	now := time.Unix(2_000_000, 0)
	for i := 0; i < rlBackoffStart; i++ {
		rl.recordFailure(ip, now)
	}
	// At the streak threshold the backoff window is rlBackoffBase (1s).
	// Probe inside that window — bucket would otherwise allow the call.
	ok, retry := rl.allow(ip, now.Add(rlBackoffBase/2))
	if ok {
		t.Fatal("backoff should block even with full bucket")
	}
	if retry <= 0 {
		t.Fatalf("expected positive retry, got %v", retry)
	}
	// And once the window expires, the call goes through again.
	if ok, _ := rl.allow(ip, now.Add(rlBackoffBase+time.Second)); !ok {
		t.Fatal("backoff window should have lapsed")
	}
}

func TestRateLimiterBackoffGrowsAndCaps(t *testing.T) {
	rl := newTestRL()
	ip := "9.9.9.9"
	now := time.Unix(2_000_000, 0)
	// Saturate well past the doubling cap so we end at rlBackoffMax.
	for i := 0; i < rlBackoffStart+50; i++ {
		rl.recordFailure(ip, now)
	}
	rl.mu.Lock()
	dur := rl.ips[ip].blockedUntil.Sub(now)
	rl.mu.Unlock()
	if dur != rlBackoffMax {
		t.Fatalf("expected backoff capped at %v, got %v", rlBackoffMax, dur)
	}
}

func TestRateLimiterSuccessResets(t *testing.T) {
	rl := newTestRL()
	ip := "9.9.9.9"
	now := time.Unix(2_000_000, 0)
	for i := 0; i < rlBackoffStart; i++ {
		rl.recordFailure(ip, now)
	}
	rl.recordSuccess(ip, now)
	if ok, _ := rl.allow(ip, now); !ok {
		t.Fatal("success should clear the backoff and refill the bucket")
	}
}

func TestClientIPSources(t *testing.T) {
	cases := []struct {
		name       string
		remoteAddr string
		forwarded  string
		xff        string
		want       string
	}{
		{
			name:       "remote_addr_only",
			remoteAddr: "10.0.0.5:54321",
			want:       "10.0.0.5",
		},
		{
			name:       "remote_addr_ipv6",
			remoteAddr: "[2001:db8::1]:443",
			want:       "2001:db8::1",
		},
		{
			name:       "xff_single",
			remoteAddr: "127.0.0.1:1",
			xff:        "203.0.113.7",
			want:       "203.0.113.7",
		},
		{
			name:       "xff_chain_takes_leftmost",
			remoteAddr: "127.0.0.1:1",
			xff:        "203.0.113.7, 198.51.100.1, 10.0.0.1",
			want:       "203.0.113.7",
		},
		{
			name:       "xff_invalid_falls_back",
			remoteAddr: "127.0.0.1:1",
			xff:        "not-an-ip",
			want:       "127.0.0.1",
		},
		{
			name:       "forwarded_simple",
			remoteAddr: "127.0.0.1:1",
			forwarded:  "for=192.0.2.43",
			want:       "192.0.2.43",
		},
		{
			name:       "forwarded_quoted_ipv6_with_port",
			remoteAddr: "127.0.0.1:1",
			forwarded:  `for="[2001:db8::1]:4711"`,
			want:       "2001:db8::1",
		},
		{
			name:       "forwarded_with_other_params",
			remoteAddr: "127.0.0.1:1",
			forwarded:  "by=10.0.0.1; for=192.0.2.43; proto=https",
			want:       "192.0.2.43",
		},
		{
			name:       "forwarded_chain_takes_leftmost",
			remoteAddr: "127.0.0.1:1",
			forwarded:  "for=192.0.2.43, for=198.51.100.17",
			want:       "192.0.2.43",
		},
		{
			name:       "forwarded_takes_priority_over_xff",
			remoteAddr: "127.0.0.1:1",
			forwarded:  "for=192.0.2.43",
			xff:        "203.0.113.7",
			want:       "192.0.2.43",
		},
		{
			name:       "forwarded_unknown_falls_back_to_xff",
			remoteAddr: "127.0.0.1:1",
			forwarded:  "for=unknown",
			xff:        "203.0.113.7",
			want:       "203.0.113.7",
		},
		{
			name:       "forwarded_obfuscated_falls_back_to_xff",
			remoteAddr: "127.0.0.1:1",
			forwarded:  "for=_hidden",
			xff:        "203.0.113.7",
			want:       "203.0.113.7",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &http.Request{
				RemoteAddr: tc.remoteAddr,
				Header:     http.Header{},
			}
			if tc.forwarded != "" {
				r.Header.Set("Forwarded", tc.forwarded)
			}
			if tc.xff != "" {
				r.Header.Set("X-Forwarded-For", tc.xff)
			}
			if got := clientIP(r); got != tc.want {
				t.Fatalf("clientIP = %q, want %q", got, tc.want)
			}
		})
	}
}
