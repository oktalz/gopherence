package pdf

import (
	"bufio"
	"bytes"
	"io"
	"testing"
)

// chunkReader returns its data in small fixed-size pieces so io.ReadFull is
// forced to loop — catching any code that assumes one Read yields a whole frame.
type chunkReader struct {
	data []byte
	pos  int
	size int
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if c.pos >= len(c.data) {
		return 0, io.EOF
	}
	n := c.size
	if n > len(p) {
		n = len(p)
	}
	if c.pos+n > len(c.data) {
		n = len(c.data) - c.pos
	}
	copy(p, c.data[c.pos:c.pos+n])
	c.pos += n
	return n, nil
}

func TestMaskInPlaceIsItsOwnInverse(t *testing.T) {
	key := [4]byte{0xDE, 0xAD, 0xBE, 0xEF}
	orig := []byte("the quick brown fox jumps over 13 lazy dogs")
	buf := append([]byte(nil), orig...)
	maskInPlace(buf, key)
	if bytes.Equal(buf, orig) {
		t.Fatal("masking left the payload unchanged")
	}
	maskInPlace(buf, key)
	if !bytes.Equal(buf, orig) {
		t.Fatal("double-mask did not restore the payload")
	}
}

// TestFrameRoundTripLengths exercises all three length encodings (7-bit, 16-bit,
// 64-bit) and confirms write→read reproduces the payload, including reads split
// across many small chunks (io.ReadFull must reassemble).
func TestFrameRoundTripLengths(t *testing.T) {
	cases := []struct {
		name string
		size int
	}{
		{"tiny", 5},
		{"just-below-126", 125},
		{"16bit-boundary", 126},
		{"16bit-max", 0xFFFF},
		{"64bit-small", 0x10000},    // 65536 → forces the 127 path
		{"64bit-large", 300 * 1024}, // a few hundred KB, like a screenshot result
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload := make([]byte, tc.size)
			for i := range payload {
				payload[i] = byte(i*31 + 7)
			}

			var raw bytes.Buffer
			w := bufio.NewWriter(&raw)
			if err := writeFrame(w, true, opText, payload); err != nil {
				t.Fatalf("writeFrame: %v", err)
			}

			// Read back through a deliberately stingy chunk reader.
			r := bufio.NewReader(&chunkReader{data: raw.Bytes(), size: 7})
			h, err := readFrameHeader(r)
			if err != nil {
				t.Fatalf("readFrameHeader: %v", err)
			}
			if !h.fin || h.opcode != opText {
				t.Fatalf("header = %+v, want fin text", h)
			}
			if !h.masked {
				t.Fatal("client frame must be masked")
			}
			if h.length != uint64(tc.size) {
				t.Fatalf("length = %d, want %d", h.length, tc.size)
			}
			got, err := readPayload(r, h)
			if err != nil {
				t.Fatalf("readPayload: %v", err)
			}
			if !bytes.Equal(got, payload) {
				t.Fatalf("payload mismatch (len got=%d want=%d)", len(got), len(payload))
			}
		})
	}
}

func TestReadFrameHeaderRejectsBigControlFrame(t *testing.T) {
	// A close frame (0x88) claiming 200 bytes (0x7E + 16-bit 200) must be
	// rejected — control frames are capped at 125 bytes.
	raw := []byte{0x88, 0x7E, 0x00, 0xC8}
	r := bufio.NewReader(bytes.NewReader(raw))
	if _, err := readFrameHeader(r); err == nil {
		t.Fatal("expected error for oversized control frame, got nil")
	}
}

func TestReadFrameHeaderRejectsHugeLength(t *testing.T) {
	// 127 length encoding with a value above the cap must be rejected before we
	// try to allocate.
	raw := []byte{0x82, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}
	r := bufio.NewReader(bytes.NewReader(raw))
	if _, err := readFrameHeader(r); err == nil {
		t.Fatal("expected error for over-cap frame length, got nil")
	}
}
