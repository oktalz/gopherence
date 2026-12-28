package pdf

// wsConn is a minimal WebSocket client connection over a raw net.Conn, built on
// the wscodec primitives. One reader (the cdpClient's readLoop) and any number
// of writers (serialized by wmu) per connection — which matches how we drive
// Chrome: a single demux goroutine reading, request goroutines writing.

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

// wsMagic is the RFC 6455 GUID appended to the client key when computing the
// server's expected Sec-WebSocket-Accept.
const wsMagic = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

type wsConn struct {
	conn    net.Conn
	br      *bufio.Reader
	bw      *bufio.Writer
	fragBuf []byte
	wmu     sync.Mutex // serializes all frame writes (data + control)

	// in-progress reassembly state for readMessage (single-reader, no lock).
	fragOpcode byte
}

// dialWS connects to a ws:// URL and performs the client handshake. ctx bounds
// the TCP dial and the handshake read.
func dialWS(ctx context.Context, wsURL string) (*wsConn, error) {
	u, err := url.Parse(wsURL)
	if err != nil {
		return nil, fmt.Errorf("ws: bad url %q: %w", wsURL, err)
	}
	if u.Scheme != "ws" {
		return nil, fmt.Errorf("ws: unsupported scheme %q (only ws://)", u.Scheme)
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		host += ":80"
	}

	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, fmt.Errorf("ws: dial: %w", err)
	}

	// Bound the handshake by the context deadline if there is one.
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}

	c := &wsConn{conn: conn, br: bufio.NewReader(conn), bw: bufio.NewWriter(conn)}
	if err := c.handshake(u); err != nil {
		_ = conn.Close()
		return nil, err
	}
	// Clear the handshake deadline; per-call timeouts are handled at the CDP
	// layer via context, and Chrome keeps the connection open for the run.
	_ = conn.SetDeadline(time.Time{})
	return c, nil
}

// handshake writes the client upgrade request and validates the 101 response
// and the Sec-WebSocket-Accept key. It parses the response by hand off the same
// bufio.Reader used for frames, so any bytes Chrome buffers after the handshake
// stay readable.
func (c *wsConn) handshake(u *url.URL) error {
	var k [16]byte
	if _, err := rand.Read(k[:]); err != nil {
		return err
	}
	key := base64.StdEncoding.EncodeToString(k[:])

	path := u.RequestURI()
	if path == "" {
		path = "/"
	}
	req := "GET " + path + " HTTP/1.1\r\n" +
		"Host: " + u.Host + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + key + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := c.conn.Write([]byte(req)); err != nil {
		return fmt.Errorf("ws: write handshake: %w", err)
	}

	// Status line.
	statusLine, err := c.br.ReadString('\n')
	if err != nil {
		return fmt.Errorf("ws: read status: %w", err)
	}
	if !strings.Contains(statusLine, "101") {
		return fmt.Errorf("ws: handshake not 101: %q", strings.TrimSpace(statusLine))
	}

	// Headers up to the blank line; capture Sec-WebSocket-Accept.
	var accept string
	for {
		line, err := c.br.ReadString('\n')
		if err != nil {
			return fmt.Errorf("ws: read headers: %w", err)
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			break
		}
		if k, v, ok := strings.Cut(trimmed, ":"); ok &&
			strings.EqualFold(strings.TrimSpace(k), "Sec-WebSocket-Accept") {
			accept = strings.TrimSpace(v)
		}
	}

	want := acceptKey(key)
	if accept != want {
		return fmt.Errorf("ws: bad Sec-WebSocket-Accept (got %q want %q)", accept, want)
	}
	return nil
}

// acceptKey computes the server's expected Sec-WebSocket-Accept for a client key.
func acceptKey(clientKey string) string {
	h := sha1.Sum([]byte(clientKey + wsMagic))
	return base64.StdEncoding.EncodeToString(h[:])
}

// writeText sends a single complete text message (CDP JSON is always text).
func (c *wsConn) writeText(p []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return writeFrame(c.bw, true, opText, p)
}

// writeControl sends a control frame (ping/pong/close). Payload must be ≤125
// bytes per the spec; callers honor that.
func (c *wsConn) writeControl(opcode byte, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return writeFrame(c.bw, true, opcode, payload)
}

// readMessage returns the next complete application (text/binary) message,
// reassembling continuation frames and transparently handling control frames
// (ping→pong, close→error) that may be interleaved between data fragments.
func (c *wsConn) readMessage() ([]byte, error) {
	for {
		h, err := readFrameHeader(c.br)
		if err != nil {
			return nil, err
		}
		payload, err := readPayload(c.br, h)
		if err != nil {
			return nil, err
		}

		if h.isControl() {
			switch h.opcode {
			case opPing:
				// Echo the ping payload back as a pong (§5.5.3).
				if err := c.writeControl(opPong, payload); err != nil {
					return nil, err
				}
			case opPong:
				// Unsolicited pong — ignore.
			case opClose:
				// Reply with a close (echo the status code if present) and report EOF.
				echo := payload
				if len(echo) > 2 {
					echo = echo[:2]
				}
				_ = c.writeControl(opClose, echo)
				return nil, errors.New("ws: connection closed by peer")
			}
			// Control frames never disturb an in-progress data reassembly.
			continue
		}

		// Data frame: either a standalone message or part of a fragmented one.
		switch h.opcode {
		case opText, opBinary:
			if c.fragBuf != nil {
				return nil, errors.New("ws: new data frame while a fragment is open")
			}
			if h.fin {
				return payload, nil // common case: single-frame message
			}
			c.fragOpcode = h.opcode
			c.fragBuf = payload
		case opContinuation:
			if c.fragBuf == nil {
				return nil, errors.New("ws: continuation frame with no open message")
			}
			c.fragBuf = append(c.fragBuf, payload...)
			if h.fin {
				msg := c.fragBuf
				c.fragBuf = nil
				c.fragOpcode = 0
				return msg, nil
			}
		default:
			return nil, fmt.Errorf("ws: unexpected opcode 0x%x", h.opcode)
		}
	}
}

// Close sends a best-effort close frame and tears down the TCP connection.
func (c *wsConn) Close() error {
	_ = c.writeControl(opClose, nil)
	return c.conn.Close()
}
