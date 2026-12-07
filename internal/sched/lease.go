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

	LeaseDuration time.Duration // default 15s
	RenewEvery    time.Duration // default 5s
	now           func() time.Time

	holder atomic.Value // string: identity of the current valid holder, "" if none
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
		e.LeaseDuration = 15 * time.Second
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
	defer stop()
	lastRenew := time.Time{}
	tick := time.NewTicker(e.RenewEvery)
	defer tick.Stop()
	for {
		ok, err := e.tryAcquireOrRenew(ctx)
		if err != nil {
			slog.Warn("lease call failed", "err", err)
		}
		if ok {
			lastRenew = e.now()
			if cur == nil {
				cur = startTerm(ctx, lead)
				slog.Info("became leader", "lease", e.Name, "identity", e.Identity)
			}
		} else if cur != nil && (err == nil || e.now().Sub(lastRenew) > e.LeaseDuration*2/3) {
			// Someone else holds it, or we could not renew in time: step down
			// before the lease can expire so two leaders never overlap.
			stop()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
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

func (e *Elector) tryAcquireOrRenew(ctx context.Context) (bool, error) {
	var l lease
	code, err := e.call(ctx, http.MethodGet, e.url(), nil, &l)
	if err != nil {
		return false, err
	}
	now := e.now().UTC()
	if code == http.StatusNotFound {
		l = lease{APIVersion: "coordination.k8s.io/v1", Kind: "Lease"}
		l.Metadata.Name, l.Metadata.Namespace = e.Name, e.Namespace
		e.fill(&l, now, true)
		code, err = e.call(ctx, http.MethodPost, strings.TrimSuffix(e.url(), "/"+e.Name), l, nil)
		return err == nil && code/100 == 2, err
	}
	if code != http.StatusOK {
		return false, fmt.Errorf("get lease: HTTP %d", code)
	}
	mine := l.Spec.HolderIdentity == e.Identity
	if !mine {
		renew, _ := time.Parse(microTime, l.Spec.RenewTime)
		dur := time.Duration(l.Spec.LeaseDurationSeconds) * time.Second
		if l.Spec.HolderIdentity != "" && now.Before(renew.Add(dur)) {
			e.holder.Store(l.Spec.HolderIdentity)
			return false, nil // held by someone else and still valid
		}
		e.holder.Store("")
	}
	e.fill(&l, now, !mine)
	// PUT carries resourceVersion: if another replica wrote first we get 409 and lose the race cleanly.
	code, err = e.call(ctx, http.MethodPut, e.url(), l, nil)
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

func (e *Elector) call(ctx context.Context, method, url string, in, out any) (int, error) {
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
