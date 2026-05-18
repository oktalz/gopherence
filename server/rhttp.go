package server

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"os"

	rhttp "github.com/oktalz/reverse-http"
	"github.com/oktalz/slides/config"
)

// startReverseHTTP opens a reverse-http tunnel to cfg.RhttpAddr that serves
// the same handler chain used by the local listener. It is an additive option
// — the caller still runs http.Server.ListenAndServe on the local port.
//
// Returns nil when the feature is disabled (RhttpAddr empty). When enabled,
// every required field must be set; partial configuration is rejected up front
// so a misconfigured deploy fails loudly at startup instead of quietly serving
// only on localhost.
//
// The rhttp pool maintains its own reconnect loop and has no Close hook in the
// upstream API; on shutdown we rely on process exit. The tunnel-side handlers
// are the same *deps tree as the local listener, so handlers.Register's
// shutdown() callback already terminates their SSE loops before the process
// goes down.
// Returns (started, resolvedSNI, error). started=false means the feature
// was disabled (no RhttpAddr); the caller treats that as success.
func startReverseHTTP(cfg config.Config, handler http.Handler) (bool, string, error) {
	if cfg.RhttpAddr == "" {
		return false, "", nil
	}

	if cfg.RhttpCert == "" || cfg.RhttpKey == "" {
		return false, "", fmt.Errorf("reverse-http: --rhttp-cert and --rhttp-key are required when --rhttp-addr is set")
	}

	cert, err := tls.LoadX509KeyPair(cfg.RhttpCert, cfg.RhttpKey)
	if err != nil {
		return false, "", fmt.Errorf("reverse-http: load client cert/key: %w", err)
	}

	// --rhttp-ca is optional: when absent, the library falls back to the
	// system root CA bundle, which is correct for proxies whose server
	// cert is publicly trusted (e.g. Let's Encrypt). Pass an explicit CA
	// file only when the proxy uses a self-signed or internal-CA cert.
	var caPool *x509.CertPool
	if cfg.RhttpCA != "" {
		caPEM, err := os.ReadFile(cfg.RhttpCA)
		if err != nil {
			return false, "", fmt.Errorf("reverse-http: read CA bundle: %w", err)
		}
		caPool = x509.NewCertPool()
		if !caPool.AppendCertsFromPEM(caPEM) {
			return false, "", fmt.Errorf("reverse-http: CA bundle %q contained no usable certificates", cfg.RhttpCA)
		}
	}

	sni := cfg.RhttpSNI
	if sni == "" {
		// Strip the port if the user passed host:port for --rhttp-addr without
		// specifying SNI explicitly. SplitHostPort fails on bare hosts; fall
		// back to the raw value in that case.
		if host, _, splitErr := net.SplitHostPort(cfg.RhttpAddr); splitErr == nil {
			sni = host
		} else {
			sni = cfg.RhttpAddr
		}
	}

	conns := cfg.RhttpConns
	if conns <= 0 {
		conns = 1
	}

	var maxStreams uint32
	if cfg.RhttpMaxStreams > 0 {
		maxStreams = uint32(cfg.RhttpMaxStreams)
	}

	if _, err := rhttp.NewConnectionPool(rhttp.ServerOptions{
		Addr:                 cfg.RhttpAddr,
		SNIServerName:        sni,
		TLSCert:              cert,
		CACertPool:           caPool,
		Handler:              handler,
		NBConn:               conns,
		MaxConcurrentStreams: maxStreams,
	}); err != nil {
		return false, "", fmt.Errorf("reverse-http: %w", err)
	}
	// NewConnectionPool returns a sync.WaitGroup that signals first-ready; we
	// intentionally don't Wait() on it here so a slow/unreachable proxy can't
	// block the local listener from coming up. The pool reconnects on its own.

	return true, sni, nil
}
