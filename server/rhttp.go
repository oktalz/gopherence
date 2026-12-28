package server

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"

	"github.com/oktalz/gopherence/config"
	rhttp "github.com/oktalz/reverse-http"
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
		return false, "", errors.New("reverse-http: --rhttp-cert and --rhttp-key are required when --rhttp-addr is set")
	}

	cert, err := tls.LoadX509KeyPair(cfg.RhttpCert, cfg.RhttpKey)
	if err != nil {
		return false, "", fmt.Errorf("reverse-http: load client cert/key: %w", err)
	}

	// Optional CA: library uses system roots when nil.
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
		// Derive SNI from RhttpAddr; bare host has no port to split.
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

	_, err = rhttp.NewConnectionPool(rhttp.ServerOptions{
		Addr:                 cfg.RhttpAddr,
		SNIServerName:        sni,
		TLSCert:              cert,
		CACertPool:           caPool,
		Handler:              handler,
		NBConn:               conns,
		MaxConcurrentStreams: maxStreams,
	})
	if err != nil {
		return false, "", fmt.Errorf("reverse-http: %w", err)
	}
	// Don't Wait() on first-ready: a slow proxy must not block the local listener; pool reconnects itself.

	return true, sni, nil
}
