package ontaprest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
)

// Active IQ Unified Manager (OCUM 9.x) gives every cluster it manages through
// one address. SANset lists the clusters (one call an hour) and reads each
// through Unified Manager's API gateway (/api/gateways/<cluster uuid>/<ONTAP
// path>, docs/vendor/aiqum.md) with the very code that reads a cluster
// directly: same fields, paging, counter tables and EMS, so every series is
// the same, marked sanset_source="aiqum". Unified Manager passes each GET to
// the cluster; one budget (calls at a time, calls a second) covers all its
// clusters. A cluster read directly by an ontap-rest source, or excluded on
// Settings > NetApp, is skipped: nothing of it is asked.

type umCluster struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	UUID    string `json:"uuid"`
	Version struct {
		Full string `json:"full"`
	} `json:"version"`
}

// UMCluster is one cluster behind Unified Manager and what is done with it.
type UMCluster struct {
	Name, UUID, Version string
	State               string // read | read_directly | excluded | no_gateway | failed
	Why                 string
}

type umCollector struct {
	c        *Client
	clusters []umCluster
	gateway  map[string]bool // cluster uuid -> listed by /api/gateways
	gwErr    error           // the gateway list failed (feature off)
	listAt   time.Time
	cols     map[string]*Collector // uuid -> the cluster's reader
	next     int                   // where the last cycle stopped (a short deadline rotates)
	Status   []UMCluster
}

func newUM(c *Client) *umCollector {
	return &umCollector{c: c, cols: map[string]*Collector{}, gateway: map[string]bool{}}
}

// list reads the clusters and the gateway's list (hourly).
func (u *umCollector) list(ctx context.Context) error {
	cl, _, _, err := list[umCluster](ctx, u.c, pathUMClusters, []string{"name", "uuid", "key"}, []string{"version"}, nil)
	if err != nil {
		return err
	}
	sort.Slice(cl, func(i, j int) bool { return cl[i].Name < cl[j].Name })
	u.clusters = cl
	gw, _, err := pages[json.RawMessage](ctx, u.c, pathUMGateways+"?max_records=1000")
	u.gwErr = err
	u.gateway = map[string]bool{}
	for _, r := range gw {
		var m map[string]any
		if json.Unmarshal(r, &m) != nil {
			continue
		}
		id := anyString(m, "uuid", "key")
		if id == "" {
			if c, ok := m["cluster"].(map[string]any); ok {
				id = anyString(c, "uuid")
			}
		}
		if id != "" {
			u.gateway[strings.ToLower(id)] = true
		}
	}
	return nil
}

// Cycle reads every cluster Unified Manager manages that no direct source
// reads and that is not excluded.
func (u *umCollector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	src := u.c.src
	c0, t0 := u.c.Stats(), time.Now()
	r := Result{Pull: metrics.PullResult{Source: Source, Instance: src.Name, Interval: src.Interval.Duration}}
	if u.clusters == nil || now.Sub(u.listAt) >= src.ONTAP.InventoryEvery.Duration {
		if err := u.list(ctx); err != nil {
			if u.clusters == nil {
				return u.finish(r, t0, c0, fmt.Errorf("Unified Manager cluster list: %w", err))
			}
			slog.Warn("ontap-rest: Unified Manager cluster list kept", "instance", src.Name, "err", err)
		} else {
			u.listAt = now
		}
	}
	var errs []error
	var warns []string
	var status []UMCluster
	n := len(u.clusters)
	done := 0
	for k := 0; k < n; k++ {
		i := (u.next + k) % n
		cl := u.clusters[i]
		st := UMCluster{Name: cl.Name, UUID: cl.UUID, Version: cl.Version.Full}
		switch {
		case metrics.NetAppExcluded(cl.Name, ""):
			st.State, st.Why = "excluded", "left out on Settings > NetApp: not polled"
		case ReadDirectly(cl.Name, now):
			st.State, st.Why = "read_directly", "an ontap-rest source reads this cluster itself: not asked through Unified Manager"
		case u.gwErr != nil:
			st.State, st.Why = "no_gateway", "Unified Manager's API gateway did not answer ("+httpx.ErrDetail(u.gwErr)+"): turn on API Gateway in Unified Manager (General > Feature Settings)"
		case len(u.gateway) > 0 && !u.gateway[strings.ToLower(cl.UUID)]:
			st.State, st.Why = "no_gateway", "not on Unified Manager's gateway list (the cluster needs ONTAP 9.5+ added over HTTPS)"
		}
		if st.State != "" {
			status = append(status, st)
			continue
		}
		if ctx.Err() != nil {
			st.State, st.Why = "failed", "cycle deadline reached first: read first next cycle"
			status = append(status, st)
			if u.next == 0 || done > 0 {
				u.next = i
			}
			continue
		}
		col := u.cols[cl.UUID]
		if col == nil {
			col = NewCollector(u.c.through(cl.UUID))
			col.Via = ViaAIQUM
			u.cols[cl.UUID] = col
		}
		cr, err := col.Cycle(ctx, now)
		done++
		r.Samples = append(r.Samples, cr.Samples...)
		r.State = append(r.State, cr.State...)
		r.Pull.Objects += cr.Pull.Objects
		if cr.Newest.After(r.Newest) {
			r.Newest = cr.Newest
		}
		st.State, st.Why = "read", "read through Unified Manager's API gateway"
		if err != nil {
			st.State, st.Why = "failed", httpx.ErrDetail(err)
			if len(cr.Samples)+len(cr.State) == 0 {
				errs = append(errs, fmt.Errorf("%s: %w", cl.Name, err))
			} else {
				warns = append(warns, cl.Name+": "+httpx.ErrDetail(err))
			}
		} else if cr.Pull.Warn != "" {
			warns = append(warns, cl.Name+": "+cr.Pull.Warn)
		}
		status = append(status, st)
	}
	if ctx.Err() == nil {
		u.next = 0
	}
	sort.Slice(status, func(i, j int) bool { return status[i].Name < status[j].Name })
	u.Status = status
	// Drop readers of clusters gone from Unified Manager.
	keep := map[string]bool{}
	for _, cl := range u.clusters {
		keep[cl.UUID] = true
	}
	for id := range u.cols {
		if !keep[id] {
			delete(u.cols, id)
		}
	}
	if !r.Newest.IsZero() {
		r.Pull.Lag = now.Sub(r.Newest)
	}
	r.Pull.Progress = 1
	if n > 0 {
		r.Pull.Progress = float64(n-countState(status, "failed")) / float64(n)
	}
	if len(warns) > 0 {
		r.Pull.Warn = strings.Join(warns, "; ")
	}
	err := errors.Join(errs...)
	if err != nil && done > len(errs) {
		// Some clusters read: a partial cycle, not a failed one.
		r.Pull.Warn = strings.TrimPrefix(r.Pull.Warn+"; "+err.Error(), "; ")
		err = nil
	}
	return u.finish(r, t0, c0, err)
}

func countState(s []UMCluster, st string) int {
	n := 0
	for _, x := range s {
		if x.State == st {
			n++
		}
	}
	return n
}

func (u *umCollector) finish(r Result, t0 time.Time, c0 httpx.Stats, err error) (Result, error) {
	c1 := u.c.Stats()
	r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes = time.Since(t0), c1.Calls-c0.Calls, c1.Bytes-c0.Bytes
	r.Pull.OK = err == nil
	r.Pull.Partial = err != nil && len(r.Samples)+len(r.State) > 0
	return r, err
}
