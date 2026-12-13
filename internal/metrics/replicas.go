package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// HeartbeatMetric is written by the collector once a minute (source time =
// write time, value = the same in seconds) to every VictoriaMetrics replica.
// A replica that stopped taking writes (below -storage.minFreeDiskSpaceBytes
// VictoriaMetrics goes read-only but stays healthy, and vmauth first_available
// keeps reading from it) shows an old heartbeat.
const HeartbeatMetric = "sanset_heartbeat_timestamp_seconds"

// ReplicaStaleAfter: a replica whose newest heartbeat is this much older than
// the best one is not read while a fresher one answers.
const ReplicaStaleAfter = 3 * time.Minute

// ReplicaPicker makes reads prefer the freshest VictoriaMetrics replica.
// The chart's vmauth also serves /replica/<i>/... (one route per replica).
// Where it does not (an external database, an older chart), nothing changes:
// Prefix stays "" and reads go the normal way. Safe on a nil pointer.
type ReplicaPicker struct {
	prefix atomic.Pointer[string]
	mu     sync.Mutex
	Note   string // one line for the UI/probe: what was found; guarded by mu
}

// Prefix is the path to put before /api/v1/...: "" or "/replica/<i>".
func (p *ReplicaPicker) Prefix() string {
	if p == nil {
		return ""
	}
	if s := p.prefix.Load(); s != nil {
		return *s
	}
	return ""
}

// Fail drops the preference after a failed read on the preferred replica; the
// next check chooses again. The retry goes the normal way.
func (p *ReplicaPicker) Fail() {
	if p != nil && p.Prefix() != "" {
		s := ""
		p.prefix.Store(&s)
	}
}

// Found is the one-line finding ("" before the first check).
func (p *ReplicaPicker) Found() string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.Note
}

const maxReplicas = 8

// replicaCount is how many /replica/<i> routes to ask: SANSET_VM_REPLICAS
// (the chart sets it to victoriametrics.replicas), else up to maxReplicas
// until vmauth says a route is missing. Asking one past the end made vmauth
// log "missing route for /replica/2" every check.
func replicaCount() int {
	if n, err := strconv.Atoi(os.Getenv("SANSET_VM_REPLICAS")); err == nil && n > 0 {
		return min(n, maxReplicas)
	}
	return maxReplicas
}

// replicaAge reads the newest heartbeat on one replica. ok=false: the replica
// route is not served or the replica does not answer (err says which).
func replicaAge(ctx context.Context, q *VMClient, i int, now time.Time) (newest time.Time, err error) {
	hc := q.Client
	if hc == nil {
		hc = defaultClient
	}
	v := url.Values{"query": {fmt.Sprintf("max(last_over_time(%s[6h]))", HeartbeatMetric)}, "nocache": {"1"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/replica/%d/api/v1/query?%s", q.URL, i, v.Encode()), nil)
	if err != nil {
		return time.Time{}, err
	}
	if q.Auth != nil {
		q.Auth(req)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return time.Time{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return time.Time{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var body struct {
		Data struct {
			Result []struct {
				Value [2]json.RawMessage `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return time.Time{}, err
	}
	if len(body.Data.Result) == 0 {
		return time.Time{}, nil // replica answers, no heartbeat stored
	}
	var s string
	if json.Unmarshal(body.Data.Result[0].Value[1], &s) != nil {
		return time.Time{}, nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 || f > float64(now.Add(time.Hour).Unix()) {
		return time.Time{}, nil
	}
	return time.Unix(int64(f), 0), nil
}

// Check reads every replica's newest heartbeat and sets the preference.
// q is the vmauth client; its Replica field is not used here.
func (p *ReplicaPicker) Check(ctx context.Context, q *VMClient, now time.Time) {
	var ages []time.Time
	var errs []error
	for i, n := 0, replicaCount(); i < n; i++ {
		t, err := replicaAge(ctx, q, i, now)
		notServed := err != nil && strings.HasPrefix(err.Error(), "HTTP 4") // vmauth: no such route
		if notServed && i == 0 {
			p.set("", "replica routes not served (external or older vmauth): reads go the normal way")
			return
		}
		if notServed {
			break // no replica i: the list ended
		}
		if err != nil && !strings.HasPrefix(err.Error(), "HTTP ") {
			p.set("", "metrics database not reachable: reads go the normal way")
			return
		}
		ages = append(ages, t)
		errs = append(errs, err)
	}
	best, bi := time.Time{}, -1
	for i, t := range ages {
		if errs[i] == nil && t.After(best) {
			best, bi = t, i
		}
	}
	for i, t := range ages {
		stale := -1.0
		if errs[i] == nil && !best.IsZero() {
			stale = best.Sub(t).Seconds()
			if t.IsZero() {
				stale = now.Sub(best).Seconds()
			}
		}
		Gauge(fmt.Sprintf(`sanset_vm_replica_behind_seconds{replica="%d"}`, i), stale)
	}
	if bi < 0 { // no heartbeat anywhere yet (new install) or nothing answers
		p.set("", "no heartbeat stored yet: reads go the normal way")
		return
	}
	// Keep vmauth's own order (and its failover) unless replica 0 is behind.
	if errs[0] == nil && best.Sub(ages[0]) < ReplicaStaleAfter {
		p.set("", fmt.Sprintf("%d replicas, all current", len(ages)))
		return
	}
	p.set(fmt.Sprintf("/replica/%d", bi), fmt.Sprintf("replica 0 is behind (read-only or down): reading replica %d", bi))
}

func (p *ReplicaPicker) set(prefix, note string) {
	old := p.Prefix()
	p.prefix.Store(&prefix)
	p.mu.Lock()
	changed := p.Note != note
	p.Note = note
	p.mu.Unlock()
	if changed || old != prefix {
		slog.Info("metrics replicas", "reading", prefix, "found", note)
	}
}

// Run checks every interval until ctx ends.
func (p *ReplicaPicker) Run(ctx context.Context, q *VMClient, every time.Duration) {
	if every <= 0 {
		every = 30 * time.Second
	}
	for {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		p.Check(cctx, q, time.Now())
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}
