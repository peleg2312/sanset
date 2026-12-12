package unisphere

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
)

// Replication health (docs/replication.md): SRDF groups, the SRDF state of
// each replicated storage group and its SnapVX snapshot count. Hourly, GET
// only, through the classic replication API (the enhanced API has no
// replication objects):
//
//	GET /univmax/restapi/{ver}/replication/symmetrix/{id}/rdf_group                 -> {"rdfGroupID": [{"rdfgNumber", "label"}]}
//	GET /univmax/restapi/{ver}/replication/symmetrix/{id}/rdf_group/{n}             -> {"rdfgNumber", "label", "remoteSymmetrix", "remoteRdfgNumber", "numDevices", "modes", "async", "metro"}
//	GET /univmax/restapi/{ver}/replication/symmetrix/{id}/storagegroup              -> {"name": [...]} (SGs with SRDF or snapshots)
//	GET /univmax/restapi/{ver}/replication/symmetrix/{id}/storagegroup/{sg}         -> {"rdf", "numSnapVXSnapshots", "snapVXSnapshots"}
//	GET /univmax/restapi/{ver}/replication/symmetrix/{id}/storagegroup/{sg}/rdf_group      -> {"rdfgs": [n]}
//	GET /univmax/restapi/{ver}/replication/symmetrix/{id}/storagegroup/{sg}/rdf_group/{n}  -> {"states", "modes", "volumeRdfTypes", "totalTracks"}
//
// Paths and keys follow PyU4V's replication module; the site probe confirms
// them (assumptions listed in docs/replication.md). Calls per array and hour:
// 2 + groups + up to MaxRepSGs storage groups x (1, or 2 + groups when the
// SG has SRDF). With more replicated SGs than that, each hour reads the next
// MaxRepSGs in turn and keeps the last known state of the others.
//
// SRDF/A lag comes from the RDFA performance category (5-minute cycle, one
// call per array that has an asynchronous group, see Collector.Cycle).

// RDFGroup is one SRDF group on an array.
type RDFGroup struct {
	Number       int
	Label        string
	RemoteArray  string
	RemoteNumber int
	Mode         string // Synchronous, Asynchronous, Adaptive Copy, Active (Metro)
	Devices      int
	Async, Metro bool
	// Witness: the group's SRDF/Metro witness fields (metro.go); nil = not sent.
	Witness *MetroWitness
}

// SGRDF is one storage group's SRDF state in one RDF group.
type SGRDF struct {
	SG          string
	Group       int
	RemoteArray string
	Mode        string
	State       string // the worst device state (see WorstState)
	States      []string
	Type        string // R1, R2, R11, R21
	Tracks      float64
	HaveTracks  bool
}

// SGSnap is one storage group's SnapVX snapshot count.
type SGSnap struct {
	SG        string
	Snapshots int
}

// Replication is one array's replication state.
type Replication struct {
	Groups []RDFGroup
	SRDF   []SGRDF
	Snaps  []SGSnap
	Failed int // storage groups whose details could not be read
	// FailedSGs names them: their SRDF and SnapVX state is unknown, so their
	// devices are never judged safe (sanset_powermax_sg_replication_unread).
	FailedSGs []string
	Next      int // where the next read starts in the replicated SG list
}

// MaxRepSGs bounds the storage groups read per array per hour.
const MaxRepSGs = 200

// HasAsync reports whether any RDF group runs SRDF/A.
func (r Replication) HasAsync() bool {
	for _, g := range r.Groups {
		if g.Async {
			return true
		}
	}
	return false
}

func (c *Client) repBase(apiVersion, array string) string {
	return "/univmax/restapi/" + url.PathEscape(apiVersion) + "/replication/symmetrix/" + url.PathEscape(array)
}

