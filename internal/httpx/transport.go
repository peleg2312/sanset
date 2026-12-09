package httpx

import (
	"crypto/tls"
	"net"
	"net/http"
	"time"
)

// TransportWrapper is an Options.Transport that does not replace the
// transport httpx builds but wraps it: the wrapper sees every call (the
// probe's clock and read-only check) while the source keeps its CA,
// tls_server_name, tls_legacy and timeouts.
type TransportWrapper interface {
	http.RoundTripper
	WrapTransport(base http.RoundTripper) http.RoundTripper
}

// NewTransport is the transport New builds for opt: no proxy, opt's TLS
// settings, dial, handshake and header timeouts, keep-alive.
func NewTransport(opt Options) (*http.Transport, error) {
	tlsCfg, err := TLSConfig(opt.CAFile, opt.TLSServerName, opt.InsecureSkipVerify, opt.LegacyTLS)
	if err != nil {
		return nil, err
	}
	rht := opt.ResponseHeaderTimeout
	if rht <= 0 {
		rht = DefaultResponseHeaderTimeout
	}
	return &http.Transport{
		ResponseHeaderTimeout: rht,
		Proxy:                 nil, // dark site: never use an environment proxy
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       tlsCfg,
		TLSHandshakeTimeout:   10 * time.Second,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		// We ask for gzip ourselves so that Bytes counts what crossed the wire.
		DisableCompression: true,
	}, nil
}

// TLSConfig is the client TLS configuration of a source: its CA file (PEM
// bundle or DER, loadCAs), the name to check, the lab-only skip, and legacy
// mode (tls_legacy: TLS 1.0/1.1 and the CBC/3DES suites too).
func TLSConfig(caFile, serverName string, insecure, legacy bool) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: insecure, ServerName: serverName, CipherSuites: cipherSuites()} //nolint:gosec // opt-in per source for lab use
	if legacy {
		cfg.MinVersion = tls.VersionTLS10 //nolint:gosec // opt-in per source for old gear (tls_legacy)
		cfg.CipherSuites = legacySuites()
	}
	if caFile != "" {
		pool, err := loadCAs(caFile)
		if err != nil {
			return nil, err
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}

// legacySuites: Go's secure defaults plus the RSA-key-exchange and CBC
// suites old gear may offer alone. Setting CipherSuites explicitly is how a
// Go client opts back into the RSA key exchange it drops by default since
// Go 1.22 (crypto/tls: "tlsrsakex"). TLS 1.3 suites are not configurable
// and stay on.
func legacySuites() []uint16 {
	var ids []uint16
	for _, s := range tls.CipherSuites() {
		ids = append(ids, s.ID)
	}
	for _, s := range tls.InsecureCipherSuites() {
		switch s.ID {
		case tls.TLS_RSA_WITH_AES_128_CBC_SHA, tls.TLS_RSA_WITH_AES_256_CBC_SHA,
			tls.TLS_RSA_WITH_AES_128_GCM_SHA256, tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
			tls.TLS_RSA_WITH_AES_128_CBC_SHA256, tls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA256,
			tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA256, tls.TLS_RSA_WITH_3DES_EDE_CBC_SHA,
			tls.TLS_ECDHE_RSA_WITH_3DES_EDE_CBC_SHA:
			ids = append(ids, s.ID)
		}
	}
	// RSA key exchange and 3DES are in tls.CipherSuites() on some Go
	// versions and in InsecureCipherSuites() on others: dedupe.
	seen := map[uint16]bool{}
	out := ids[:0]
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}
