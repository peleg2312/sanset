package upgrade

// TLS and the client allow-list of the upgrade agent (docs/upgrades.md,
// "Agent security"). The agent's port is HTTPS only. Its certificate is
// issued in memory at start by k3s' server CA (on every k3s server node,
// so the three agents and the api pods share one trust root without
// copying a key between nodes): the api pod verifies it with the
// kube-root-ca.crt ConfigMap, which k3s fills with that same CA, and the
// agents and the CLI with the CA file. The private key never touches disk.

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// Defaults of the TLS and allow-list settings.
const (
	DefaultTLSCA       = "/var/lib/rancher/k3s/server/tls/server-ca.crt"
	DefaultTLSCAKey    = "/var/lib/rancher/k3s/server/tls/server-ca.key"
	DefaultK3sConfig   = "/etc/rancher/k3s/config.yaml"
	DefaultClusterCIDR = "10.42.0.0/16"
	// certLife is how long an issued agent certificate is valid; it is
	// issued again when less than certRenew is left.
	certLife  = 365 * 24 * time.Hour
	certRenew = 30 * 24 * time.Hour
)

// ErrPlainHTTPAgent means the agent answered in plain HTTP: an agent from
// before TLS (it runs until it is restarted after an upgrade).
var ErrPlainHTTPAgent = errors.New("the upgrade agent there is an older one that speaks plain HTTP; " +
	"restart it once on that node (sudo systemctl restart sanset-upgrade-agent, or sudo ./install.sh agent " +
	"from the new bundle), see docs/upgrades.md \"Agent security\"")

// IsPlainHTTP reports whether err is a TLS handshake that got a plain
// HTTP answer.
func IsPlainHTTP(err error) bool {
	if err == nil {
		return false
	}
	var rh tls.RecordHeaderError
	// net/http turns the handshake error into text, without wrapping it.
	return errors.As(err, &rh) || errors.Is(err, ErrPlainHTTPAgent) ||
		strings.Contains(err.Error(), "server gave HTTP response to HTTPS client")
}

// plainHint adds what to do when err is an agent answering plain HTTP.
func plainHint(err error) error {
	if err != nil && IsPlainHTTP(err) && !errors.Is(err, ErrPlainHTTPAgent) {
		return fmt.Errorf("%w (%v)", ErrPlainHTTPAgent, err)
	}
	return err
}

// --- server certificate -----------------------------------------------------

// certSource gives the agent's serving certificate: the files in
// TLSCert/TLSKey when set, else one issued by the CA (TLSCA, TLSCAKey),
// issued again before it expires or when the CA file changes.
type certSource struct {
	cfg  *AgentConfig
	sans func() []string // names and IPs the certificate covers
	now  func() time.Time

	mu    sync.Mutex
	cert  *tls.Certificate
	until time.Time // renew after
	caMod time.Time
}

func (s *certSource) get() (*tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.cfg.TLSCert != "" {
		if s.cert == nil || now.After(s.until) {
			c, err := tls.LoadX509KeyPair(s.cfg.TLSCert, s.cfg.TLSKey)
			if err != nil {
				return nil, fmt.Errorf("agent certificate: %w", err)
			}
			s.cert, s.until = &c, now.Add(time.Hour) // files replaced on site are read within the hour
		}
		return s.cert, nil
	}
	var mod time.Time
	if fi, err := os.Stat(s.cfg.TLSCA); err == nil {
		mod = fi.ModTime()
	}
	if s.cert != nil && now.Before(s.until) && mod.Equal(s.caMod) {
		return s.cert, nil
	}
	c, until, err := issueCert(s.cfg.TLSCA, s.cfg.TLSCAKey, s.sans(), now)
	if err != nil {
		if s.cert != nil {
			return s.cert, nil // keep serving the last one; logged by the caller next time
		}
		return nil, err
	}
	s.cert, s.until, s.caMod = c, until, mod
	return c, nil
}

// issueCert signs a fresh P-256 server certificate for sans with the CA
// in caFile/keyFile. It returns when to issue the next one.
func issueCert(caFile, keyFile string, sans []string, now time.Time) (*tls.Certificate, time.Time, error) {
	caPEM, err := os.ReadFile(caFile)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("agent CA: %w", err)
	}
	keyPEM, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("agent CA key: %w", err)
	}
	caKey, err := parseSigner(keyPEM)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("agent CA key %s: %w", keyFile, err)
	}
	// The CA file may hold a chain (k3s with a custom CA): sign with the
	// certificate that matches the key, send the rest along.
	var ca *x509.Certificate
	var chain [][]byte
	for rest := caPEM; ; {
		var b *pem.Block
		b, rest = pem.Decode(rest)
		if b == nil {
			break
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			continue
		}
		if ca == nil && samePublicKey(c.PublicKey, caKey.Public()) {
			ca = c
		}
		chain = append(chain, b.Bytes)
	}
	if ca == nil {
		return nil, time.Time{}, fmt.Errorf("agent CA: no certificate in %s matches the key in %s", caFile, keyFile)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, time.Time{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, time.Time{}, err
	}
	notAfter := now.Add(certLife)
	if ca.NotAfter.Before(notAfter) {
		notAfter = ca.NotAfter
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "sanset-upgrade-agent"},
		NotBefore:    now.Add(-5 * time.Minute), // nodes' clocks differ a little
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	seen := map[string]bool{}
	for _, s := range sans {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		if ip := net.ParseIP(s); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, s)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("issue agent certificate: %w", err)
	}
	leaf, _ := x509.ParseCertificate(der)
	cert := &tls.Certificate{Certificate: append([][]byte{der}, chain...), PrivateKey: leafKey, Leaf: leaf}
	renew := notAfter.Add(-certRenew)
	if d := notAfter.Sub(now) / 2; renew.Before(now.Add(d)) {
		renew = now.Add(d) // a CA close to its end: try again halfway
	}
	return cert, renew, nil
}

