package handlers

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/oktalz/gopherence/store"
)

var errIDPattern = regexp.MustCompile(`\(id: [0-9a-f]{8}\)`)

func TestHttpErr_NotFound_PassesThroughCleanly(t *testing.T) {
	w := httptest.NewRecorder()
	httpErr(w, fmt.Errorf("wrap: %w", store.ErrNotFound))
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", w.Code)
	}
	if errIDPattern.MatchString(w.Body.String()) {
		t.Fatalf("ErrNotFound responses must not include an error id, got %q", w.Body.String())
	}
}

func TestHttpErr_HidesUnderlyingError(t *testing.T) {
	w := httptest.NewRecorder()
	secret := "open /home/user/.slides/.passcode.json: permission denied"
	httpErr(w, errors.New(secret))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.Code)
	}
	body := w.Body.String()
	if strings.Contains(body, secret) {
		t.Fatalf("response leaked underlying error: %q", body)
	}
	if !errIDPattern.MatchString(body) {
		t.Fatalf("response missing error id: %q", body)
	}
	if !strings.Contains(body, "internal error") {
		t.Fatalf("response missing generic prefix: %q", body)
	}
}

func TestHttpErrCode_HidesUnderlyingErrorAndUsesProvidedStatus(t *testing.T) {
	w := httptest.NewRecorder()
	secret := "EOF reading /tmp/upload-9982"
	httpErrCode(w, errors.New(secret), http.StatusBadRequest, "bad multipart")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
	body := w.Body.String()
	if strings.Contains(body, secret) {
		t.Fatalf("response leaked underlying error: %q", body)
	}
	if !strings.HasPrefix(strings.TrimSpace(body), "bad multipart") {
		t.Fatalf("response missing summary prefix: %q", body)
	}
	if !errIDPattern.MatchString(body) {
		t.Fatalf("response missing error id: %q", body)
	}
}

func TestNewErrID_Format(t *testing.T) {
	id := newErrID()
	if len(id) != 8 {
		t.Fatalf("id length = %d, want 8", len(id))
	}
	for _, c := range id {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			t.Fatalf("non-hex char in id: %q", id)
		}
	}
}
