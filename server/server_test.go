package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/oktalz/gopherence/store"
	"golang.org/x/crypto/bcrypt"
)

func TestEnsurePasscode_GeneratesOnFirstRun(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensurePasscode(st); err != nil {
		t.Fatalf("ensurePasscode: %v", err)
	}
	p, set, err := st.ReadPasscode()
	if err != nil {
		t.Fatalf("ReadPasscode: %v", err)
	}
	if !set {
		t.Fatal("passcode not written")
	}
	if p.Username == "" {
		t.Fatal("username empty")
	}
	if p.Hash == "" {
		t.Fatal("hash empty")
	}
	// Verify hash is a valid bcrypt blob.
	if _, err := bcrypt.Cost([]byte(p.Hash)); err != nil {
		t.Fatalf("hash is not a valid bcrypt: %v", err)
	}
}

func TestEnsurePasscode_NoOpWhenAlreadySet(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Pre-seed an existing passcode.
	hash, _ := bcrypt.GenerateFromPassword([]byte("known"), 4)
	if err := st.WritePasscode(store.Passcode{Username: "preset", Hash: string(hash)}); err != nil {
		t.Fatal(err)
	}

	if err := ensurePasscode(st); err != nil {
		t.Fatalf("ensurePasscode: %v", err)
	}
	p, _, err := st.ReadPasscode()
	if err != nil {
		t.Fatal(err)
	}
	if p.Username != "preset" || p.Hash != string(hash) {
		t.Fatalf("ensurePasscode overwrote existing passcode: got %+v", p)
	}
}

func TestGeneratePasscode_Distinct(t *testing.T) {
	a, err := generatePasscode(16)
	if err != nil {
		t.Fatal(err)
	}
	b, err := generatePasscode(16)
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("two consecutive passcodes were identical — randomness is broken")
	}
	if len(a) < 16 {
		t.Fatalf("passcode too short: %q (%d chars)", a, len(a))
	}
}

func TestDefaultUsername_NotEmpty(t *testing.T) {
	got := defaultUsername()
	if got == "" {
		t.Fatal("defaultUsername returned empty string")
	}
	// Windows DOMAIN\user prefix must be stripped.
	if strings.ContainsAny(got, `\/`) {
		t.Fatalf("defaultUsername returned a domain-prefixed value: %q", got)
	}
}

func TestSetHeaders(t *testing.T) {
	var got string
	next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-User-Email") + "|" + r.Header.Get("X-Team")
	})
	h, err := setHeaders("X-User-Email=me@example.com, x-team = docs", next)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-User-Email", "other@example.com")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if got != "me@example.com|docs" {
		t.Errorf("headers = %q", got)
	}
	if _, err := setHeaders("no-value", next); err == nil {
		t.Error("a pair without = was accepted")
	}
}
