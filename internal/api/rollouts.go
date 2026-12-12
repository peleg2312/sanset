package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/badchange"
	"github.com/peleg2312/sanset/internal/topology"
)

// Rollouts (docs/rollouts.md): version changes grouped by component and
// from -> to, with the fault rates of upgraded objects against the ones
// still on the old version (internal/badchange).

// rolloutWindow is how far back faults are read (one range query per fault
// kind, 1-hour steps).
const rolloutWindow = 14 * 24 * time.Hour

// rolloutsResp is GET /api/rollouts.
type rolloutsResp struct {
	Rollouts []badchange.Rollout
	Stops    int
	From     time.Time // faults are counted from here
	Now      time.Time
	// Measured: fault kind -> "" when counted, else why not.
	Measured map[string]string
	Labels   map[string]string // fault kind -> label
	Metrics  bool
	Errors   []string
	Versions int // objects with a known version
}

func (s *Server) rollouts(w http.ResponseWriter, r *http.Request) {
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	res, err := s.rolloutCache.getTTL(ref.SHA, 5*time.Minute, held(s.Snaps, ref.Snap, func() (*rolloutsResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		return s.loadRollouts(ctx, ref.Snap, time.Now())
	}))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if id := r.URL.Query().Get("id"); id != "" {
		out := rolloutsOnly(res, id)
		writeJSON(w, &out)
		return
	}
	writeJSON(w, res)
}

func (s *Server) loadRollouts(ctx context.Context, t *topology.Snapshot, now time.Time) (*rolloutsResp, error) {
	from := now.Add(-rolloutWindow)
	out := &rolloutsResp{From: from, Now: now, Metrics: s.Metrics != nil, Labels: map[string]string{}}
	for _, k := range badchange.Kinds {
		out.Labels[k[0]] = k[1]
	}
	vs, err := t.Versions(ctx)
	if err != nil {
		return nil, err
	}
	out.Versions = len(vs)
	// Changes from before the window still say which version an object
	// came from; the exposure is cut to the window by Analyze.
	chg, err := t.VersionChanges(ctx, now.Add(-topology.ChangeKeepDays*24*time.Hour))
	if err != nil {
		return nil, err
	}
	in := badchange.Input{Now: now, From: from}
	for _, v := range vs {
		in.Objects = append(in.Objects, badchange.Object{Ref: v.Ref, Name: v.Name, Kind: v.Kind, Place: v.Place, Component: v.Component, Version: v.Version})
	}
	for _, c := range chg {
		in.Upgrades = append(in.Upgrades, badchange.Upgrade{Ref: c.Ref, Name: c.Name, Component: c.Component, From: c.From, To: c.To, Since: c.Since, At: c.At})
	}
	in.Measured = map[string]string{badchange.KindPath: "", badchange.KindCheck: "", badchange.KindEMS: "not collected: SANset reads no ONTAP EMS log"}
	if len(chg) > 0 {
		evs, err := t.FaultEvents(ctx, from)
		if err != nil {
			return nil, err
		}
		for _, e := range evs {
			for _, r := range e.Refs {
				in.Events = append(in.Events, badchange.Event{Ref: r, Kind: e.Kind, At: e.At})
			}
		}
		if s.Metrics != nil {
			mev, errs := s.rolloutMetricEvents(ctx, t, from, now)
			in.Events = append(in.Events, mev...)
			out.Errors = errs
			for _, k := range []string{badchange.KindPort, badchange.KindDrain, badchange.KindLatency, badchange.KindRebuild} {
				in.Measured[k] = ""
			}
		}
	}
	if s.Metrics == nil {
		for _, k := range []string{badchange.KindPort, badchange.KindDrain, badchange.KindLatency, badchange.KindRebuild} {
			in.Measured[k] = "no metrics database"
		}
	}
	out.Measured = in.Measured
	out.Rollouts = badchange.Analyze(in)
	if out.Rollouts == nil {
		out.Rollouts = []badchange.Rollout{}
	}
	for _, ro := range out.Rollouts {
		if ro.Verdict == badchange.Stop {
			out.Stops++
		}
	}
	return out, nil
}

// rolloutLatencyMs: a VM hour whose write latency peaked above this counts
// as off-normal latency on its host.
const rolloutLatencyMs = 20

