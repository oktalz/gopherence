package pdf

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"
)

// fakeServer speaks the wscodec on the server side of a net.Pipe: it reads
// masked client frames, decodes the CDP request, and replies via the handler.
// It lets us exercise cdpClient end-to-end with no real Chrome.
type fakeServer struct {
	br      *bufio.Reader
	bw      *bufio.Writer
	wmu     sync.Mutex
	handler func(id int64, method, sessionID string) any // returns the "result" object
}

func newPipePair(t *testing.T, handler func(id int64, method, sessionID string) any) (*cdpClient, *fakeServer) {
	t.Helper()
	cConn, sConn := net.Pipe()
	clientWS := &wsConn{conn: cConn, br: bufio.NewReader(cConn), bw: bufio.NewWriter(cConn)}
	srv := &fakeServer{
		br:      bufio.NewReader(sConn),
		bw:      bufio.NewWriter(sConn),
		handler: handler,
	}
	go srv.serve()
	cl := newCDPClient(clientWS)
	t.Cleanup(func() { cl.Close(); sConn.Close() })
	return cl, srv
}

func (s *fakeServer) serve() {
	for {
		h, err := readFrameHeader(s.br)
		if err != nil {
			return
		}
		payload, err := readPayload(s.br, h)
		if err != nil {
			return
		}
		if h.opcode == opClose {
			return
		}
		if h.opcode != opText {
			continue
		}
		var req cdpMessage
		if err := json.Unmarshal(payload, &req); err != nil {
			return
		}
		result := s.handler(req.ID, req.Method, req.SessionID)
		raw, _ := json.Marshal(result)
		resp, _ := json.Marshal(cdpMessage{ID: req.ID, Result: raw, SessionID: req.SessionID})
		s.send(resp)
	}
}

func (s *fakeServer) send(p []byte) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	// Server→client frames are unmasked; writeFrame masks (client side), so
	// hand-roll an unmasked text frame here.
	_ = writeServerText(s.bw, p)
}

// writeServerText writes an unmasked text frame (server role) for tests.
func writeServerText(w *bufio.Writer, p []byte) error {
	w.WriteByte(0x80 | opText)
	n := len(p)
	switch {
	case n < 126:
		w.WriteByte(byte(n))
	case n <= 0xFFFF:
		w.WriteByte(126)
		w.WriteByte(byte(n >> 8))
		w.WriteByte(byte(n))
	default:
		w.WriteByte(127)
		for i := 7; i >= 0; i-- {
			w.WriteByte(byte(n >> (8 * i)))
		}
	}
	w.Write(p)
	return w.Flush()
}

func TestCDPCallCorrelation(t *testing.T) {
	// Echo the method name back so we can verify each call got its own response.
	cl, _ := newPipePair(t, func(id int64, method, sessionID string) any {
		return map[string]any{"method": method, "session": sessionID}
	})

	ctx := context.Background()
	res, err := cl.call(ctx, "sess-1", "Page.enable", nil)
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	var got struct{ Method, Session string }
	if err := json.Unmarshal(res, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Method != "Page.enable" || got.Session != "sess-1" {
		t.Fatalf("result = %+v, want Page.enable/sess-1", got)
	}
}

func TestCDPConcurrentCalls(t *testing.T) {
	// Delay each response a little and shuffle ordering by id parity so the
	// responses come back interleaved — the client must still route each to the
	// right waiter.
	cl, _ := newPipePair(t, func(id int64, method, sessionID string) any {
		if id%2 == 0 {
			time.Sleep(15 * time.Millisecond)
		}
		return map[string]any{"id": id}
	})

	const n = 12
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := cl.call(context.Background(), "", "Test.ping", nil)
			if err != nil {
				errs <- err
				return
			}
			var got struct{ ID int64 }
			_ = json.Unmarshal(res, &got)
			if got.ID == 0 {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent call failed: %v", err)
		}
	}
}

func TestCDPContextCancelUnblocks(t *testing.T) {
	// Handler never replies (sleep past the test); the ctx cancel must unblock.
	cl, _ := newPipePair(t, func(id int64, method, sessionID string) any {
		time.Sleep(5 * time.Second)
		return map[string]any{}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := cl.call(ctx, "", "Slow.op", nil)
	if err == nil {
		t.Fatal("expected ctx error, got nil")
	}
}

func TestCDPServerCloseFailsPending(t *testing.T) {
	cConn, sConn := net.Pipe()
	clientWS := &wsConn{conn: cConn, br: bufio.NewReader(cConn), bw: bufio.NewWriter(cConn)}
	cl := newCDPClient(clientWS)
	t.Cleanup(func() { cl.Close() })

	// Close the server side after a beat; the in-flight call must error out.
	go func() {
		time.Sleep(30 * time.Millisecond)
		sConn.Close()
	}()
	_, err := cl.call(context.Background(), "", "Will.fail", nil)
	if err == nil {
		t.Fatal("expected error after server close, got nil")
	}
}