func parseSigner(b []byte) (crypto.Signer, error) {
	for rest := b; ; {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			return nil, errors.New("no private key")
		}
		switch blk.Type {
		case "EC PRIVATE KEY":
			return x509.ParseECPrivateKey(blk.Bytes)
		case "RSA PRIVATE KEY":
			return x509.ParsePKCS1PrivateKey(blk.Bytes)
		case "PRIVATE KEY":
			k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
			if err != nil {
				return nil, err
			}
			s, ok := k.(crypto.Signer)
			if !ok {
				return nil, errors.New("key cannot sign")
			}
			return s, nil
		}
	}
}

func samePublicKey(a, b crypto.PublicKey) bool {
	switch k := a.(type) {
	case *ecdsa.PublicKey:
		return k.Equal(b)
	case *rsa.PublicKey:
		return k.Equal(b)
	case interface{ Equal(crypto.PublicKey) bool }:
		return k.Equal(b)
	}
	return false
}

// serverTLS is the agent's TLS config: TLS 1.2 or newer.
func (s *certSource) serverTLS() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return s.get()
		},
	}
}

// --- client side ------------------------------------------------------------

// CAPool reads the PEM certificates in file into a pool.
func CAPool(file string) (*x509.CertPool, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("upgrade agent CA: %w", err)
	}
	p := x509.NewCertPool()
	if !p.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("upgrade agent CA: no certificate in %s", file)
	}
	return p, nil
}

// AgentTransport is an HTTP transport that trusts only the agents' CA:
// never the system roots, never an unverified certificate. No proxy.
func AgentTransport(pool *x509.CertPool) *http.Transport {
	return &http.Transport{
		Proxy:                 nil,
		TLSClientConfig:       &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Minute, // an upload is checked before the answer
		IdleConnTimeout:       time.Minute,
	}
}

// --- addresses --------------------------------------------------------------

// k3sConfig is the part of /etc/rancher/k3s/config.yaml the agent reads.
// Each key may be a string ("a,b") or a list, as k3s accepts both.
type k3sConfig struct {
	NodeIP      []string
	ClusterCIDR []string
}

func readK3sConfig(path string) k3sConfig {
	var c k3sConfig
	b, err := os.ReadFile(path)
	if err != nil {
		return c
	}
	var m map[string]any
	if yaml.Unmarshal(b, &m) != nil {
		return c
	}
	list := func(v any) []string {
		var out []string
		add := func(s string) {
			for _, p := range strings.Split(s, ",") {
				if p = strings.TrimSpace(p); p != "" {
					out = append(out, p)
				}
			}
		}
		switch t := v.(type) {
		case string:
			add(t)
		case []any:
			for _, e := range t {
				if s, ok := e.(string); ok {
					add(s)
				}
			}
		}
		return out
	}
	c.NodeIP = list(m["node-ip"])
	c.ClusterCIDR = list(m["cluster-cidr"])
	return c
}

// localIPs is every unicast address of this host, loopback included.
func localIPs() []netip.Addr {
	var out []netip.Addr
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok {
				ip = ip.Unmap()
				if !ip.IsLinkLocalUnicast() && !ip.IsMulticast() {
					out = append(out, ip)
				}
			}
		}
	}
	return out
}

// sans is what the agent certificate covers: this node's names and every
// address it has, loopback and the configured extras.
func (a *Agent) sans() []string {
	out := []string{a.Cfg.NodeName, "localhost", "127.0.0.1", "::1"}
	if h, err := os.Hostname(); err == nil {
		out = append(out, h)
		if short, _, ok := strings.Cut(h, "."); ok {
			out = append(out, short)
		}
	}
	for _, ip := range localIPs() {
		out = append(out, ip.String())
	}
	out = append(out, a.Cfg.NodeIPs...)
	out = append(out, a.Cfg.TLSSANs...)
	return out
}

