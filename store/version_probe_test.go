package store

import (
	"strings"
	"testing"
)

func TestDecodeVersionFromObject(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want int64
	}{
		{"version first", `{"version":42,"id":"abc","elements":[]}`, 42},
		{"version last", `{"id":"abc","elements":[],"version":7}`, 7},
		{"version absent", `{"id":"abc","elements":[]}`, 0},
		{"value is float", `{"version":3.14}`, 0},
		{"value is string", `{"version":"42"}`, 0},
		{"not an object", `[1,2,3]`, 0},
		{"empty string", ``, 0},
		{"nested object before version", `{"theme":{"version":99},"version":1}`, 1},
		{"array before version", `{"slides":[{"version":99}],"version":2}`, 2},
		{"pretty-printed, version first", "{\n  \"version\": 5,\n  \"id\": \"abc\"\n}", 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := decodeVersionFromObject(strings.NewReader(tt.in))
			if got != tt.want {
				t.Errorf("decodeVersionFromObject(%q) = %d, want %d", tt.in, got, tt.want)
			}
		})
	}
}

// Sanity check: the streaming probe reads MORE bytes from the reader when
// version is at the end vs at the start, but in both cases returns the
// same value. This verifies the bail-out works (version-first reads
// strictly fewer bytes).
func TestDecodeVersionFromObject_BailsEarly(t *testing.T) {
	first := &countingReader{data: []byte(`{"version":7,"junk":"` + strings.Repeat("x", 5000) + `"}`)}
	last := &countingReader{data: []byte(`{"junk":"` + strings.Repeat("x", 5000) + `","version":7}`)}

	if v := decodeVersionFromObject(first); v != 7 {
		t.Fatalf("first: got %d, want 7", v)
	}
	if v := decodeVersionFromObject(last); v != 7 {
		t.Fatalf("last: got %d, want 7", v)
	}
	if first.read >= last.read {
		t.Errorf("version-first should read fewer bytes than version-last: first=%d last=%d",
			first.read, last.read)
	}
	t.Logf("version-first read %d bytes; version-last read %d bytes", first.read, last.read)
}

type countingReader struct {
	data []byte
	pos  int
	read int
}

func (r *countingReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, errEOF
	}
	n := copy(p, r.data[r.pos:])
	r.pos += n
	r.read += n
	return n, nil
}

var errEOF = errorString("EOF")

type errorString string

func (e errorString) Error() string { return string(e) }