// Replication reads one array's SRDF groups, replicated storage groups,
// their SRDF state and snapshot counts. A storage group that fails is
// counted and skipped; only the two list calls fail the whole read.
func (c *Client) Replication(ctx context.Context, apiVersion, array string, prev Replication, maxSGs int) (Replication, error) {
	base := c.repBase(apiVersion, array)
	var out Replication
	var raw map[string]json.RawMessage
	// The group list is the label and mode of each group; without it (a 500
	// on this release or array, 303/404 on another) the per-storage-group
	// reads still give every pair's state, so it does not stop them.
	var rdfErr error
	if err := c.http.GetJSON(ctx, base+"/rdf_group", &raw); err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		rdfErr = fmt.Errorf("rdf groups: %w", err)
		raw = nil
		if is404(err) { // no replication objects on this server or array
			return out, rdfErr
		}
	}
	remote := map[int]RDFGroup{}
	for _, n := range rdfNumbers(raw, "rdfGroupID") {
		var one map[string]json.RawMessage
		if err := c.http.GetJSON(ctx, base+"/rdf_group/"+strconv.Itoa(n), &one); err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			out.Groups = append(out.Groups, RDFGroup{Number: n})
			continue
		}
		g := parseRDFGroup(n, one)
		remote[n] = g
		out.Groups = append(out.Groups, g)
	}

	var sgs map[string]json.RawMessage
	var list []string
	if err := c.http.GetJSON(ctx, base+"/storagegroup", &sgs); err != nil {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if is404(err) { // no replication objects here (PyU4V: not found = none)
			if rdfErr != nil {
				return out, errors.Join(rdfErr, fmt.Errorf("replicated storage groups: %w", err))
			}
			return out, fmt.Errorf("replicated storage groups: %w", err)
		}
		// The replication list failed (500, or 303/404/405/501 on this
		// release): every storage group of the array is looked at instead
		// (sloprovisioning list), each through its own replication reads.
		var all map[string]json.RawMessage
		alt := "/univmax/restapi/" + url.PathEscape(apiVersion) + "/sloprovisioning/symmetrix/" + url.PathEscape(array) + "/storagegroup"
		if err2 := c.http.GetJSON(ctx, alt, &all); err2 != nil {
			if rdfErr != nil {
				return out, errors.Join(rdfErr, fmt.Errorf("replicated storage groups: %w", err), err2)
			}
			return out, fmt.Errorf("replicated storage groups: %w", err)
		}
		list = stringList(all, "storageGroupId", "name")
	} else {
		list = stringList(sgs, "name", "storageGroupId")
	}
	visit := map[string]bool{}
	if n := len(list); n > 0 {
		start, k := prev.Next%n, min(n, max(maxSGs, 1))
		for i := 0; i < k; i++ {
			visit[list[(start+i)%n]] = true
		}
		out.Next = (start + k) % n
	}
	// The groups not read this hour keep their last known state.
	known := map[string]bool{}
	for _, sg := range list {
		known[sg] = true
	}
	for _, s := range prev.SRDF {
		if known[s.SG] && !visit[s.SG] {
			out.SRDF = append(out.SRDF, s)
		}
	}
	for _, s := range prev.Snaps {
		if known[s.SG] && !visit[s.SG] {
			out.Snaps = append(out.Snaps, s)
		}
	}
	for _, sg := range prev.FailedSGs {
		if known[sg] && !visit[sg] {
			out.FailedSGs = append(out.FailedSGs, sg) // still unread until a visit reads it
		}
	}
	dead := 0 // storage groups in a row that no read could answer
	failed := func(sg string) {
		out.Failed++
		if n := len(out.FailedSGs); n == 0 || out.FailedSGs[n-1] != sg {
			out.FailedSGs = append(out.FailedSGs, sg)
		}
	}
	for _, sg := range list {
		if !visit[sg] {
			continue
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if dead >= maxRepDead {
			failed(sg) // the array keeps failing: no more calls this hour
			continue
		}
		sgBase := base + "/storagegroup/" + url.PathEscape(sg)
		var d map[string]json.RawMessage
		var gl map[string]json.RawMessage
		haveGL := false
		if err := c.http.GetJSON(ctx, sgBase, &d); err != nil {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			// The group's detail failed (500 ...): its snapshot list
			// (PyU4V get_storage_group_snapshot_list) and its SRDF group
			// list say the same things.
			var sn map[string]json.RawMessage
			serr := c.http.GetJSON(ctx, sgBase+"/snapshot", &sn)
			if serr == nil {
				out.Snaps = append(out.Snaps, SGSnap{SG: sg, Snapshots: len(stringList(sn, "name"))})
			}
			gerr := c.http.GetJSON(ctx, sgBase+"/rdf_group", &gl)
			if serr != nil || gerr != nil && !is404(gerr) {
				// Not known whole: unread (its devices stay "check first").
				failed(sg)
			}
			if serr != nil && gerr != nil {
				dead++
				continue
			}
			if gerr != nil {
				gl = nil // 404: not in SRDF
			}
			d, haveGL = map[string]json.RawMessage{"rdf": json.RawMessage("true")}, gerr == nil
			if serr == nil {
				dead = 0
			}
		} else {
			dead = 0
			if n, ok := snapCount(d); ok {
				out.Snaps = append(out.Snaps, SGSnap{SG: sg, Snapshots: n})
			}
		}
		if !boolOf(d["rdf"]) {
			continue
		}
		if !haveGL {
			if err := c.http.GetJSON(ctx, sgBase+"/rdf_group", &gl); err != nil {
				failed(sg)
				continue
			}
		}
		for _, n := range rdfNumbers(gl, "rdfgs") {
			var one map[string]json.RawMessage
			if err := c.http.GetJSON(ctx, sgBase+"/rdf_group/"+strconv.Itoa(n), &one); err != nil {
				failed(sg)
				continue
			}
			s := parseSGRDF(sg, n, one)
			if s.RemoteArray == "" {
				s.RemoteArray = remote[n].RemoteArray
			}
			if s.Mode == "" {
				s.Mode = remote[n].Mode
			}
			out.SRDF = append(out.SRDF, s)
		}
	}
	if rdfErr != nil {
		if out.Failed > 0 && len(out.SRDF) == 0 && len(out.Snaps) == 0 {
			return out, rdfErr
		}
		slog.Warn("unisphere replication: group list not read, pair states read per storage group", "err", rdfErr)
	}
	return out, nil
}

