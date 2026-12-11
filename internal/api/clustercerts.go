package api

// SANset's own certificates (docs/expiry.md, "SANset's own certificates").
// k3s issues its client and server certificates for 12 months and renews
// them only when k3s starts within 120 days of the end (90 days before
// v1.33.1); a cluster that is never restarted runs into an expired API server
// certificate and stops. The api reads, read-only, the end of every
// certificate it can see: the Kubernetes API server (TLS handshake to the
// in-cluster address), the cluster CA (the service account's ca.crt), its
// node's kubelet (handshake to HOST_IP:10250) and upgrade agent (9440),
// vmauth when it is https, SANset's own HTTPS certificate and the extra
// addresses in api.cluster_certs.watch (the ingress). Read at most hourly,
// exported as sanset_cert_expiry_timestamp_seconds{kind,name} and listed
// with the other end dates (Sources, Home, brief, MCP expiries). SANset
// never renews a certificate: the doc has the k3s commands.

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// clusterCertEvery is how often the certificates are read again.
const clusterCertEvery = time.Hour

// saCAFile is the cluster CA in every pod (k3s' server CA).
const saCAFile = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"

// ownCert is one certificate SANset itself depends on.
type ownCert struct {
	Kind string // k3s | agent | metrics | ingress | sanset
	ID   string // the metric's name label
	Name string // for people
	Note string
	Ends time.Time
	Err  string // could not be read (shown in the list error, not as an item)
}

// certProbe reads one certificate's end; ok false: not present here (not in
// Kubernetes, no agent), so nothing to show.
type certProbe struct {
	kind, id, name, note string
	read                 func(ctx context.Context) (end time.Time, cn string, ok bool, err error)
}

type clusterCertState struct {
	mu    sync.Mutex
	cfg   config.ClusterCerts
	at    time.Time
	certs []ownCert
	// test hooks: nil means os.Getenv and saCAFile
	env         func(string) string
	saCA        string
	kubeletPort string // default 10250
	reading     atomic.Bool
}

// ownCertsNoWait answers the copy read last (a scrape never waits on a
// handshake) and starts a read in the background when it is old.
func (s *Server) ownCertsNoWait() []ownCert {
	st := &s.clusterCerts
	st.mu.Lock()
	cfg, at, certs := st.cfg, st.at, st.certs
	st.mu.Unlock()
	if cfg.Off {
		return nil
	}
	if cfg.Demo {
		return demoOwnCerts(time.Now())
	}
	if (at.IsZero() || time.Since(at) >= clusterCertEvery) && st.reading.CompareAndSwap(false, true) {
		go func() {
			defer st.reading.Store(false)
			s.ownCerts(context.Background(), time.Now())
		}()
	}
	return certs
}

// SetClusterCerts takes api.cluster_certs (config reload).
func (s *Server) SetClusterCerts(c config.ClusterCerts) {
	s.clusterCerts.mu.Lock()
	s.clusterCerts.cfg, s.clusterCerts.at = c, time.Time{}
	s.clusterCerts.mu.Unlock()
	s.expCache.reset()
}

