package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oktalz/gopherence/store"
)

// TestPresenceHeartbeatPage checks the client-declared page type is stored
// next to the token's role, and that unknown values are dropped.
func TestPresenceHeartbeatPage(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	d := &deps{st: st, tokens: map[string]authToken{}}
	d.presStates = map[string]PresenceState{}
	d.presSubs = map[chan []byte]struct{}{}
	token, _ := d.issueRoleToken("admin@example.com", roleEditor)

	for _, tc := range []struct{ sent, want string }{
		{"viewer", "viewer"},
		{"editor", "editor"},
		{"<b>admin</b>", ""},
		{"", ""},
	} {
		body := `{"sessionId":"s1","slideId":"x","page":"` + strings.ReplaceAll(tc.sent, `"`, `\"`) + `"}`
		r := httptest.NewRequest(http.MethodPost, "/api/presence/heartbeat", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		d.presenceHeartbeat(w, r)
		if w.Code != http.StatusNoContent {
			t.Fatalf("page %q: status %d: %s", tc.sent, w.Code, w.Body.String())
		}
		got := d.presStates["s1"]
		if got.Page != tc.want {
			t.Errorf("page %q: stored %q, want %q", tc.sent, got.Page, tc.want)
		}
		if got.Role != roleEditor {
			t.Errorf("page %q: role %q, want %q (role must come from the token)", tc.sent, got.Role, roleEditor)
		}
	}
}
