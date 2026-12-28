package pdf

// Minimal RFC 6455 WebSocket frame codec, just enough to drive a local Chrome
// over the DevTools protocol with no external dependency. We only ever talk to
// a browser we launched on loopback, so this deliberately omits extensions
// (RSV bits, permessage-deflate), subprotocols, and anything not needed by CDP.
//
// The split from wsconn.go is intentional: these primitives take plain
// io.Reader/io.Writer (well, *bufio.*) so they're unit-testable without a
// socket — the frame-length and masking edge cases are where a hand-rolled
// client bites, so they get direct tests.

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// WebSocket opcodes (RFC 6455 §5.2).
const (
	opContinuation = 0x0
	opText         = 0x1
	opBinary       = 0x2
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xA
)

// maxFramePayload caps an inbound frame's declared length so a malformed (or
// hostile) length field can't make us allocate unbounded memory. A 4K PNG
// base64-encoded inside a CDP JSON result is a few MB; 256 MB is comfortably
// above any single legitimate frame.
const maxFramePayload = 256 << 20

// frameHeader is the parsed prefix of a WebSocket frame, everything before the
// payload bytes.
type frameHeader struct {
	length  uint64
	maskKey [4]byte
	fin     bool
	opcode  byte
	masked  bool
}

// isControl reports whether the opcode is a control frame (close/ping/pong),
// which per §5.5 must be ≤125 bytes and must not be fragmented.
func (h frameHeader) isControl() bool { return h.opcode&0x8 != 0 }

// maskInPlace XORs p with the 4-byte key, cycling the key. Masking and
// unmasking are the same operation, so this serves both directions.
func maskInPlace(p []byte, key [4]byte) {
	for i := range p {
		p[i] ^= key[i&3]
	}
}

// readFrameHeader reads and parses one frame header (through the mask key, if
// present) but not the payload. It validates the control-frame length rule and
// the payload cap.
func readFrameHeader(r *bufio.Reader) (frameHeader, error) {
	var b0, b1 byte
	var err error
	if b0, err = r.ReadByte(); err != nil {
		return frameHeader{}, err
	}
	if b1, err = r.ReadByte(); err != nil {
		return frameHeader{}, err
	}

	h := frameHeader{
		fin:    b0&0x80 != 0,
		opcode: b0 & 0x0F,
		masked: b1&0x80 != 0,
	}

	switch n := b1 & 0x7F; {
	case n < 126:
		h.length = uint64(n)
	case n == 126:
		var buf [2]byte
		if _, err = io.ReadFull(r, buf[:]); err != nil {
			return frameHeader{}, err
		}
		h.length = uint64(binary.BigEndian.Uint16(buf[:]))
	default: // 127
		var buf [8]byte
		if _, err = io.ReadFull(r, buf[:]); err != nil {
			return frameHeader{}, err
		}
		h.length = binary.BigEndian.Uint64(buf[:])
	}

	if h.length > maxFramePayload {
		return frameHeader{}, fmt.Errorf("ws: frame length %d exceeds cap %d", h.length, maxFramePayload)
	}
	if h.isControl() {
		if h.length > 125 {
			return frameHeader{}, fmt.Errorf("ws: control frame length %d > 125", h.length)
		}
		if !h.fin {
			return frameHeader{}, errors.New("ws: fragmented control frame")
		}
	}

	if h.masked {
		if _, err = io.ReadFull(r, h.maskKey[:]); err != nil {
			return frameHeader{}, err
		}
	}
	return h, nil
}

// readPayload reads exactly h.length bytes and unmasks them if needed. Uses
// io.ReadFull because a single Read is not guaranteed to return a whole frame.
func readPayload(r *bufio.Reader, h frameHeader) ([]byte, error) {
	if h.length == 0 {
		return nil, nil
	}
	p := make([]byte, h.length)
	if _, err := io.ReadFull(r, p); err != nil {
		return nil, err
	}
	if h.masked {
		maskInPlace(p, h.maskKey)
	}
	return p, nil
}

// writeFrame writes one frame. Client→server frames must be masked (§5.3); we
// generate a fresh random mask key per frame. The payload is masked into a copy
// so the caller's buffer is left untouched.
func writeFrame(w *bufio.Writer, fin bool, opcode byte, payload []byte) error {
	var b0 byte
	if fin {
		b0 = 0x80
	}
	b0 |= opcode & 0x0F
	if err := w.WriteByte(b0); err != nil {
		return err
	}

	n := len(payload)
	// MASK bit is always set on the second byte for client frames.
	switch {
	case n < 126:
		if err := w.WriteByte(0x80 | byte(n)); err != nil {
			return err
		}
	case n <= 0xFFFF:
		if err := w.WriteByte(0x80 | 126); err != nil {
			return err
		}
		var buf [2]byte
		binary.BigEndian.PutUint16(buf[:], uint16(n))
		if _, err := w.Write(buf[:]); err != nil {
			return err
		}
	default:
		if err := w.WriteByte(0x80 | 127); err != nil {
			return err
		}
		var buf [8]byte
		binary.BigEndian.PutUint64(buf[:], uint64(n))
		if _, err := w.Write(buf[:]); err != nil {
			return err
		}
	}

	var key [4]byte
	if _, err := rand.Read(key[:]); err != nil {
		return err
	}
	if _, err := w.Write(key[:]); err != nil {
		return err
	}

	if n > 0 {
		masked := make([]byte, n)
		copy(masked, payload)
		maskInPlace(masked, key)
		if _, err := w.Write(masked); err != nil {
			return err
		}
	}
	return w.Flush()
}
