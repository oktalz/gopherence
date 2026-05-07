package server

import (
	"strings"
	"testing"

	"github.com/oktalz/slides/store"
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
	// Hash must be a real bcrypt blob (decodable).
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
	// Pre-seed.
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
	// Must not contain a backslash or forward slash (Windows DOMAIN\user
	// case should be stripped to just "user").
	if strings.ContainsAny(got, `\/`) {
		t.Fatalf("defaultUsername returned a domain-prefixed value: %q", got)
	}
}
