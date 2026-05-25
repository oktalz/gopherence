package handlers

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestWritePrintTemplate(t *testing.T) {
	substitute := func(key string, w io.Writer) bool {
		switch key {
		case "TITLE":
			_, _ = io.WriteString(w, "My Deck")
		case "CW":
			_, _ = io.WriteString(w, "1920")
		case "SLIDES":
			_, _ = io.WriteString(w, "<section>slide1</section>")
		default:
			return false
		}
		return true
	}

	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			"single marker",
			"<title><!--TITLE--></title>",
			"<title>My Deck</title>",
		},
		{
			"multiple markers in one line",
			"w=<!--CW-->,t=<!--TITLE-->",
			"w=1920,t=My Deck",
		},
		{
			"unknown marker passes through verbatim",
			"<!--UNKNOWN-->",
			"<!--UNKNOWN-->",
		},
		{
			"multi-line HTML comment passes through verbatim",
			"a<!--\n  some comment\n  spanning lines\n-->b",
			"a<!--\n  some comment\n  spanning lines\n-->b",
		},
		{
			"mix of known/unknown markers",
			"<!--TITLE--><!--NOPE--><!--CW-->",
			"My Deck<!--NOPE-->1920",
		},
		{
			"unterminated marker emits remainder verbatim",
			"<title><!--TITLE</title>",
			"<title><!--TITLE</title>",
		},
		{
			"no markers at all",
			"<html><body>hi</body></html>",
			"<html><body>hi</body></html>",
		},
		{
			"marker with replacement containing text",
			"<body><!--SLIDES--></body>",
			"<body><section>slide1</section></body>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			writePrintTemplate(&out, []byte(tt.in), substitute)
			if got := out.String(); got != tt.want {
				t.Errorf("input %q\n got:  %q\n want: %q", tt.in, got, tt.want)
			}
		})
	}
}

// Sanity check against a representative slice of the real print template
// to make sure the legitimate <!-- Slide content... --> comment on line 166
// is preserved (passes the unknown-marker arm).
func TestWritePrintTemplate_PreservesRealComment(t *testing.T) {
	in := "<body>\n<!--\n  Slide content. Each .page contains an SVG.\n-->\n<!--SLIDES-->\n</body>"
	want := "<body>\n<!--\n  Slide content. Each .page contains an SVG.\n-->\nBODY\n</body>"
	var out bytes.Buffer
	writePrintTemplate(&out, []byte(in), func(key string, w io.Writer) bool {
		if key == "SLIDES" {
			_, _ = io.WriteString(w, "BODY")
			return true
		}
		return false
	})
	got := out.String()
	if got != want {
		t.Errorf("comment passthrough failed:\n got:  %q\n want: %q", got, want)
	}
	if !strings.Contains(got, "Slide content. Each .page contains an SVG.") {
		t.Errorf("real comment text was dropped: %q", got)
	}
}
