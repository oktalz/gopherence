package render

import (
	"strings"
	"testing"
)

func TestSliceLineWindow(t *testing.T) {
	tests := []struct {
		name    string
		content string
		start   int
		count   int
		want    string
	}{
		{"empty content, no count", "", 0, 0, ""},
		{"empty content, with count", "", 0, 5, ""},
		{"single line, no newline, take all", "abc", 0, 0, "abc"},
		{"single line, no newline, count exceeds", "abc", 0, 5, "abc"},
		{"three lines, no trailing newline, all", "a\nb\nc", 0, 0, "a\nb\nc"},
		{"three lines, with trailing newline, all", "a\nb\nc\n", 0, 0, "a\nb\nc\n"},
		{"three lines, take first two", "a\nb\nc", 0, 2, "a\nb"},
		{"three lines with trailing, take first three", "a\nb\nc\n", 0, 3, "a\nb\nc"},
		{"three lines, start at 1, all remaining", "a\nb\nc", 1, 0, "b\nc"},
		{"three lines, start at 1, take 1", "a\nb\nc", 1, 1, "b"},
		{"start past end of file", "a\nb", 5, 0, ""},
		{"start past end of file, with count", "a\nb", 5, 2, ""},
		{"negative start clamped to 0", "a\nb", -3, 1, "a"},
		{"count exceeds available lines", "a\nb\nc", 1, 99, "b\nc"},
		{"single trailing newline, start at last virtual line", "a\n", 1, 1, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sliceLineWindow([]byte(tt.content), tt.start, tt.count)
			if got != tt.want {
				t.Errorf("sliceLineWindow(%q, %d, %d) = %q, want %q",
					tt.content, tt.start, tt.count, got, tt.want)
			}

			// Cross-check against Split/Join reference with same clamping.
			lines := strings.Split(tt.content, "\n")
			start := tt.start
			if start < 0 {
				start = 0
			}
			var ref string
			if start < len(lines) {
				end := len(lines)
				if tt.count > 0 && start+tt.count < end {
					end = start + tt.count
				}
				ref = strings.Join(lines[start:end], "\n")
			}
			if got != ref {
				t.Errorf("sliceLineWindow diverges from Split/Join reference: got %q, ref %q",
					got, ref)
			}
		})
	}
}