// maxRepDead: after this many storage groups in a row that no read answers,
// the rest of the array's groups are not asked this hour (a server that
// answers 500 to every replication call is not hit once per group).
const maxRepDead = 5

func is404(err error) bool {
	var se *httpx.StatusError
	return errors.As(err, &se) && se.Code == http.StatusNotFound
}

// rdfNumbers reads a list of RDF group numbers: bare numbers, or objects
// with rdfgNumber, under key (or any list field).
func rdfNumbers(obj map[string]json.RawMessage, key string) []int {
	var items []json.RawMessage
	if json.Unmarshal(obj[key], &items) != nil {
		for _, v := range obj {
			if json.Unmarshal(v, &items) == nil {
				break
			}
		}
	}
	var out []int
	for _, it := range items {
		var n int
		if json.Unmarshal(it, &n) == nil {
			out = append(out, n)
			continue
		}
		var o struct {
			N *int `json:"rdfgNumber"`
		}
		if json.Unmarshal(it, &o) == nil && o.N != nil {
			out = append(out, *o.N)
		}
	}
	return out
}

func stringList(obj map[string]json.RawMessage, keys ...string) []string {
	var out []string
	for _, k := range keys {
		if json.Unmarshal(obj[k], &out) == nil && out != nil {
			return out
		}
	}
	for _, v := range obj {
		if json.Unmarshal(v, &out) == nil && out != nil {
			return out
		}
	}
	return nil
}

func str(obj map[string]json.RawMessage, keys ...string) string {
	for _, k := range keys {
		var s string
		if json.Unmarshal(obj[k], &s) == nil && s != "" {
			return s
		}
	}
	return ""
}

func firstOf(obj map[string]json.RawMessage, keys ...string) []string {
	for _, k := range keys {
		var l []string
		if json.Unmarshal(obj[k], &l) == nil && len(l) > 0 {
			return l
		}
		var s string
		if json.Unmarshal(obj[k], &s) == nil && s != "" {
			return []string{s}
		}
	}
	return nil
}

func parseRDFGroup(n int, o map[string]json.RawMessage) RDFGroup {
	g := RDFGroup{Number: n, Label: str(o, "label"), RemoteArray: remoteArray(o, "remoteSymmetrix", "remote_symmetrix")}
	g.RemoteNumber = intOf(o["remoteRdfgNumber"])
	g.Devices = intOf(o["numDevices"])
	g.Async = boolOf(o["async"])
	g.Metro = boolOf(o["metro"])
	if m := firstOf(o, "modes", "mode"); len(m) > 0 {
		g.Mode = strings.Join(m, ",")
	}
	switch {
	case g.Metro && g.Mode == "":
		g.Mode = "Active"
	case g.Async && g.Mode == "":
		g.Mode = "Asynchronous"
	}
	if strings.Contains(strings.ToLower(g.Mode), "async") {
		g.Async = true
	}
	g.Witness = parseWitness(o) // same answer, extra fields (metro.go)
	return g
}

func parseSGRDF(sg string, n int, o map[string]json.RawMessage) SGRDF {
	s := SGRDF{SG: sg, Group: n, RemoteArray: remoteArray(o, "remoteSymmetrix", "remoteSymmetrixId", "remote_symmetrix_id")}
	s.States = firstOf(o, "states", "state")
	s.State = WorstState(s.States)
	if m := firstOf(o, "modes", "mode"); len(m) > 0 {
		s.Mode = strings.Join(m, ",")
	}
	if t := firstOf(o, "volumeRdfTypes", "rdfTypes"); len(t) > 0 {
		s.Type = strings.Join(t, ",")
	}
	for _, k := range []string{"totalTracks", "invalidTracks"} {
		if json.Unmarshal(o[k], &s.Tracks) == nil && o[k] != nil {
			s.HaveTracks = true
			break
		}
	}
	return s
}

func snapCount(o map[string]json.RawMessage) (int, bool) {
	if raw, ok := o["numSnapVXSnapshots"]; ok {
		if f, ok := numOf(anyOf(raw)); ok && f >= 0 {
			return int(min(f, math.MaxInt32)), true
		}
	}
	var l []json.RawMessage
	if raw, ok := o["snapVXSnapshots"]; ok && json.Unmarshal(raw, &l) == nil {
		return len(l), true
	}
	return 0, false
}

