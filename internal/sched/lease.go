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
	StopGrace     time.Duration // how long a cancelled term may take to end; default LeaseDuration/3
	now           func() time.Time

	holder atomic.Value // string: identity of the current valid holder, "" if none

	log     leaseLog    // holder changes seen here, for the Settings health strip
	leading atomic.Bool // this replica holds a term now
	lastErr error       // the last failed lease call (step-down reason)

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
	// A term whose lead() did not return in StopGrace after its context was
	// cancelled (a job stuck in a call that ignores ctx). It is given up on
	// so this replica can report not leading, shut down and release; but no
	// new term starts, and the lease is not taken, until it has ended.
	var stuck *term
	stopReason := ReasonLeaseLost
	stop := func() {
		if cur != nil {
			cur.cancel()
			select {
			case <-cur.done:
			case <-time.After(e.stopGrace()):
				slog.Error("leader term did not end after its context was cancelled; a job ignores its deadline. Not leading; no new term until it ends",
					"lease", e.Name, "identity", e.Identity, "waited", e.stopGrace())
				stuck = cur
			}
			cur = nil
			e.leading.Store(false)
			if ctx.Err() != nil {
				e.log.record(e.now(), "", ReasonShutdown, nil)
				slog.Info("stopped leading: shutting down", "lease", e.Name, "identity", e.Identity)
				return
			}
			// Lost to another holder: name it. A stall or failed renews: no
			// holder is known until a later check sees one.
			to, why := e.Holder(), error(nil)
			if stopReason != ReasonLeaseLost || to == e.Identity {
				to, why = "", e.lastErr
			}
			e.log.record(e.now(), to, stopReason, why)
			slog.Warn("lost leadership", "lease", e.Name, "identity", e.Identity, "reason", stopReason)
		}
	}
	defer func() {
		if cur == nil {
			return
		}
		stop()
		// Shutting down while leading (pod deleted, rolling upgrade): hand
		// the lease back so the standby takes it at its next check instead
		// of after a whole lease. Not while a stuck job may still poll: the
		// lease then runs out by itself (one poller per source).
		if stuck == nil {
			e.release()
		}
	}()
	tick := time.NewTicker(e.RenewEvery)
	defer tick.Stop()
	for {
		// The time is taken before the calls: the lease runs from when we
		// asked, not from when the answer came back.
		start := e.now()
		if stuck != nil {
			select {
			case <-stuck.done:
				stuck = nil
			default:
			}
		}
		ok, err := false, error(nil)
		if stuck == nil {
			ok, err = e.tryAcquireOrRenew(ctx, cur != nil)
		}
		if err != nil {
			slog.Warn("lease call failed", "err", err)
			e.lastErr = err
		}
		if ok {
			e.lastRenew = start
			e.lastErr = nil
			if cur == nil {
				e.leading.Store(true)
				e.log.record(e.now(), e.Identity, ReasonAcquired, nil)
				cur = startTerm(ctx, lead)
				slog.Info("became leader", "lease", e.Name, "identity", e.Identity)
			}
		}
		// Step down when someone else holds it, or when the last renew is
		// 2/3 of a lease old (failed or slow calls alike), well before
		// another replica may take the lease.
		if cur != nil && ((!ok && err == nil) || e.now().Sub(e.lastRenew) > e.stepDown()) {
			stopReason = ReasonLeaseLost
			if ok || err != nil {
				stopReason = stallReason(e.lastErr)
			}
			stop()
		}
		// A leader whose renew failed (slow or busy API server, etcd leader
		// change) tries again soon, several times before the step-down
		// point, like client-go's RetryPeriod inside RenewDeadline. Waiting
		// a whole tick left a single real retry: one slow etcd write and
		// every source job restarted, losing its id caches and cursors.
		wait := tick.C
		if cur != nil && !ok {
			wait = time.After(e.retryWait())
		}
		select {
		case <-ctx.Done():
			if cur != nil {
				stop() // every job has ended: only now may another replica start
				if stuck == nil {
					e.release()
				}
			}
			return
		case <-wait:
		}
	}
}

// DefaultLeaseDuration is the lease when LeaseDuration is not set.
const DefaultLeaseDuration = 30 * time.Second

// stopGrace is how long a cancelled term may take to end before the
// elector gives up waiting for it.
func (e *Elector) stopGrace() time.Duration {
	if e.StopGrace > 0 {
		return e.StopGrace
	}
	return e.LeaseDuration / 3
}

func (e *Elector) stepDown() time.Duration { return e.LeaseDuration * 2 / 3 }

// retryWait is the pause before a leader retries a failed renew.
func (e *Elector) retryWait() time.Duration { return max(e.RenewEvery/4, 50*time.Millisecond) }

// callTimeout bounds one API call: 2 s, and while leading a quarter of the
// renew window (so a hung call leaves room for retries) and never past the
// step-down point.
func (e *Elector) callTimeout(leading bool) time.Duration {
	d := 2 * time.Second
	if leading {
		left := e.lastRenew.Add(e.stepDown()).Sub(e.now())
		d = max(min(d, e.stepDown()/4, left), 10*time.Millisecond)
	}
	return d
}