// listenAddrs is where the agent listens: Listen when set; else this
// node's IP (node_ip, k3s' node-ip, else the node's InternalIP) and
// loopback for the CLI; all addresses only when no node IP is known.
func (a *Agent) listenAddrs(ctx context.Context) []string {
	if a.Cfg.Listen != "" {
		return []string{a.Cfg.Listen}
	}
	port := fmt.Sprint(a.Cfg.Port)
	ips := append([]string(nil), a.Cfg.NodeIPs...)
	if len(ips) == 0 {
		ips = readK3sConfig(a.Cfg.K3sConfig).NodeIP
	}
	if len(ips) == 0 {
		for i := 0; i < 6 && len(ips) == 0 && ctx.Err() == nil; i++ {
			nctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			if n, err := a.kube.node(nctx, a.Cfg.NodeName); err == nil {
				ips = n.IPs()
			}
			cancel()
			if len(ips) == 0 {
				select {
				case <-ctx.Done():
				case <-time.After(5 * time.Second):
				}
			}
		}
	}
	if len(ips) == 0 {
		a.Log.Warn("node IP unknown (set node_ip in the agent config); listening on all addresses, " +
			"the allow-list and firewalld still limit who gets in")
		return []string{":" + port}
	}
	out := []string{net.JoinHostPort("127.0.0.1", port)}
	for _, ip := range ips {
		if p, err := netip.ParseAddr(ip); err == nil && !p.IsLoopback() {
			out = append(out, net.JoinHostPort(p.String(), port))
		}
	}
	return out
}

// --- allow-list ---------------------------------------------------------------

// allowList is who may call the agent: loopback, this host's addresses,
// the cluster's nodes (their InternalIPs, refreshed from Kubernetes), the
// pod network (k3s' cluster-cidr, default 10.42.0.0/16) and any extra
// networks in the config. Everything else is refused before the token is
// even looked at; firewalld does the same one layer down.
type allowList struct {
	fixed   []netip.Prefix
	refresh func(ctx context.Context) ([]netip.Addr, error) // the nodes' IPs
	now     func() time.Time

	mu     sync.Mutex
	nodes  map[netip.Addr]bool
	lastAt time.Time
}

func newAllowList(cfg *AgentConfig, refresh func(context.Context) ([]netip.Addr, error)) (*allowList, []error) {
	l := &allowList{refresh: refresh, now: time.Now, nodes: map[netip.Addr]bool{}}
	var errs []error
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			l.fixed = append(l.fixed, p.Masked())
			return
		}
		if ip, err := netip.ParseAddr(s); err == nil {
			l.fixed = append(l.fixed, netip.PrefixFrom(ip.Unmap(), ip.Unmap().BitLen()))
			return
		}
		errs = append(errs, fmt.Errorf("allow: %q is not an IP or CIDR", s))
	}
	cidrs := readK3sConfig(cfg.K3sConfig).ClusterCIDR
	if len(cidrs) == 0 {
		cidrs = []string{DefaultClusterCIDR}
	}
	for _, c := range cidrs {
		add(c)
	}
	for _, c := range cfg.Allow {
		add(c)
	}
	for _, ip := range cfg.NodeIPs {
		add(ip)
	}
	for _, ip := range localIPs() {
		l.fixed = append(l.fixed, netip.PrefixFrom(ip, ip.BitLen()))
	}
	return l, errs
}

func (l *allowList) has(ip netip.Addr) bool {
	if ip.IsLoopback() {
		return true
	}
	for _, p := range l.fixed {
		if p.Contains(ip) {
			return true
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.nodes[ip]
}

// update reads the nodes' IPs again; on error the last list stays.
func (l *allowList) update(ctx context.Context) error {
	if l.refresh == nil {
		return nil
	}
	ips, err := l.refresh(ctx)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lastAt = l.now()
	if err != nil {
		return err
	}
	l.nodes = map[netip.Addr]bool{}
	for _, ip := range ips {
		l.nodes[ip.Unmap()] = true
	}
	return nil
}

// allowed checks a remote address ("ip:port"). An address not known yet
// reads the node list again first (at most every 15 s): a node that just
// joined is let in without waiting for the next refresh.
func (l *allowList) allowed(ctx context.Context, remote string) bool {
	ap, err := netip.ParseAddrPort(remote)
	if err != nil {
		return false
	}
	ip := ap.Addr().Unmap()
	if l.has(ip) {
		return true
	}
	l.mu.Lock()
	stale := l.now().Sub(l.lastAt) > 15*time.Second
	l.mu.Unlock()
	if stale {
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		l.update(rctx)
		cancel()
		return l.has(ip)
	}
	return false
}

// IPs is every address the node reports (InternalIP and ExternalIP, both
// families).
func (n *kubeNode) IPs() []string {
	var out []string
	for _, a := range n.Status.Addresses {
		if a.Type == "InternalIP" || a.Type == "ExternalIP" {
			out = append(out, a.Address)
		}
	}
	return out
}

// nodeIPs lists the IPs of every node in the cluster.
func (a *Agent) nodeIPs(ctx context.Context) ([]netip.Addr, error) {
	nodes, err := a.kube.nodes(ctx)
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for i := range nodes {
		for _, s := range nodes[i].IPs() {
			if ip, err := netip.ParseAddr(s); err == nil {
				out = append(out, ip)
			}
		}
	}
	for _, p := range a.Cfg.Peers {
		host := p
		for _, pre := range []string{"https://", "http://"} {
			host = strings.TrimPrefix(host, pre)
		}
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			out = append(out, ip)
		}
	}
	return out, nil
}