func (s *Server) certProbes() []certProbe {
	st := &s.clusterCerts
	st.mu.Lock()
	cfg, env, ca, kport := st.cfg, st.env, cmp.Or(st.saCA, saCAFile), cmp.Or(st.kubeletPort, "10250")
	st.mu.Unlock()
	if env == nil {
		env = os.Getenv
	}
	var out []certProbe
	if host := env("KUBERNETES_SERVICE_HOST"); host != "" {
		addr := net.JoinHostPort(host, cmp.Or(env("KUBERNETES_SERVICE_PORT"), "443"))
		out = append(out, certProbe{"k3s", "kube-apiserver", "Kubernetes API server", "k3s, 12 months; renewed when k3s restarts within 120 days of the end",
			handshakeProbe(addr, "")})
	}
	out = append(out, certProbe{"k3s", "cluster-ca", "k3s cluster CA", "10 years; k3s never renews it by itself (k3s certificate rotate-ca)",
		fileProbe(ca)})
	u := s.upgradeConf()
	hostIP := env(config.DefaultUpgradeHostIPEnv) // the chart sets it from status.hostIP
	if hostIP != "" {
		out = append(out, certProbe{"k3s", "kubelet " + hostIP, "kubelet on " + hostIP, "k3s, 12 months; renewed when k3s restarts within 120 days of the end",
			handshakeProbe(net.JoinHostPort(hostIP, kport), "")})
	}
	if u.Enabled && !u.Demo && u.Agent != nil {
		if base, err := u.Agent(); err == nil {
			if pu, err := url.Parse(base); err == nil && pu.Scheme == "https" {
				out = append(out, certProbe{"agent", "upgrade-agent " + pu.Hostname(), "upgrade agent on " + pu.Hostname(),
					"1 year from the k3s server CA; the agent issues itself a new one 30 days before the end", handshakeProbe(pu.Host, "")})
			}
		}
	}
	if s.Metrics != nil {
		if pu, err := url.Parse(s.Metrics.URL); err == nil && pu.Scheme == "https" {
			addr := pu.Host
			if pu.Port() == "" {
				addr = net.JoinHostPort(pu.Hostname(), "443")
			}
			out = append(out, certProbe{"metrics", "vmauth", "Metrics (" + pu.Hostname() + ")", "vmauth or VictoriaMetrics that SANset reads", handshakeProbe(addr, pu.Hostname())})
		}
	}
	if f := s.ownCertFile(); f != "" {
		out = append(out, certProbe{"sanset", "sanset-https", "SANset (HTTPS)", "", fileProbe(f)})
	}
	for _, w := range cfg.Watch {
		host, _, err := net.SplitHostPort(w.Address)
		if err != nil {
			host, err = w.Address, fmt.Errorf("address %q: want host:port", w.Address)
		}
		p := handshakeProbe(w.Address, host)
		if err != nil {
			e := err
			p = func(context.Context) (time.Time, string, bool, error) { return time.Time{}, "", true, e }
		}
		out = append(out, certProbe{"ingress", cmp.Or(w.Name, w.Address), cmp.Or(w.Name, w.Address), w.Address, p})
	}
	return out
}

// handshakeProbe reads the leaf certificate's end from a TLS handshake. It
// sends nothing after the handshake, so the certificate is read without
// checking it (an expired or self-signed one is exactly what is looked for).
func handshakeProbe(addr, serverName string) func(context.Context) (time.Time, string, bool, error) {
	return func(ctx context.Context) (time.Time, string, bool, error) {
		d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second},
			Config: &tls.Config{ServerName: serverName, InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}} //nolint:gosec // reads the date only, sends no data
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return time.Time{}, "", true, err
		}
		defer c.Close()
		certs := c.(*tls.Conn).ConnectionState().PeerCertificates
		if len(certs) == 0 {
			return time.Time{}, "", true, errors.New("no certificate")
		}
		return certs[0].NotAfter, certs[0].Subject.CommonName, true, nil
	}
}

// fileProbe reads the earliest end of the PEM certificates in a file; a
// missing file is "not here".
func fileProbe(file string) func(context.Context) (time.Time, string, bool, error) {
	return func(context.Context) (time.Time, string, bool, error) {
		b, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			return time.Time{}, "", false, nil
		}
		if err != nil {
			return time.Time{}, "", true, err
		}
		end, cn, err := earliestCert(b)
		return end, cn, true, err
	}
}

func earliestCert(b []byte) (time.Time, string, error) {
	var end time.Time
	var cn string
	for {
		var blk *pem.Block
		blk, b = pem.Decode(b)
		if blk == nil {
			break
		}
		if blk.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			return time.Time{}, "", err
		}
		if end.IsZero() || c.NotAfter.Before(end) {
			end, cn = c.NotAfter, c.Subject.CommonName
		}
	}
	if end.IsZero() {
		return end, "", errors.New("no PEM certificate")
	}
	return end, cn, nil
}