// release hands the lease back on shutdown (client-go ReleaseOnCancel): the
// standby takes over at its next check instead of waiting out the lease,
// so a rolling upgrade or node drain costs seconds of polling, not a lease.
// Only a lease this replica still holds is touched; the PUT carries the
// resourceVersion, so a newer holder is never overwritten.
func (e *Elector) release() {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	var l lease
	code, err := e.call(ctx, 2*time.Second, http.MethodGet, e.url(), nil, &l)
	if err != nil || code != http.StatusOK || l.Spec.HolderIdentity != e.Identity {
		return
	}
	now := e.now().UTC().Format(microTime)
	l.Spec.HolderIdentity = ""
	l.Spec.LeaseDurationSeconds = 1
	l.Spec.RenewTime, l.Spec.AcquireTime = now, now
	code, err = e.call(ctx, 2*time.Second, http.MethodPut, e.url(), l, nil)
	if err == nil && code/100 == 2 {
		e.holder.Store("")
		slog.Info("released the lease on shutdown", "lease", e.Name, "identity", e.Identity)
		return
	}
	if err == nil {
		err = statusError("release lease", code, nil)
	}
	slog.Warn("could not release the lease; the standby takes over when it expires", "err", err)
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
	var getMsg []byte
	code, err := e.callBody(ctx, e.callTimeout(leading), http.MethodGet, e.url(), nil, &l, &getMsg)
	if err != nil {
		return false, err
	}
	now := e.now().UTC()
	if code == http.StatusNotFound {
		l = lease{APIVersion: "coordination.k8s.io/v1", Kind: "Lease"}
		l.Metadata.Name, l.Metadata.Namespace = e.Name, e.Namespace
		e.fill(&l, now, true)
		var msg []byte
		code, err = e.callBody(ctx, e.callTimeout(leading), http.MethodPost, strings.TrimSuffix(e.url(), "/"+e.Name), l, nil, &msg)
		switch {
		case err != nil:
			return false, err
		case code/100 == 2:
			e.holder.Store(e.Identity)
			return true, nil
		case code == http.StatusConflict:
			return false, nil // another replica created it first
		}
		return false, statusError("create lease", code, msg)
	}
	if code != http.StatusOK {
		return false, statusError("get lease", code, getMsg)
	}
	mine := l.Spec.HolderIdentity == e.Identity
	valid := e.observe(&l)
	if !mine {
		if valid {
			e.holder.Store(l.Spec.HolderIdentity)
			if !leading {
				e.log.record(e.now(), l.Spec.HolderIdentity, ReasonNewHolder, nil)
			}
			return false, nil // held by someone else and still valid
		}
		e.holder.Store("")
	}
	e.fill(&l, now, !mine)
	// PUT carries resourceVersion: if another replica wrote first we get 409 and lose the race cleanly.
	var msg []byte
	code, err = e.callBody(ctx, e.callTimeout(leading), http.MethodPut, e.url(), l, nil, &msg)
	if err != nil {
		return false, err
	}
	if code == http.StatusConflict {
		return false, nil
	}
	if code/100 != 2 {
		// 403 (RBAC), 429 (API priority and fairness), 500/503/504 (etcd
		// slow or without quorum): an error, not "someone else holds it".
		// A leader keeps leading until the step-down point and retries;
		// before, it stepped down at once and nothing was logged.
		return false, statusError("update lease", code, msg)
	}
	e.holder.Store(e.Identity)
	return true, nil
}

// statusError names the HTTP status and the Kubernetes Status message
// ("leases.coordination.k8s.io ... is forbidden: User ... cannot update",
// "etcdserver: request timed out"), so the log says why.
func statusError(what string, code int, body []byte) error {
	var st struct {
		Message string `json:"message"`
		Reason  string `json:"reason"`
	}
	msg := ""
	if json.Unmarshal(body, &st) == nil && st.Message != "" {
		msg = st.Message
		if st.Reason != "" {
			msg = st.Reason + ": " + msg
		}
	} else if t := strings.TrimSpace(string(body)); t != "" {
		msg = t
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	if msg == "" {
		return fmt.Errorf("%s: HTTP %d", what, code)
	}
	return fmt.Errorf("%s: HTTP %d: %s", what, code, msg)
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
	return e.callBody(ctx, timeout, method, url, in, out, nil)
}

// callBody is call that also keeps the start of a non-200 answer in errBody.
func (e *Elector) callBody(ctx context.Context, timeout time.Duration, method, url string, in, out any, errBody *[]byte) (int, error) {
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
	} else if errBody != nil && resp.StatusCode/100 != 2 {
		*errBody, _ = io.ReadAll(io.LimitReader(resp.Body, 2048))
	}
	return resp.StatusCode, nil
}

// ErrNotInCluster is returned when no service account is mounted.
var ErrNotInCluster = errors.New("not running in Kubernetes")
