package sched

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

// Elector does Kubernetes Lease leader election with plain REST calls (no
// client-go), so exactly one collector replica polls the sources.
type Elector struct {
	APIServer string // https://kubernetes.default.svc
	Namespace string
	Name      string // lease name, e.g. sanset-collector
	Identity  string // pod name
	Token     func() (string, error)
	Client    *http.Client

	// LeaseDuration: default 30s, so the leader steps down only after 20 s
	// without a renew. k3s on three small VMs has etcd stalls of 10 s and
	// more (slow fsync on a busy datastore, an etcd leader change); with 15 s
	// (step-down at 10 s, two renew tries) each one ended the term, and the
	// next term restarted every source job and read every inventory again
	// (all of Unisphere's devices, every switch). A leader that shuts down
	// releases the lease, so a rolling upgrade still hands over in seconds.
	LeaseDuration time.Duration
	RenewEvery    time.Duration // default 5s
	now           func() time.Time

	holder atomic.Value // string: identity of the current valid holder, "" if none

	// What this replica last saw in the Lease, and when by its own clock.
	// Expiry is judged on that local time, never on the holder's renewTime:
	// two pods with skewed clocks would otherwise both think they lead
	// (client-go does the same).
	observed   string    // holder + renewTime + resourceVersion
	observedAt time.Time // local time the record last changed
	lastRenew  time.Time // local time taken before our last successful renew
}

// Holder returns the identity that held a valid lease at the last check,
// or "" when none is known. Standby replicas use it to find the leader.
func (e *Elector) Holder() string {
	h, _ := e.holder.Load().(string)
	return h
}

// InCluster builds an Elector from the pod's service account.
func InCluster(namespace, name, identity string) (*Elector, error) {
	const sa = "/var/run/secrets/kubernetes.io/serviceaccount/"
	ca, err := os.ReadFile(sa + "ca.crt")
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	if namespace == "" {
		b, err := os.ReadFile(sa + "namespace")
		if err != nil {
			return nil, err
		}
		namespace = strings.TrimSpace(string(b))
	}
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	return &Elector{
		APIServer: "https://" + host + ":" + port, Namespace: namespace, Name: name, Identity: identity,
		Token: func() (string, error) { // re-read: projected tokens rotate
			b, err := os.ReadFile(sa + "token")
			return strings.TrimSpace(string(b)), err
		},
		Client: &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}},
	}, nil
}

type lease struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name            string `json:"name"`
		Namespace       string `json:"namespace"`
		ResourceVersion string `json:"resourceVersion,omitempty"`
	} `json:"metadata"`
	Spec struct {
		HolderIdentity       string `json:"holderIdentity,omitempty"`
		LeaseDurationSeconds int    `json:"leaseDurationSeconds,omitempty"`
		AcquireTime          string `json:"acquireTime,omitempty"`
		RenewTime            string `json:"renewTime,omitempty"`
		LeaseTransitions     int    `json:"leaseTransitions,omitempty"`
	} `json:"spec"`
}

const microTime = "2006-01-02T15:04:05.000000Z07:00"

