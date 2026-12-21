package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Behind an authenticating proxy only the proxy's header names the user.
func TestIdentity_ProxyUserHeader(t *testing.T) {
	d := &deps{noAdmin: true, userHeader: userHeaderOption(Options{NoAdmin: true, UserHeader: "x-forwarded-user"})}
	for _, tc := range []struct {
		name, header, claimed, query, want string
	}{
		{"proxy user", "alice", "", "", "alice"},
		{"proxy wins over a browser claim", "alice", "bob", "", "alice"},
		{"no header: browser claim ignored", "", "bob", "", anonymousUser},
		{"no header: query claim ignored", "", "", "bob", anonymousUser},
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/me?username="+tc.query, nil)
		if tc.header != "" {
			r.Header.Set("X-Forwarded-User", tc.header)
		}
		if tc.claimed != "" {
			r.Header.Set("X-Slides-Username", tc.claimed)
		}
		if got, _, _ := d.identityFromRequest(r); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}

	// Without the setting, --no-admin keeps taking the browser's name.
	plain := &deps{noAdmin: true}
	r := httptest.NewRequest(http.MethodGet, "/api/me", nil)
	r.Header.Set("X-Slides-Username", "bob")
	if got, _, _ := plain.identityFromRequest(r); got != "bob" {
		t.Errorf("plain --no-admin: got %q", got)
	}
}

// The setting is ignored without --no-admin: passcode sessions decide then.
func TestUserHeaderOption_NeedsNoAdmin(t *testing.T) {
	if h := userHeaderOption(Options{UserHeader: "X-Forwarded-User"}); h != "" {
		t.Errorf("got %q without --no-admin", h)
	}
	if h := userHeaderOption(Options{NoAdmin: true, UserHeader: " x-forwarded-user "}); h != "X-Forwarded-User" {
		t.Errorf("got %q", h)
	}
}
