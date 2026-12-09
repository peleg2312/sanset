package httpx

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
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
// bundle with any number of certificates, or one DER certificate as Windows
// exports a .cer), the name to check, the lab-only skip, and legacy mode.
func TLSConfig(caFile, serverName string, insecure, legacy bool) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: insecure, ServerName: serverName} //nolint:gosec // opt-in per source for lab use
	if legacy {
		cfg.MinVersion = tls.VersionTLS10 //nolint:gosec // opt-in per source for old gear (tls_legacy)
		cfg.CipherSuites = legacySuites()
	}
	if caFile != "" {
		pool, err := LoadCAFile(caFile)
		if err != nil {
			return nil, err
		}
		cfg.RootCAs = pool
	}
	return cfg, nil
}

// LoadCAFile reads a CA bundle: PEM (several certificates, intermediates
// included, other blocks such as keys skipped) or a single DER certificate.
func LoadCAFile(path string) (*x509.CertPool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if pool.AppendCertsFromPEM(raw) {
		return pool, nil
	}
	if blk, _ := pem.Decode(raw); blk == nil {
		if certs, err := x509.ParseCertificates(raw); err == nil && len(certs) > 0 {
			for _, c := range certs {
				pool.AddCert(c)
			}
			return pool, nil
		}
	}
	return nil, fmt.Errorf("no certificates in %s (want PEM \"-----BEGIN CERTIFICATE-----\" blocks or one DER certificate)", path)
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

// ConnError is a failed call with a plain hint at the cause, for the
// source's status line and the log. It unwraps to the transport's error,
// so timeouts and net errors are still recognised.
type ConnError struct {
	Err  error
	Hint string
}

func (e *ConnError) Error() string { return e.Err.Error() + " (" + e.Hint + ")" }
func (e *ConnError) Unwrap() error { return e.Err }

// explain adds a hint to a transport error SANset can name the cause of.
func explain(err error, opt Options) error {
	if err == nil {
		return nil
	}
	if h := hint(err, opt); h != "" {
		return &ConnError{Err: err, Hint: h}
	}
	return err
}

func hint(err error, opt Options) string {
	var (
		unknown  x509.UnknownAuthorityError
		hostname x509.HostnameError
		invalid  x509.CertificateInvalidError
		dns      *net.DNSError
		rec      tls.RecordHeaderError
	)
	msg := err.Error()
	switch {
	case errors.As(err, &unknown):
		if opt.CAFile == "" {
			return "the certificate is not signed by a CA SANset trusts: set ca_file to the site CA bundle (root and intermediates, PEM); the image has no system CAs"
		}
		return "the certificate is not signed by a CA in " + opt.CAFile + ": the source's certificate or CA changed, or the bundle lacks the intermediate CA"
	case errors.As(err, &hostname):
		if opt.TLSServerName == "" {
			return "the certificate does not name the host in url: set tls_server_name to a name on the certificate"
		}
		return "the certificate does not name tls_server_name " + opt.TLSServerName
	case errors.As(err, &invalid):
		switch invalid.Reason {
		case x509.Expired:
			return "the certificate has expired or is not valid yet: renew it on the source, or check this node's clock"
		case x509.NotAuthorizedToSign:
			return "ca_file holds a certificate that is not a CA"
		}
		return "the certificate is not valid: " + invalid.Detail
	case errors.As(err, &dns) && dns.IsNotFound:
		return "the host name is not in DNS: check url, or the cluster DNS"
	case errors.As(err, &dns):
		return "DNS did not answer: check the cluster DNS"
	case errors.As(err, &rec) || strings.Contains(msg, "server gave HTTP response to HTTPS client"):
		return "the port speaks plain HTTP: use http:// in url, or the HTTPS port"
	case strings.Contains(msg, "protocol version not supported"), strings.Contains(msg, "no supported versions"),
		strings.Contains(msg, "handshake failure"), strings.Contains(msg, "insufficient security level"):
		if opt.LegacyTLS {
			return "TLS handshake refused even with tls_legacy: the source may need a client certificate, or offers no cipher Go supports"
		}
		return "TLS handshake refused: old gear that offers only TLS 1.0/1.1 or RSA-key-exchange ciphers needs tls_legacy: true (or a TLS 1.2 setting on the source)"
	case strings.Contains(msg, "connection refused"):
		return "nothing listens on that port: check url and that the service runs"
	case strings.Contains(msg, "connection reset by peer"):
		return "the source or a firewall closed the connection"
	case strings.Contains(msg, "no route to host"), strings.Contains(msg, "network is unreachable"):
		return "no route to the source: routing or firewall"
	case strings.Contains(msg, "i/o timeout") && strings.Contains(msg, "dial"):
		return "no answer to connect within 10 s: firewall dropping packets, or the host is down"
	case strings.Contains(msg, "timeout awaiting response headers"):
		return "connected, but the source sent no answer in time: it is overloaded or the request is too big"
	case strings.Contains(msg, "TLS handshake timeout"):
		return "connected, but TLS did not finish in 10 s: a proxy, a non-TLS port, or an overloaded source"
	}
	return ""
}