// rolloutMetricEvents reads the faults the metrics database holds, per hour:
// port flaps, CRC errors and credit loss per switch port (counted on the
// switch and on what logs in there: host, array, UCS domain), VMs over
// rolloutLatencyMs (on their host), PowerFlex rebuilds (on the system).
// Each query returns only the hours with a fault.
func (s *Server) rolloutMetricEvents(ctx context.Context, t *topology.Snapshot, from, now time.Time) ([]badchange.Event, []string) {
	var errs []string
	owners, err := t.PortOwners(ctx)
	if err != nil {
		return nil, []string{err.Error()}
	}
	type q struct {
		kind, query string
		refs        func(map[string]string) []string
		n           func(float64) int
	}
	port := func(l map[string]string) []string {
		return append([]string{"switch:" + l["instance"]}, owners[l["instance"]+"/"+l["port"]]...)
	}
	one := func(float64) int { return 1 }
	var vmHost map[string]string
	qs := []q{
		{badchange.KindPath, "max by (instance, port) (changes(sanset_mds_port_up[1h])) > 0", port,
			func(v float64) int { return int(math.Ceil(v / 2)) }}, // a flap is down and up
		// ESXi's own active path count (Aria): a host link that drops and comes
		// back changes it, also where the host has no switch port of its own
		// (UCS vHBAs log in through the FI's port-channel, NPV).
		{badchange.KindPath, "max by (vc, host) (changes(sanset_esx_paths_active[1h])) > 0",
			func(l map[string]string) []string {
				if l["host"] == "" {
					return nil
				}
				return []string{"host:" + l["vc"] + "/" + l["host"]}
			},
			func(v float64) int { return int(math.Ceil(v / 2)) }},
		{badchange.KindPort, "max by (instance, port) (" + counterInc("sanset_mds_port_crc_errors_total", "", "1h") + ") > 0", port, one},
		{badchange.KindDrain, "max by (instance, port) (" + counterInc("sanset_mds_port_credit_loss_total", "", "1h") + ") > 0", port, one},
		{badchange.KindLatency, fmt.Sprintf("max by (vc, vm) (max_over_time(sanset_vm_write_latency_ms[1h])) > %d", rolloutLatencyMs),
			func(l map[string]string) []string {
				if vmHost == nil {
					if ho, err := t.HealthObjects(ctx); err == nil {
						vmHost = ho.VMHosts
					} else {
						vmHost = map[string]string{}
					}
				}
				if h := vmHost[l["vc"]+"/"+l["vm"]]; h != "" {
					return []string{"host:" + h}
				}
				return nil
			}, one},
		{badchange.KindRebuild, "max by (instance) (max_over_time(sanset_powerflex_pool_rebuild_bytes_per_second[1h])) > 0",
			func(l map[string]string) []string { return []string{"pfsys:" + l["instance"]} }, one},
	}
	res := make([][]Series, len(qs))
	es := make([]error, len(qs))
	loads := make([]func(), len(qs))
	for i, x := range qs {
		loads[i] = func() { res[i], es[i] = s.Metrics.QueryRange(ctx, x.query, from, now, time.Hour) }
	}
	parallel(loads...)
	var out []badchange.Event
	for i, x := range qs {
		if es[i] != nil {
			errs = append(errs, badchange.Label(x.kind)+": "+shortErr(es[i]))
			continue
		}
		for _, ser := range res[i] {
			refs := x.refs(ser.Labels)
			if len(refs) == 0 {
				continue
			}
			for _, p := range ser.Points {
				if math.IsNaN(p[1]) || p[1] <= 0 {
					continue
				}
				n := x.n(p[1])
				at := time.Unix(int64(p[0]), 0).Add(-30 * time.Minute) // the middle of the hour counted
				for _, r := range refs {
					out = append(out, badchange.Event{Ref: r, Kind: x.kind, At: at, N: n})
				}
			}
		}
	}
	return out, errs
}

// rolloutNoteSystem: the model only words the note; every number and the
// verdict are given.
const rolloutNoteSystem = `You write a three-line note for a storage team about a software rollout.
Use only the verdict, names and numbers given. Do not add causes, advice or numbers that are not there.
Line 1: stop / go slowly / continue, with the rollout and its progress. Line 2: why, with the numbers.
Line 3: what was compared. Plain text, no markdown, exactly three lines.`

// rolloutNote serves POST /api/rollouts/note {"ID": "..."}: the three-line
// note, worded by the model when there is one, else SANset's own.
func (s *Server) rolloutNote(w http.ResponseWriter, r *http.Request) {
	var in struct{ ID string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil || in.ID == "" {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("want {\"ID\": \"component|from|to\"}"))
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	res, err := s.rolloutCache.getTTL(ref.SHA, 5*time.Minute, held(s.Snaps, ref.Snap, func() (*rolloutsResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		return s.loadRollouts(ctx, ref.Snap, time.Now())
	}))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	for _, ro := range res.Rollouts {
		if ro.ID != in.ID {
			continue
		}
		plain := badchange.Note(ro)
		out := map[string]string{"Note": plain, "By": "SANset"}
		if asst := s.assistant(); asst != nil && asst.Model != nil && asst.acquire() {
			ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
			ans, _, err := asst.Model.Agent(ctx, rolloutNoteSystem, []ChatTurn{{"user", "Verdict: " + ro.Verdict + "\n" + plain}}, nil, nil)
			cancel()
			asst.release()
			if err == nil && noteKeeps(ans, ro) {
				out = map[string]string{"Note": strings.TrimSpace(ans), "By": asst.Model.Name()}
			}
		}
		writeJSON(w, out)
		return
	}
	writeErr(w, http.StatusNotFound, fmt.Errorf("no rollout %q", in.ID))
}

// noteKeeps checks a model's note against the numbers: the verdict word,
// the version and the main fault count must still be there, or SANset's own
// note is used.
func noteKeeps(ans string, ro badchange.Rollout) bool {
	a := strings.ToLower(ans)
	if strings.Count(strings.TrimSpace(ans), "\n") > 3 || !strings.Contains(a, strings.ToLower(ro.To)) {
		return false
	}
	switch ro.Verdict {
	case badchange.Stop:
		if !strings.Contains(a, "stop") {
			return false
		}
	case badchange.Fine:
		if strings.Contains(a, "stop") {
			return false
		}
	}
	for _, sc := range ro.Scores {
		if sc.Measured && sc.Verdict == ro.Verdict && ro.Verdict != badchange.Fine && !strings.Contains(a, fmt.Sprint(sc.Votes)) {
			return false
		}
	}
	return true
}

// rolloutsOnly is the answer narrowed to one rollout id. Never a nil list: Go
// writes a nil slice as null, and the page reads Rollouts.length.
func rolloutsOnly(res *rolloutsResp, id string) rolloutsResp {
	out := *res
	out.Rollouts = []badchange.Rollout{}
	for _, ro := range res.Rollouts {
		if ro.ID == id {
			out.Rollouts = append(out.Rollouts, ro)
		}
	}
	return out
}
