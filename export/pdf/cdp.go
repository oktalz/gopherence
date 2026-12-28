package pdf

// A tiny Chrome DevTools Protocol client over wsConn. CDP is JSON-RPC: each
// request has a monotonic id; responses carry that id; events carry a method
// instead. We use "flattened" sessions (Target.attachToTarget{flatten:true}),
// so one connection drives many page targets — each message is tagged with a
// sessionId to route it to the right target. Events are not needed by the
// exporter (readiness is polled via Runtime.evaluate), so the reader simply
// drops them.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
)

// cdpMessage is the union envelope for everything on the wire: a response has
// id+result (or id+error); an event has method+params. sessionId is present on
// both for target-scoped traffic.
type cdpMessage struct {
	Error     *cdpError       `json:"error,omitempty"`
	Method    string          `json:"method,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	ID        int64           `json:"id,omitempty"`
}

type cdpError struct {
	Message string `json:"message"`
	Code    int    `json:"code"`
}

func (e *cdpError) Error() string { return fmt.Sprintf("cdp error %d: %s", e.Code, e.Message) }

type cdpClient struct {
	closeErr error
	ws       *wsConn
	pending  map[int64]chan cdpMessage
	done     chan struct{}
	nextID   atomic.Int64

	mu     sync.Mutex
	closed bool
}

func newCDPClient(ws *wsConn) *cdpClient {
	c := &cdpClient{
		ws:      ws,
		pending: make(map[int64]chan cdpMessage),
		done:    make(chan struct{}),
	}
	go c.readLoop()
	return c
}

// readLoop is the single reader: it demuxes responses (by id) to waiting calls
// and discards events. On any read error it latches the error and fails every
// pending call so callers unblock.
func (c *cdpClient) readLoop() {
	for {
		raw, err := c.ws.readMessage()
		if err != nil {
			c.fail(err)
			return
		}
		var msg cdpMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			c.fail(fmt.Errorf("cdp: bad message: %w", err))
			return
		}
		if msg.ID == 0 {
			continue // an event; the exporter doesn't subscribe to any
		}
		c.mu.Lock()
		ch := c.pending[msg.ID]
		delete(c.pending, msg.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- msg // buffered(1); never blocks
		}
	}
}

// fail latches err and closes out all pending calls.
func (c *cdpClient) fail(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.closeErr = err
	pending := c.pending
	c.pending = make(map[int64]chan cdpMessage)
	close(c.done)
	c.mu.Unlock()
	for _, ch := range pending {
		ch <- cdpMessage{Error: &cdpError{Message: err.Error()}}
	}
}

// call sends one CDP request and waits for its response. sessionID == ""
// targets the browser; otherwise the message is routed to that page session.
// The returned result is the raw "result" object of the response.
func (c *cdpClient) call(ctx context.Context, sessionID, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	ch := make(chan cdpMessage, 1)

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, fmt.Errorf("cdp: connection closed: %w", c.closeErr)
	}
	c.pending[id] = ch
	c.mu.Unlock()

	out := cdpMessage{ID: id, Method: method, SessionID: sessionID}
	body, err := marshalCall(out, params)
	if err != nil {
		c.dropPending(id)
		return nil, err
	}
	if err := c.ws.writeText(body); err != nil {
		c.dropPending(id)
		return nil, fmt.Errorf("cdp: write %s: %w", method, err)
	}

	select {
	case <-ctx.Done():
		c.dropPending(id)
		return nil, ctx.Err()
	case <-c.done:
		return nil, fmt.Errorf("cdp: connection closed: %w", c.closeErr)
	case msg := <-ch:
		if msg.Error != nil {
			return nil, fmt.Errorf("cdp: %s: %w", method, msg.Error)
		}
		return msg.Result, nil
	}
}

func (c *cdpClient) dropPending(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// marshalCall builds the request JSON. params is marshalled separately and
// spliced in only when non-nil, so methods that take no params omit the field
// (CDP rejects a null "params" on some commands).
func marshalCall(m cdpMessage, params any) ([]byte, error) {
	type wire struct {
		Params    any    `json:"params,omitempty"`
		Method    string `json:"method"`
		SessionID string `json:"sessionId,omitempty"`
		ID        int64  `json:"id"`
	}
	return json.Marshal(wire{ID: m.ID, Method: m.Method, Params: params, SessionID: m.SessionID})
}

// Close tears down the connection; pending calls unblock via the latched error.
func (c *cdpClient) Close() {
	c.fail(errors.New("cdp: client closed"))
	_ = c.ws.Close()
}
