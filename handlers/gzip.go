package handlers

import (
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// Gzip is a streaming compression middleware for DYNAMIC responses (the viewer
// HTML, /api/* JSON, server-rendered slide HTML). It compresses only when the
// client advertises gzip, the response is a compressible text type, and the
// body is worth it — and it deliberately stays out of the way of:
//
//   - text/event-stream (SSE: presence + terminal streams) — gzip buffering
//     would stall live updates, and Flush must reach the socket unbuffered.
//   - responses that already set Content-Encoding (the precomputed bundles and
//     the static gzip cache in package ui set it themselves, so we must not
//     double-encode).
//   - already-compressed binary types (images, fonts, audio/video, zip).
//   - Range requests, where a gzipped body would break byte-range semantics.
//
// Static files and the JS/CSS bundles compress via their own cached paths in
// package ui (so a 3 MB lib is gzipped once, not per request); this middleware
// is the catch-all for everything generated per request.
func Gzip(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !clientAcceptsGzip(r) || r.Header.Get("Range") != "" {
			h.ServeHTTP(w, r)
			return
		}
		gz := &gzipResponseWriter{ResponseWriter: w}
		defer gz.finish()
		h.ServeHTTP(gz, r)
	})
}

func clientAcceptsGzip(r *http.Request) bool {
	for part := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		if strings.EqualFold(strings.TrimSpace(strings.SplitN(part, ";", 2)[0]), "gzip") {
			return true
		}
	}
	return false
}

// gzipMinLength is the smallest body (when the handler declares a
// Content-Length up front) we bother compressing — below it the gzip framing
// overhead outweighs the savings.
const gzipMinLength = 860

// gzipPool reuses gzip.Writers across requests to avoid per-response allocation.
// DefaultCompression balances ratio against the CPU spent per dynamic response.
var gzipPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		return w
	},
}

// gzipResponseWriter decides on the first WriteHeader/Write whether to compress,
// then either streams through a pooled gzip.Writer or passes bytes straight to
// the underlying writer. It implements http.Flusher so SSE keeps flowing.
type gzipResponseWriter struct {
	http.ResponseWriter
	gw          *gzip.Writer
	wroteHeader bool
	gzipping    bool
}

func (g *gzipResponseWriter) WriteHeader(status int) {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true
	h := g.Header()

	switch {
	case status < 200 || status == http.StatusNoContent || status == http.StatusNotModified:
		// No body — nothing to compress.
	case h.Get("Content-Encoding") != "":
		// Already encoded downstream (precomputed bundle / static gzip cache).
	case !compressibleType(h.Get("Content-Type")):
	case smallContentLength(h.Get("Content-Length")):
	default:
		g.gzipping = true
	}

	// Either way the representation depends on Accept-Encoding, so shared caches
	// must key on it.
	h.Set("Vary", "Accept-Encoding")
	if g.gzipping {
		// The compressed length is unknown until we finish, and the bytes change.
		h.Del("Content-Length")
		h.Set("Content-Encoding", "gzip")
		gw, ok := gzipPool.Get().(*gzip.Writer)
		if !ok {
			gw = gzip.NewWriter(io.Discard)
		}
		g.gw = gw
		g.gw.Reset(g.ResponseWriter)
	}
	g.ResponseWriter.WriteHeader(status)
}

func (g *gzipResponseWriter) Write(b []byte) (int, error) {
	if !g.wroteHeader {
		// Mirror net/http: sniff the type from the first bytes when unset, so the
		// compressible-type test sees the same value the client will.
		if g.Header().Get("Content-Type") == "" {
			g.Header().Set("Content-Type", http.DetectContentType(b))
		}
		g.WriteHeader(http.StatusOK)
	}
	if g.gzipping {
		return g.gw.Write(b)
	}
	return g.ResponseWriter.Write(b)
}

// Flush satisfies http.Flusher. For a gzip stream we flush the compressor first
// so buffered bytes reach the client; for pass-through (incl. SSE) we just flush
// the underlying writer.
func (g *gzipResponseWriter) Flush() {
	if g.gzipping && g.gw != nil {
		_ = g.gw.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer (deadlines,
// flush) for handlers that use it instead of a direct type assertion.
func (g *gzipResponseWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func (g *gzipResponseWriter) finish() {
	if g.gw != nil {
		_ = g.gw.Close()
		gzipPool.Put(g.gw)
		g.gw = nil
	}
}

func smallContentLength(cl string) bool {
	if cl == "" {
		return false // unknown length (streamed/chunked) — compress.
	}
	n, err := strconv.Atoi(cl)
	return err == nil && n < gzipMinLength
}

// compressibleType reports whether a Content-Type is worth gzipping. text/* is
// always in; a handful of structured application/* and image/svg+xml round it
// out. text/event-stream is explicitly excluded so SSE stays unbuffered.
func compressibleType(ct string) bool {
	ct = strings.ToLower(ct)
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	ct = strings.TrimSpace(ct)
	if ct == "text/event-stream" {
		return false
	}
	if strings.HasPrefix(ct, "text/") {
		return true
	}
	switch ct {
	case "application/json",
		"application/javascript", "text/javascript",
		"application/xml", "application/xhtml+xml",
		"image/svg+xml",
		"application/manifest+json",
		"application/wasm":
		return true
	}
	return false
}
