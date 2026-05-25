package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWriteETagIfMatch(t *testing.T) {
	tests := []struct {
		name      string
		tag       string
		ifNone    string
		want304   bool
		wantETag  string
	}{
		{"no header sets etag, returns body", "v42", "", false, `"v42"`},
		{"matching strong tag returns 304", "v42", `"v42"`, true, `"v42"`},
		{"matching weak echo returns 304", "v42", `W/"v42"`, true, `"v42"`},
		{"non-matching tag does not 304", "v42", `"v41"`, false, `"v42"`},
		{"star matches anything", "v42", `*`, true, `"v42"`},
		{"comma list with match", "v42", `"v40", "v42", "v41"`, true, `"v42"`},
		{"comma list without match", "v42", `"v40", "v41"`, false, `"v42"`},
		{"unquoted does not match quoted", "v42", `v42`, false, `"v42"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.ifNone != "" {
				req.Header.Set("If-None-Match", tt.ifNone)
			}
			rec := httptest.NewRecorder()
			got304 := writeETagIfMatch(rec, req, tt.tag)
			if got304 != tt.want304 {
				t.Errorf("304=%v, want %v", got304, tt.want304)
			}
			if rec.Header().Get("ETag") != tt.wantETag {
				t.Errorf("ETag header = %q, want %q", rec.Header().Get("ETag"), tt.wantETag)
			}
			if tt.want304 && rec.Code != http.StatusNotModified {
				t.Errorf("status = %d, want 304", rec.Code)
			}
		})
	}
}