// ownCerts reads the certificates (all at once, 10 s at most) or answers the
// copy read within the last hour.
func (s *Server) ownCerts(ctx context.Context, now time.Time) []ownCert {
	st := &s.clusterCerts
	st.mu.Lock()
	cfg, at, certs := st.cfg, st.at, st.certs
	st.mu.Unlock()
	if cfg.Off {
		return nil
	}
	if cfg.Demo {
		return demoOwnCerts(now)
	}
	if !at.IsZero() && now.Sub(at) < clusterCertEvery && now.After(at) {
		return certs
	}
	probes := s.certProbes()
	out := make([]ownCert, len(probes))
	keep := make([]bool, len(probes))
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, p := range probes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			end, cn, ok, err := p.read(ctx)
			if !ok {
				return
			}
			keep[i] = true
			c := ownCert{Kind: p.kind, ID: p.id, Name: p.name, Note: p.note, Ends: end.UTC()}
			if c.Note == "" {
				c.Note = cn
			}
			if err != nil {
				c.Err = err.Error()
			}
			out[i] = c
		}()
	}
	wg.Wait()
	var got []ownCert
	for i := range out {
		if keep[i] {
			got = append(got, out[i])
		}
	}
	st.mu.Lock()
	st.at, st.certs = now, got
	st.mu.Unlock()
	return got
}

// demoOwnCerts: the demo's cluster, its API server certificate 25 days
// from its end (k3s was not restarted for 11 months).
func demoOwnCerts(now time.Time) []ownCert {
	d := func(days int) time.Time {
		return now.UTC().Add(time.Duration(days)*24*time.Hour + time.Hour).Truncate(time.Hour)
	}
	renew := "k3s, 12 months; renewed when k3s restarts within 120 days of the end"
	return []ownCert{
		{Kind: "k3s", ID: "kube-apiserver", Name: "Kubernetes API server", Note: renew, Ends: d(25)},
		{Kind: "k3s", ID: "kubelet 10.20.0.11", Name: "kubelet on 10.20.0.11", Note: renew, Ends: d(25)},
		{Kind: "k3s", ID: "cluster-ca", Name: "k3s cluster CA", Note: "10 years; k3s never renews it by itself (k3s certificate rotate-ca)", Ends: d(3285)},
		{Kind: "agent", ID: "upgrade-agent 10.20.0.11", Name: "upgrade agent on 10.20.0.11", Note: "1 year from the k3s server CA; the agent issues itself a new one 30 days before the end", Ends: d(301)},
		{Kind: "sanset", ID: "sanset-https", Name: "SANset (HTTPS)", Note: "sanset.example.local", Ends: d(180)},
	}
}

// ownCertItems are the certificates for the end-date list; errors go to
// the list's error line.
func (s *Server) ownCertItems(ctx context.Context, now time.Time) ([]ExpiryItem, []string) {
	var items []ExpiryItem
	var errs []string
	for _, c := range s.ownCerts(ctx, now) {
		if c.Err != "" {
			errs = append(errs, c.Name+": "+c.Err)
			continue
		}
		items = append(items, ExpiryItem{Kind: "certificate", Name: c.Name, Source: c.Kind, Note: c.Note, Ends: c.Ends, Own: true})
	}
	return items, errs
}

// writeClusterCertMetrics writes sanset_cert_expiry_timestamp_seconds for
// /metrics (unix seconds; vmagent scrapes every api pod, so each node's
// kubelet and agent appear once).
func (s *Server) writeClusterCertMetrics(w io.Writer) {
	certs := s.ownCertsNoWait()
	if len(certs) == 0 {
		return
	}
	fmt.Fprintln(w, "# HELP sanset_cert_expiry_timestamp_seconds End (NotAfter) of a certificate SANset itself depends on: k3s, upgrade agent, vmauth, its own HTTPS, watched ingress.")
	fmt.Fprintln(w, "# TYPE sanset_cert_expiry_timestamp_seconds gauge")
	certs = slices.Clone(certs) // the cached copy is shared
	slices.SortFunc(certs, func(a, b ownCert) int { return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID)) })
	for _, c := range certs {
		if c.Err != "" {
			continue
		}
		fmt.Fprintf(w, "sanset_cert_expiry_timestamp_seconds{kind=%s,name=%s} %d\n", strconv.Quote(c.Kind), strconv.Quote(c.ID), c.Ends.Unix())
	}
}