// StateRank orders SRDF pair states from healthy (0) through in progress (1)
// to broken (2). Unknown states count as broken so they are looked at.
func StateRank(s string) int {
	switch strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(s, " ", ""), "_", "")) {
	case "synchronized", "consistent", "activeactive", "activebias":
		return 0
	case "syncinprog", "r1updinprog", "consistentdeactivated", "":
		return 1
	}
	return 2 // Suspended, Split, Failed Over, Partitioned, R1 Updated, TransIdle, Invalid, Mixed ...
}

// WorstState picks the least healthy of a storage group's device states.
func WorstState(states []string) string {
	worst, rank := "", -1
	for _, s := range states {
		if r := StateRank(s); r > rank {
			worst, rank = s, r
		}
	}
	return worst
}

// RDFA lag. The RDFA performance category reports per RDF group (instance
// id = group number, an assumption for the probe). Lag is the age of the
// data the remote array has: time since the last cycle switch plus the last
// cycle's duration when Unisphere gives both, else twice the average cycle
// time (SRDF/A's usual RPO estimate).
func rdfaLag(row map[string]json.RawMessage) (float64, bool) {
	get := func(keys ...string) (float64, bool) {
		for _, k := range keys {
			for rk, v := range row {
				if strings.EqualFold(rk, k) {
					if f, ok, _ := perfValue(v); ok {
						return f, true
					}
				}
			}
		}
		return 0, false
	}
	since, ok1 := get("TimeSinceLastSwitch", "TimeSinceLastCycleSwitch")
	last, ok2 := get("DurationOfLastCycle", "LastCycleDuration")
	if ok1 && ok2 {
		return since + last, true
	}
	if avg, ok := get("AvgCycleTime", "AverageCycleTime"); ok {
		return 2 * avg, true
	}
	if ok2 {
		return 2 * last, true
	}
	return 0, false
}

// rdfaSamples turns one RDFA category answer into lag samples at the
// source interval time, newer than after.
func rdfaSamples(instance, array string, m CategoryMetrics, after time.Time) ([]metrics.Sample, time.Time) {
	var out []metrics.Sample
	var newest time.Time
	for _, inst := range m.MetricInstances {
		for _, row := range inst.Metrics {
			ts, ok := rowTime(row)
			if !ok || !ts.After(after) {
				continue
			}
			lag, ok := rdfaLag(row)
			if !ok {
				continue
			}
			if ts.After(newest) {
				newest = ts
			}
			out = append(out, metrics.NewSample("sanset_powermax_srdf_lag_seconds", lag, ts,
				metrics.L("instance", instance), metrics.L("array", array), metrics.L("rdf_group", inst.ID)))
		}
	}
	return out, newest
}

// repSamples is the hourly replication state, re-emitted every cycle.
func repSamples(instance, array string, r Replication, now time.Time) []metrics.Sample {
	var out []metrics.Sample
	base := []metrics.Label{metrics.L("instance", instance), metrics.L("array", array)}
	with := func(more ...metrics.Label) []metrics.Label {
		return append(append([]metrics.Label{}, base...), more...)
	}
	for _, g := range r.Groups {
		out = append(out, metrics.NewSample("sanset_powermax_rdf_group_devices", float64(g.Devices), now,
			with(metrics.L("rdf_group", strconv.Itoa(g.Number)), metrics.L("label", g.Label), metrics.L("remote_array", g.RemoteArray),
				metrics.L("remote_group", strconv.Itoa(g.RemoteNumber)), metrics.L("mode", g.Mode))...))
	}
	for _, s := range r.SRDF {
		states := append([]string(nil), s.States...)
		sort.Strings(states)
		l := with(metrics.L("sg", s.SG), metrics.L("rdf_group", strconv.Itoa(s.Group)))
		out = append(out, metrics.NewSample("sanset_powermax_srdf_state", 1, now,
			append(l, metrics.L("remote_array", s.RemoteArray), metrics.L("mode", s.Mode), metrics.L("state", s.State),
				metrics.L("states", strings.Join(states, ",")), metrics.L("rdf_type", s.Type))...))
		if s.HaveTracks {
			out = append(out, metrics.NewSample("sanset_powermax_srdf_invalid_tracks", s.Tracks, now, l...))
		}
	}
	for _, sg := range r.FailedSGs {
		out = append(out, metrics.NewSample("sanset_powermax_sg_replication_unread", 1, now, with(metrics.L("sg", sg))...))
	}
	for _, s := range r.Snaps {
		out = append(out, metrics.NewSample("sanset_powermax_sg_snapshots", float64(s.Snapshots), now, with(metrics.L("sg", s.SG))...))
	}
	return out
}