// Run blocks until ctx ends. While this replica holds the lease, lead runs
// with a context that is cancelled the moment leadership is lost.
func (e *Elector) Run(ctx context.Context, lead func(ctx context.Context)) {
	if e.LeaseDuration == 0 {
		e.LeaseDuration = DefaultLeaseDuration
	}
	// The Lease object stores whole seconds.
	e.LeaseDuration = max(e.LeaseDuration.Truncate(time.Second), time.Second)
	if e.RenewEvery == 0 {
		e.RenewEvery = 5 * time.Second
	}
	if e.now == nil {
		e.now = time.Now
	}
	var cur *term // non-nil while leading
	stop := func() {
		if cur != nil {
			cur.cancel()
			<-cur.done
			cur = nil
			slog.Warn("lost leadership", "lease", e.Name, "identity", e.Identity)
		}
	}
	defer func() {
		if cur == nil {
			return
		}
		stop()
		// Shutting down while leading (pod deleted, rolling upgrade): hand
		// the lease back so the standby takes it at its next check instead
		// of after a whole lease.
		e.release()
	}()
	tick := time.NewTicker(e.RenewEvery)
	defer tick.Stop()
	for {
		// The time is taken before the calls: the lease runs from when we
		// asked, not from when the answer came back.
		start := e.now()
		ok, err := e.tryAcquireOrRenew(ctx, cur != nil)
		if err != nil {
			slog.Warn("lease call failed", "err", err)
		}
		if ok {
			e.lastRenew = start
			if cur == nil {
				cur = startTerm(ctx, lead)
				slog.Info("became leader", "lease", e.Name, "identity", e.Identity)
			}
		}
		// Step down when someone else holds it, or when the last renew is
		// 2/3 of a lease old (failed or slow calls alike), well before
		// another replica may take the lease.
		if cur != nil && ((!ok && err == nil) || e.now().Sub(e.lastRenew) > e.stepDown()) {
			stop()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// DefaultLeaseDuration is the lease when LeaseDuration is not set.
const DefaultLeaseDuration = 30 * time.Second

// release empties the lease if this replica still holds it (resourceVersion
// guards against a holder that took it meanwhile). Best effort, 2 s.
func (e *Elector) release() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var l lease
	code, err := e.call(ctx, 2*time.Second, http.MethodGet, e.url(), nil, &l)
	if err != nil || code != http.StatusOK || l.Spec.HolderIdentity != e.Identity {
		return
	}
	l.Spec.HolderIdentity = ""
	l.Spec.LeaseDurationSeconds = 1
	l.Spec.RenewTime = e.now().UTC().Format(microTime)
	if code, err := e.call(ctx, 2*time.Second, http.MethodPut, e.url(), l, nil); err != nil || code/100 != 2 {
		slog.Warn("lease not released; the standby takes it when it expires", "code", code, "err", err)
		return
	}
	e.holder.Store("")
	slog.Info("lease released", "lease", e.Name, "identity", e.Identity)
}

func (e *Elector) stepDown() time.Duration { return e.LeaseDuration * 2 / 3 }

// callTimeout bounds one API call: 2 s, and while leading never past the
// step-down point.
func (e *Elector) callTimeout(leading bool) time.Duration {
	d := 2 * time.Second
	if leading {
		left := e.lastRenew.Add(e.stepDown()).Sub(e.now())
		d = max(min(d, left), 10*time.Millisecond)
	}
	return d
}

// observe records the Lease as seen now and says whether another holder's
// lease is still valid, judged by this replica's own clock.
func (e *Elector) observe(l *lease) bool {
	rec := l.Spec.HolderIdentity + "|" + l.Spec.RenewTime + "|" + l.Metadata.ResourceVersion
	now := e.now()
	if rec != e.observed || e.observedAt.IsZero() {
		e.observed, e.observedAt = rec, now
	}
	dur := time.Duration(l.Spec.LeaseDurationSeconds) * time.Second
	return l.Spec.HolderIdentity != "" && now.Before(e.observedAt.Add(dur))
}

// term is one period of leadership.
type term struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func startTerm(ctx context.Context, lead func(context.Context)) *term {
	lctx, cancel := context.WithCancel(ctx)
	t := &term{cancel: cancel, done: make(chan struct{})}
	go func() { defer close(t.done); lead(lctx) }()
	return t
}

func (e *Elector) url() string {
	return fmt.Sprintf("%s/apis/coordination.k8s.io/v1/namespaces/%s/leases/%s", e.APIServer, e.Namespace, e.Name)
}

func (e *Elector) tryAcquireOrRenew(ctx context.Context, leading bool) (bool, error) {
	var l lease
	code, err := e.call(ctx, e.callTimeout(leading), http.MethodGet, e.url(), nil, &l)
	if err != nil {
		return false, err
	}
	now := e.now().UTC()
	if code == http.StatusNotFound {
		l = lease{APIVersion: "coordination.k8s.io/v1", Kind: "Lease"}
		l.Metadata.Name, l.Metadata.Namespace = e.Name, e.Namespace
		e.fill(&l, now, true)
		code, err = e.call(ctx, e.callTimeout(leading), http.MethodPost, strings.TrimSuffix(e.url(), "/"+e.Name), l, nil)
		return err == nil && code/100 == 2, err
	}
	if code != http.StatusOK {
		return false, fmt.Errorf("get lease: HTTP %d", code)
	}
	mine := l.Spec.HolderIdentity == e.Identity
	valid := e.observe(&l)
	if !mine {
		if valid {
			e.holder.Store(l.Spec.HolderIdentity)
			return false, nil // held by someone else and still valid
		}
		e.holder.Store("")
	}
	e.fill(&l, now, !mine)
	// PUT carries resourceVersion: if another replica wrote first we get 409 and lose the race cleanly.
	code, err = e.call(ctx, e.callTimeout(leading), http.MethodPut, e.url(), l, nil)
	if err != nil {
		return false, err
	}
	if code == http.StatusConflict {
		return false, nil
	}
	if code/100 == 2 {
		e.holder.Store(e.Identity)
	}
	return code/100 == 2, nil
}

func (e *Elector) fill(l *lease, now time.Time, acquire bool) {
	l.Spec.HolderIdentity = e.Identity
	l.Spec.LeaseDurationSeconds = int(e.LeaseDuration / time.Second)
	l.Spec.RenewTime = now.Format(microTime)
	if acquire {
		l.Spec.AcquireTime = l.Spec.RenewTime
		l.Spec.LeaseTransitions++
	}
}

func (e *Elector) call(ctx context.Context, timeout time.Duration, method, url string, in, out any) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.Token != nil {
		tok, err := e.Token()
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := e.Client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if out != nil && resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

// ErrNotInCluster is returned when no service account is mounted.
var ErrNotInCluster = errors.New("not running in Kubernetes")
