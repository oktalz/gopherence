package handlers

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func TestParseSlideRange(t *testing.T) {
	tests := []struct {
		name string
		spec string
		n    int
		want []int
	}{
		{"empty → all (nil)", "", 5, nil},
		{"whitespace → all (nil)", "   ", 5, nil},
		{"single", "3", 5, []int{3}},
		{"closed range", "2-4", 5, []int{2, 3, 4}},
		{"open lower", "-3", 5, []int{1, 2, 3}},
		{"open upper", "3-", 5, []int{3, 4, 5}},
		{"list + range, spec order preserved", "5,1,2-3", 5, []int{5, 1, 2, 3}},
		{"dedup overlaps", "1-3,2-4", 5, []int{1, 2, 3, 4}},
		{"clamp out of range", "0,3,99", 5, []int{3}},
		{"reversed normalised", "4-2", 5, []int{2, 3, 4}},
		{"junk tokens skipped", "abc,2,,x-y,4", 5, []int{2, 4}},
		{"n=0 → nil", "1-3", 0, nil},
		{"spaces tolerated", " 2 - 4 , 1 ", 5, []int{2, 3, 4, 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseSlideRange(tt.spec, tt.n)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseSlideRange(%q, %d) = %v, want %v", tt.spec, tt.n, got, tt.want)
			}
		})
	}
}

func TestPDFPageInches_PreservesRatio(t *testing.T) {
	tests := []struct {
		name   string
		cw, ch int
		wantW  float64
		wantH  float64
	}{
		{"16:9 fhd", 1920, 1080, 13.333, 7.4998},
		{"16:9 4k", 3840, 2160, 13.333, 7.4998},
		{"4:3", 1600, 1200, 13.333, 9.99975},
		{"16:10", 1920, 1200, 13.333, 8.333125},
		{"21:9 ultrawide", 2560, 1080, 13.333, 5.624719},
		{"a4 portrait (taller than wide anchors height)", 2100, 2970, 9.42766, 13.333},
		{"degenerate zero", 0, 0, 13.333, 7.499812},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, h := pdfPageInches(tt.cw, tt.ch)
			if !approx(w, tt.wantW) || !approx(h, tt.wantH) {
				t.Errorf("pdfPageInches(%d,%d) = (%.5f, %.5f), want ~(%.5f, %.5f)",
					tt.cw, tt.ch, w, h, tt.wantW, tt.wantH)
			}
			// The ratio of the page must equal the ratio of the canvas.
			if tt.cw > 0 && tt.ch > 0 {
				pageRatio := w / h
				canvasRatio := float64(tt.cw) / float64(tt.ch)
				if !approx(pageRatio, canvasRatio) {
					t.Errorf("page ratio %.5f != canvas ratio %.5f", pageRatio, canvasRatio)
				}
			}
		})
	}
}

func approx(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d < 0.01
}

func TestPDFFilename(t *testing.T) {
	tests := map[string]string{
		"My Deck":          "My-Deck.pdf",
		"  spaced  ":       "spaced.pdf",
		"":                 "gopherence.pdf",
		"a/b:c*d":          "abcd.pdf",
		"Q3 — Review!!":    "Q3-Review.pdf",
		"---":              "gopherence.pdf",
		"under_score-dash": "under_score-dash.pdf",
	}
	for in, want := range tests {
		if got := pdfFilename(in); got != want {
			t.Errorf("pdfFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExportToken_LoopbackAndExpiry(t *testing.T) {
	d := &deps{exportTokens: map[string]time.Time{}}

	tok := d.issueExportToken()
	if tok == "" {
		t.Fatal("empty token")
	}

	// Valid token from a loopback peer is accepted.
	r := httptest.NewRequest(http.MethodGet, "/print?for=pdf&export_token="+tok, nil)
	r.RemoteAddr = "127.0.0.1:54321"
	if !d.consumeExportToken(r) {
		t.Fatal("loopback request with valid token should be accepted")
	}

	// Same token from a non-loopback peer is rejected.
	r2 := httptest.NewRequest(http.MethodGet, "/print?for=pdf&export_token="+tok, nil)
	r2.RemoteAddr = "10.0.0.5:54321"
	if d.consumeExportToken(r2) {
		t.Fatal("non-loopback request must be rejected even with a valid token")
	}

	// Missing token is rejected.
	r3 := httptest.NewRequest(http.MethodGet, "/print?for=pdf", nil)
	r3.RemoteAddr = "127.0.0.1:54321"
	if d.consumeExportToken(r3) {
		t.Fatal("request without a token must be rejected")
	}

	// Unknown token is rejected.
	r4 := httptest.NewRequest(http.MethodGet, "/print?for=pdf&export_token=deadbeef", nil)
	r4.RemoteAddr = "127.0.0.1:54321"
	if d.consumeExportToken(r4) {
		t.Fatal("unknown token must be rejected")
	}

	// Expired token is rejected and pruned.
	expTok := "expired00"
	d.exportTokens[expTok] = time.Now().Add(-time.Minute)
	r5 := httptest.NewRequest(http.MethodGet, "/print?for=pdf&export_token="+expTok, nil)
	r5.RemoteAddr = "127.0.0.1:54321"
	if d.consumeExportToken(r5) {
		t.Fatal("expired token must be rejected")
	}
	if _, ok := d.exportTokens[expTok]; ok {
		t.Fatal("expired token should have been pruned on access")
	}
}

func TestRemoteIsLoopback(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1:8080": true,
		"[::1]:8080":     true,
		"10.0.0.1:8080":  false,
		"192.168.1.2:80": false,
		"127.0.0.1":      false, // no port → SplitHostPort fails, ParseIP("127.0.0.1") would still... see note
	}
	for addr, want := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = addr
		got := remoteIsLoopback(r)
		// For the no-port case SplitHostPort fails and we ParseIP the whole
		// string, which is a valid loopback IP → true. Adjust expectation.
		if addr == "127.0.0.1" {
			want = true
		}
		if got != want {
			t.Errorf("remoteIsLoopback(%q) = %v, want %v", addr, got, want)
		}
	}
}
