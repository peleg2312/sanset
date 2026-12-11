package api

// "Definition changed" markers (docs/definition-changes.md). A source
// upgrade can change how a number is computed (ONTAP 9.18.1 show-space): the
// chart steps at the upgrade, the workload did not change, and every
// baseline would call it news. SANset finds each upgrade in the version
// series every poll already writes, tests the numbers of that object for a
// step at that moment with IOPS and MB/s steady, and marks the step as not
// real. The baselines (anomaly normals, insights, decay, capacity surge,
// runway, alert-draft replay, fingerprints) ask DefChanges which steps to
// re-baseline from. internal/defchange holds the logic; this file reads.
//
//	GET  /api/defchanges              markers, upgrades, the known-changes table
//	POST /api/defchanges/dismiss      {ID, Note, Undo}: "it was real" (admins)

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/defchange"
	"github.com/peleg2312/sanset/internal/topology"
)

const (
	defLookback    = 35 * 24 * time.Hour // the oldest upgrade looked for: the 5-week normals reach this far
	defVersionStep = 10 * time.Minute    // version history resolution
	defDataStep    = 5 * time.Minute     // numbers around an upgrade
	defTTL         = 10 * time.Minute
	defMaxUpgrades = 1000           // newest first: a whole ESXi rollout of a large cluster fits
	defChunkSpan   = 48 * time.Hour // upgrades of one system read together when this close
	defChunkMax    = 60             // and at most this many (one range read per number)
)

// defFamily is one number tested for a step at an upgrade: per system, or
// per member (ObjLabel: an ONTAP node, an ESXi host) for an object upgrade.
type defFamily struct {
	Platform, Family, Label, Unit string
	Metric, Agg                   string
	SysLabel, ObjLabel            string  // ObjLabel "": system upgrades only
	Scale                         float64 // in the query (VictoriaMetrics); 1 none
	Counter                       bool    // a counter: per-second rates, a drop is a restart (MDS reload)
}

var defFamilies = []defFamily{
	{defchange.PlatPowerMax, defchange.FamLatency, "Storage group write response time (average)", "ms", "sanset_powermax_storage_group_write_response_time", "avg", "array", "", 1, false},
	{defchange.PlatPowerMax, defchange.FamCapacity, "Pool (SRP) used", "bytes", "sanset_powermax_srp_used_bytes", "sum", "array", "", 1, false},
	// ONTAP: each node's own LUNs and aggregates (Harvest's node label) at its giveback; the cluster's total at its last node.
	{defchange.PlatONTAP, defchange.FamLatency, "LUN write latency (average)", "ms", "lun_avg_write_latency", "avg", "cluster", "node", 0.001, false}, // Harvest: microseconds
	{defchange.PlatONTAP, defchange.FamCapacity, "Aggregate used space", "bytes", "aggr_space_used", "sum", "cluster", "node", 1, false},
	{defchange.PlatPowerFlex, defchange.FamLatency, "Volume write latency (average)", "ms", "sanset_powerflex_volume_write_latency_ms", "avg", "system", "", 1, false},
	{defchange.PlatPowerFlex, defchange.FamCapacity, "Pool used", "bytes", "sanset_powerflex_pool_used_bytes", "sum", "system", "", 1, false},
	// MDS: TxWait ticks (2.5 µs) summed over the switch's ports, as seconds waited per second.
	{defchange.PlatMDS, defchange.FamLatency, "TxWait (time with zero credits, all ports)", "s/s", "sanset_mds_port_txwait_total", "sum", "instance", "", 2.5e-6, true},
	{defchange.PlatESXi, defchange.FamLatency, "HBA write latency (average)", "ms", "sanset_esx_hba_write_latency_ms", "avg", "vc", "host", 1, false},
	// A Unisphere upgrade: the storage groups of every array it serves, together.
	{defchange.PlatUnisphere, defchange.FamLatency, "Storage group write response time (average, its arrays)", "ms", "sanset_powermax_storage_group_write_response_time", "avg", "instance", "", 1, false},
}

// defDriver is one workload number that must stay steady for a step to be
// marked: the sum of Metrics, divided by Div for display.
type defDriver struct {
	Platform, Name, SysLabel, ObjLabel string
	Metrics                            []string
	Div                                float64
}

var defDrivers = []defDriver{
	{defchange.PlatPowerMax, "IOPS", "array", "", []string{"sanset_powermax_storage_group_host_ios"}, 1},
	{defchange.PlatPowerMax, "MB/s", "array", "", []string{"sanset_powermax_storage_group_host_mbs"}, 1},
	{defchange.PlatONTAP, "IOPS", "cluster", "node", []string{"lun_read_ops", "lun_write_ops"}, 1},
	{defchange.PlatONTAP, "MB/s", "cluster", "node", []string{"lun_read_data", "lun_write_data"}, 1e6},
	{defchange.PlatPowerFlex, "IOPS", "system", "", []string{"sanset_powerflex_volume_read_iops", "sanset_powerflex_volume_write_iops"}, 1},
	{defchange.PlatPowerFlex, "MB/s", "system", "", []string{"sanset_powerflex_volume_read_bytes_per_second", "sanset_powerflex_volume_write_bytes_per_second"}, 1e6},
	{defchange.PlatMDS, "Port use", "instance", "", []string{"sanset_mds_port_utilization_ratio"}, 1},
	{defchange.PlatESXi, "IOPS", "vc", "host", []string{"sanset_esx_hba_read_iops", "sanset_esx_hba_write_iops"}, 1},
	{defchange.PlatESXi, "MB/s", "vc", "host", []string{"sanset_esx_hba_read_kbps", "sanset_esx_hba_write_kbps"}, 1024},
	{defchange.PlatUnisphere, "IOPS", "instance", "", []string{"sanset_powermax_storage_group_host_ios"}, 1},
	{defchange.PlatUnisphere, "MB/s", "instance", "", []string{"sanset_powermax_storage_group_host_mbs"}, 1},
}

// defVersionQueries: the version series (the same the Advisories page reads).
// sanset_source_info: MDS per switch, PowerFlex per system, and the sources'
// own versions (Unisphere server, vCenter, Aria). Harvest: its own version on
// its metadata series (per poller).
var defVersionQueries = []struct{ query, platform string }{
	{"max by (instance, array, ucode) (last_over_time(sanset_powermax_array_info[20m]))", defchange.PlatPowerMax},
	{"max by (cluster, node, version) (last_over_time(node_labels[20m]))", defchange.PlatONTAP},
	{`max by (source, instance, version) (last_over_time(sanset_source_info{source=~"mds|powerflex|unisphere|vcenter|aria"}[20m]))`, ""},
	{`max by (poller, version) (last_over_time(metadata_component_status{version!=""}[20m]))`, defchange.PlatHarvest},
}

// isDefVersionQuery: one of the version history reads (tests count reads).
func isDefVersionQuery(q string) bool {
	return isDefTakeoverQuery(q) || slices.ContainsFunc(defVersionQueries, func(v struct{ query, platform string }) bool { return v.query == q })
}

// DefChangesResp is GET /api/defchanges.
type DefChangesResp struct {
	Markers  []defchange.Marker // newest first
	Upgrades []defchange.Upgrade
	// Takeovers: every ONTAP node taken over in the 5 weeks; Upgrade false is
	// a failure or a halt (version unchanged): a real event, never a marker.
	Takeovers []defchange.Takeover `json:",omitempty"`
	Known     []defchange.Known
	Counts    map[string]int // markers by status
	Active    int            // markers the baselines ignore now
	Window    string         // "2h"
	From      time.Time      // upgrades looked for since
	At        time.Time
	Disabled  bool     `json:",omitempty"`
	Errors    []string `json:",omitempty"`
	CanEdit   bool     // may dismiss (admins, the Settings rule)
	Why       string   `json:",omitempty"` // why not
}

// defEntry is the answer for one metrics client (the api's, the collector's;
// each test has its own).
type defEntry struct {
	resp   *DefChangesResp
	set    *defchange.Set
	at     time.Time
	judged map[string]defchange.Marker // finished upgrades (no more reads): key upgrade + family
	snaps  *Snapshots                  // the api's topology, for ESXi builds per host (defUseSnaps); nil in the collector
	load   sync.Mutex
}

var defState struct {
	mu   sync.Mutex
	cfg  config.DefChange
	by   map[*VMClient]*defEntry
	last *defchange.Set // the newest set of any client (defCurrent)
}

// SetDefChange applies api.defchange (config reload, overlay save, collector start).
func SetDefChange(c config.DefChange) {
	defState.mu.Lock()
	defer defState.mu.Unlock()
	if reflect.DeepEqual(defState.cfg, c) {
		return
	}
	old := defState.cfg
	old.Dismissed, old.Known = nil, nil
	nw := c
	nw.Dismissed, nw.Known = nil, nil
	rejudge := !reflect.DeepEqual(old, nw) || !reflect.DeepEqual(defState.cfg.Known, c.Known)
	for _, e := range defState.by {
		if rejudge {
			e.judged = nil // thresholds or known rows changed: judge again
		}
		e.at = time.Time{} // recompute on the next ask
	}
	defState.cfg = c
}

func defConf() config.DefChange {
	defState.mu.Lock()
	defer defState.mu.Unlock()
	return defState.cfg
}

// defCurrent is the newest computed set, without reading anything (nil: none yet).
func defCurrent() *defchange.Set {
	defState.mu.Lock()
	defer defState.mu.Unlock()
	return defState.last
}

// DefChanges is the current set of markers, read again at most every 10
// minutes (finished upgrades are judged once). Never nil.
func DefChanges(ctx context.Context, vc *VMClient, now time.Time) *defchange.Set {
	if vc == nil {
		return defchange.NewSet(nil)
	}
	defLoad(ctx, vc, now)
	defState.mu.Lock()
	defer defState.mu.Unlock()
	if e := defState.by[vc]; e != nil && e.set != nil {
		return e.set
	}
	return defchange.NewSet(nil)
}

func defEntryOf(vc *VMClient) *defEntry {
	defState.mu.Lock()
	defer defState.mu.Unlock()
	if defState.by == nil {
		defState.by = map[*VMClient]*defEntry{}
	}
	e := defState.by[vc]
	if e == nil {
		e = &defEntry{}
		defState.by[vc] = e
	}
	return e
}

func defLoad(ctx context.Context, vc *VMClient, now time.Time) *DefChangesResp {
	if vc == nil {
		return computeDefChanges(ctx, nil, nil, now, defConf(), map[string]defchange.Marker{})
	}
	e := defEntryOf(vc)
	fresh := func() *DefChangesResp {
		defState.mu.Lock()
		defer defState.mu.Unlock()
		if e.resp != nil && !e.at.IsZero() && time.Since(e.at) < defTTL {
			return e.resp
		}
		return nil
	}
	if r := fresh(); r != nil {
		return r
	}
	e.load.Lock()
	defer e.load.Unlock()
	if r := fresh(); r != nil {
		return r
	}
	cfg := defConf()
	defState.mu.Lock()
	judged, snaps := e.judged, e.snaps
	if judged == nil {
		judged = map[string]defchange.Marker{}
	}
	defState.mu.Unlock()
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
	defer cancel()
	r := computeDefChanges(lctx, vc, snaps, now, cfg, judged)
	set := defchange.NewSet(r.Markers)
	defState.mu.Lock()
	e.resp, e.set, e.at, e.judged = r, set, time.Now(), judged
	defState.last = set
	defState.mu.Unlock()
	return r
}

// defReset drops the cached answers (tests, dismissals).
func defReset() {
	defState.mu.Lock()
	for _, e := range defState.by {
		e.at = time.Time{}
	}
	defState.mu.Unlock()
}

func defKnown(cfg config.DefChange) []defchange.Known {
	out := slices.Clone(defchange.Builtin)
	for _, k := range cfg.Known {
		out = append(out, defchange.Known{Vendor: k.Vendor, Version: k.Version, Scope: k.Scope, Family: k.Family, Metric: k.Metric, Note: k.Note, Link: k.Link})
	}
	return out
}

func defStepCfg(cfg config.DefChange) defchange.StepCfg {
	c := defchange.DefaultStep()
	c.Window, c.MinRel, c.DriverTol = cfg.Window(), cfg.MinStep(), cfg.DriverTol()
	return c
}

// defUseSnaps lets the markers of a metrics client read the topology's
// version history (ESXi builds per host). Called when the routes are made;
// the collector has none.
func defUseSnaps(vc *VMClient, s *Snapshots) {
	if vc == nil || s == nil {
		return
	}
	e := defEntryOf(vc)
	defState.mu.Lock()
	e.snaps = s
	defState.mu.Unlock()
}

func computeDefChanges(ctx context.Context, vc *VMClient, snaps *Snapshots, now time.Time, cfg config.DefChange, judged map[string]defchange.Marker) *DefChangesResp {
	sc := defStepCfg(cfg)
	out := &DefChangesResp{Markers: []defchange.Marker{}, Upgrades: []defchange.Upgrade{}, Known: defKnown(cfg), Counts: map[string]int{},
		Window: defFmtDur(sc.Window), From: now.Add(-defLookback), At: now, Disabled: cfg.Disabled}
	if cfg.Disabled {
		return out
	}
	if vc == nil {
		out.Errors = append(out.Errors, "metrics store not configured: no version history")
		return out
	}
	var ontapVers []defchange.VersionSeries
	ups := defVersionHistory(ctx, vc, now, &out.Errors, &ontapVers)
	out.Takeovers = defTakeovers(ctx, vc, now.Add(-defLookback), now, defVersionStep, ontapVers)
	ups = append(ups, defHostUpgrades(ctx, snaps, now, &out.Errors)...)
	sort.SliceStable(ups, func(i, j int) bool { return ups[i].At.After(ups[j].At) })
	if len(ups) > defMaxUpgrades {
		out.Errors = append(out.Errors, fmt.Sprintf("%d upgrades in 5 weeks: only the newest %d are checked", len(ups), defMaxUpgrades))
		ups = ups[:defMaxUpgrades]
	}
	out.Upgrades = ups
	for _, ch := range defChunks(ups) {
		out.Markers = append(out.Markers, judgeChunk(ctx, vc, now, ch, ups, sc, out.Known, judged, &out.Errors)...)
	}
	out.Markers = defDedupe(out.Markers)
	sort.SliceStable(out.Markers, func(i, j int) bool { return out.Markers[i].At.After(out.Markers[j].At) })
	dis := map[string]config.DefDismissal{}
	for _, d := range cfg.Dismissed {
		dis[d.ID] = d
	}
	for i := range out.Markers {
		m := &out.Markers[i]
		if d, ok := dis[m.ID]; ok {
			m.Dismissed, m.DismissedBy, m.DismissedAt, m.Note = true, d.By, d.At, d.Note
		}
		out.Counts[m.Status]++
		if m.Dismissed {
			out.Counts["dismissed"]++
		}
		if m.Active() {
			out.Active++
		}
	}
	return out
}

// defVersionHistory: one range read per version series, 10-minute steps
// over 5 weeks, turned into upgrades the way each vendor upgrades.
func defVersionHistory(ctx context.Context, vc *VMClient, now time.Time, errs *[]string, ontapVers *[]defchange.VersionSeries) []defchange.Upgrade {
	var ups []defchange.Upgrade
	arrays := map[string][]string{} // Unisphere server -> its arrays
	for _, vq := range defVersionQueries {
		ser, err := vc.QueryRange(ctx, vq.query, now.Add(-defLookback), now, defVersionStep)
		if err != nil {
			if vq.platform != defchange.PlatHarvest { // Harvest's own metadata is optional
				*errs = append(*errs, "version history: "+shortErr(err))
			}
			continue
		}
		by := map[string][]defchange.VersionSeries{}
		for _, x := range ser {
			l := x.Labels
			vs := defchange.VersionSeries{}
			plat := vq.platform
			switch plat {
			case defchange.PlatPowerMax:
				vs.System, vs.Version = l["array"], l["ucode"]
				if in := l["instance"]; in != "" && vs.System != "" && !slices.Contains(arrays[in], vs.System) {
					arrays[in] = append(arrays[in], vs.System)
				}
			case defchange.PlatONTAP:
				vs.System, vs.Member, vs.Version = l["cluster"], l["node"], l["version"]
			case defchange.PlatHarvest:
				vs.System, vs.Version = l["poller"], l["version"]
			default:
				plat = l["source"]
				if _, ok := defchange.Vendors[plat]; !ok {
					continue
				}
				vs.System, vs.Version = l["instance"], l["version"]
			}
			for _, p := range x.Points {
				if p[1] > 0 && !math.IsNaN(p[1]) {
					vs.Times = append(vs.Times, p[0])
				}
			}
			if len(vs.Times) > 0 {
				by[plat] = append(by[plat], vs)
				if plat == defchange.PlatONTAP && ontapVers != nil {
					*ontapVers = append(*ontapVers, vs) // the takeovers' versions (takeover.go)
				}
			}
		}
		plats := make([]string, 0, len(by))
		for p := range by {
			plats = append(plats, p)
		}
		sort.Strings(plats)
		for _, p := range plats {
			ups = append(ups, defchange.Rolling(p, by[p])...)
		}
	}
	for i := range ups {
		if ups[i].Platform == defchange.PlatUnisphere {
			for _, a := range arrays[ups[i].System] {
				ups[i].Covers = append(ups[i].Covers, defchange.PlatPowerMax+"|"+a)
			}
			sort.Strings(ups[i].Covers)
		}
	}
	return ups
}

// defHostUpgrades: ESXi builds per host from the topology's version history
// (hourly builds; nothing when the api has no snapshot, as in the collector).
func defHostUpgrades(ctx context.Context, snaps *Snapshots, now time.Time, errs *[]string) []defchange.Upgrade {
	if snaps == nil {
		return nil
	}
	ref, err := snaps.Acquire()
	if err != nil {
		return nil
	}
	defer ref.Release()
	chg, err := ref.Snap.VersionChanges(ctx, now.Add(-defLookback))
	if err != nil {
		*errs = append(*errs, "ESXi version history: "+shortErr(err))
		return nil
	}
	var hc []defchange.HostChange
	for _, c := range chg {
		if c.Component == topology.CompESXi && c.From != "" && c.To != "" {
			hc = append(hc, defchange.HostChange{Host: c.Name, From: c.From, To: c.To, Since: c.Since, At: c.At, VC: c.Ref})
		}
	}
	if len(hc) == 0 {
		return nil
	}
	vs, err := ref.Snap.Versions(ctx)
	if err != nil {
		*errs = append(*errs, "ESXi versions: "+shortErr(err))
		return nil
	}
	place := map[string]string{} // host ref -> "vc / cluster"
	count := map[[2]string]int{} // place, version -> hosts on it now
	for _, v := range vs {
		if v.Component == topology.CompESXi {
			place[v.Ref] = v.Place
			count[[2]string{v.Place, v.Version}]++
		}
	}
	for i := range hc {
		pl := place[hc[i].VC]
		vcName, cl, _ := strings.Cut(pl, " / ")
		if vcName == "" { // the ref is host:vc/name
			vcName, _, _ = strings.Cut(strings.TrimPrefix(hc[i].VC, "host:"), "/")
		}
		hc[i].VC, hc[i].Cluster, hc[i].StillOld = vcName, cl, count[[2]string{pl, hc[i].From}]
	}
	return defchange.HostUpgrades(hc)
}

// defChunks groups upgrades of one platform, system and scope that are close
// in time, so each number is read once for all of them (one ESXi cluster's
// rollout, the nodes of one ONTAP cluster).
func defChunks(ups []defchange.Upgrade) [][]defchange.Upgrade {
	by := map[string][]defchange.Upgrade{}
	var keys []string
	for _, u := range ups {
		k := u.Platform + "|" + u.System + "|" + u.Scope
		if _, ok := by[k]; !ok {
			keys = append(keys, k)
		}
		by[k] = append(by[k], u)
	}
	var out [][]defchange.Upgrade
	for _, k := range keys {
		list := by[k]
		sort.Slice(list, func(i, j int) bool { return list[i].At.Before(list[j].At) })
		var cur []defchange.Upgrade
		for _, u := range list {
			if len(cur) > 0 && (u.At.Sub(cur[0].At) > defChunkSpan || len(cur) >= defChunkMax) {
				out = append(out, cur)
				cur = nil
			}
			cur = append(cur, u)
		}
		if len(cur) > 0 {
			out = append(out, cur)
		}
	}
	return out
}

// defDedupe: an ONTAP node marker at the same moment and number as its
// cluster's (the last node) is the cluster's: keep that one.
func defDedupe(ms []defchange.Marker) []defchange.Marker {
	sys := map[string]bool{}
	for _, m := range ms {
		if m.Scope == defchange.ScopeSystem {
			sys[m.Platform+"|"+m.System+"|"+m.Family+"|"+m.At.String()] = true
		}
	}
	return slices.DeleteFunc(ms, func(m defchange.Marker) bool {
		return m.Scope == defchange.ScopeObject && sys[m.Platform+"|"+m.System+"|"+m.Family+"|"+m.At.String()]
	})
}

func defFmtDur(d time.Duration) string {
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dm", int(d.Minutes()))
}

// defObjKey is the member an upgrade's numbers are read for ("" = the system).
func defObjKey(u defchange.Upgrade, objLabel string) string {
	if u.Scope == defchange.ScopeObject && objLabel != "" {
		return u.Object
	}
	return ""
}

// judgeChunk marks the families of upgrades of one system close in time.
// Each number is read once for the chunk; a finished upgrade (the window
// after its quiet span has passed) is judged once and kept in judged.
func judgeChunk(ctx context.Context, vc *VMClient, now time.Time, ch, all []defchange.Upgrade, sc defchange.StepCfg, known []defchange.Known,
	judged map[string]defchange.Marker, errs *[]string) []defchange.Marker {
	plat, scope := ch[0].Platform, ch[0].Scope
	var fams []defFamily
	for _, f := range defFamilies {
		if f.Platform == plat && (scope == defchange.ScopeSystem || f.ObjLabel != "") {
			fams = append(fams, f)
		}
	}
	// A known row for a family SANset does not measure here: expected only.
	for _, k := range known {
		if !strings.EqualFold(k.Vendor, plat) || defchange.RowScope(k) != scope {
			continue
		}
		if !slices.ContainsFunc(fams, func(f defFamily) bool { return f.Family == k.Family }) {
			fams = append(fams, defFamily{Platform: plat, Family: k.Family, Label: k.Metric})
		}
	}
	if len(fams) == 0 {
		return nil
	}
	type state struct {
		qf, qt time.Time
		done   bool
	}
	st := make([]state, len(ch))
	var spanFrom, spanTo time.Time
	for i, u := range ch {
		f, t := defchange.Quiet(u, all, sc.Gap)
		st[i] = state{f, t, !now.Before(t.Add(sc.Window))}
		if spanFrom.IsZero() || f.Before(spanFrom) {
			spanFrom = f
		}
		if t.After(spanTo) {
			spanTo = t
		}
	}
	readFrom, readTo := spanFrom.Add(-sc.Window-defDataStep).Truncate(defDataStep), spanTo.Add(sc.Window+defDataStep)
	sys := ch[0].System
	// Workload numbers, read once for the chunk when a step needs them.
	var drv map[string]map[string][][2]float64 // driver name -> object -> points
	readDrivers := func() {
		if drv != nil {
			return
		}
		drv = map[string]map[string][][2]float64{}
		for _, d := range defDrivers {
			if d.Platform != plat || scope == defchange.ScopeObject && d.ObjLabel == "" {
				continue
			}
			objLabel := ""
			if scope == defchange.ScopeObject {
				objLabel = d.ObjLabel
			}
			sum := map[string][][2]float64{}
			for _, m := range d.Metrics {
				got, _, err := defReadGroup(ctx, vc, m, "sum", d.SysLabel, sys, objLabel, ch, 1, false, readFrom, readTo)
				if err != nil {
					*errs = append(*errs, fmt.Sprintf("%s %s: %s", sys, d.Name, shortErr(err)))
					for i := range st {
						st[i].done = false
					}
				}
				for k, pts := range got {
					sum[k] = addPoints(sum[k], pts)
				}
			}
			for k := range sum {
				for i := range sum[k] {
					sum[k][i][1] /= d.Div
				}
			}
			drv[d.Name] = sum
		}
	}
	driversFor := func(obj string, i int) []defchange.Driver {
		readDrivers()
		out := []defchange.Driver{}
		for _, d := range defDrivers {
			if d.Platform != plat {
				continue
			}
			pts := drv[d.Name][obj]
			if len(pts) == 0 {
				continue
			}
			s, steady := defchange.SteadyAround(pts, st[i].qf, st[i].qt, sc)
			if !s.Enough {
				continue
			}
			out = append(out, defchange.Driver{Name: d.Name, Before: roundTo(s.Before), After: roundTo(s.After), Steady: steady})
		}
		return out
	}
	var out []defchange.Marker
	for _, f := range fams {
		var data, raw map[string][][2]float64
		need := false
		for i, u := range ch {
			if st[i].done && f.Metric != "" {
				if _, ok := judged[defKey(u, f)]; !ok {
					need = true
				}
			}
		}
		if need {
			objLabel := ""
			if scope == defchange.ScopeObject {
				objLabel = f.ObjLabel
			}
			var err error
			data, raw, err = defReadGroup(ctx, vc, f.Metric, f.Agg, f.SysLabel, sys, objLabel, ch, f.Scale, f.Counter, readFrom, readTo)
			if err != nil {
				*errs = append(*errs, fmt.Sprintf("%s %s: %s", sys, f.Label, shortErr(err)))
				continue
			}
		}
		for i, u := range ch {
			key := defKey(u, f)
			if m, ok := judged[key]; ok {
				if m.Status != "" {
					out = append(out, m)
				}
				continue
			}
			sysID := u.System
			if u.Object != "" {
				sysID += "/" + u.Object
			}
			m := defchange.Marker{ID: defchange.MarkerID(u.Platform, sysID, f.Family, u.From, u.To), Platform: u.Platform, Component: u.Component(),
				System: u.System, Object: u.Object, Group: u.Group, Scope: u.Scope, Family: f.Family, Metric: f.Label, Unit: f.Unit,
				From: u.From, To: u.To, At: u.At, Start: u.Start, MixedFrom: u.MixedFrom, MixedTo: u.MixedTo,
				QuietFrom: st[i].qf, QuietTo: st[i].qt, Covers: u.Covers}
			kn := defchange.KnownFor(known, u, f.Family)
			if !st[i].done {
				defchange.Judge(&m, defchange.Step{}, nil, kn)
				if m.Status == "" {
					m.Status = defchange.Waiting
					m.Why = fmt.Sprintf("upgraded %s ago: judged once %s of numbers after it are in", fmtAgo(now.Sub(u.At)), defFmtDur(sc.Window))
				}
				out = append(out, m)
				continue
			}
			var num defchange.Step
			obj := defObjKey(u, f.ObjLabel)
			if pts := data[obj]; len(pts) > 0 {
				num = defchange.StepAround(pts, st[i].qf, st[i].qt, sc)
				m.CountersReset = f.Counter && defchange.ResetNear(raw[obj], u.Start.Add(-defDataStep), st[i].qt)
			}
			var drivers []defchange.Driver
			if num.Step {
				drivers = driversFor(obj, i)
			}
			defchange.Judge(&m, num, drivers, kn)
			defchange.NeedsKnown(&m)
			if m.CountersReset && m.Why != "" {
				m.Why += "; the counters restarted at the upgrade (reload): the drop is left out"
			}
			if st[i].done {
				judged[key] = m // remembered; no step and nothing known: not listed
			}
			if m.Status != "" {
				out = append(out, m)
			}
		}
	}
	return out
}

func defKey(u defchange.Upgrade, f defFamily) string {
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%d", u.Platform, u.System, u.Object, f.Family, u.From, u.To, u.At.Unix())
}

func fmtAgo(d time.Duration) string {
	if d < time.Hour {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	return fmt.Sprintf("%.1f h", d.Hours())
}

func roundTo(v float64) float64 {
	if math.Abs(v) >= 100 {
		return math.Round(v)
	}
	return math.Round(v*100) / 100
}

var reDefLabel = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// defReadGroup reads one number for the upgrades of a chunk at 5-minute
// steps, one range read: by system, or by member (objLabel) for object
// upgrades. Several series per key (a store that does not aggregate) are
// folded with agg. A counter is summed raw and turned into rates here, so a
// reload's drop is a restart, not a step (raw: the summed counter).
func defReadGroup(ctx context.Context, vc *VMClient, metric, agg, sysLabel, sys, objLabel string, ch []defchange.Upgrade, scale float64, counter bool,
	from, to time.Time) (data, raw map[string][][2]float64, err error) {
	if !reDefLabel.MatchString(sysLabel) || objLabel != "" && !reDefLabel.MatchString(objLabel) {
		return nil, nil, fmt.Errorf("bad label")
	}
	sel, by := fmt.Sprintf("%s=%q", sysLabel, sys), sysLabel
	if objLabel != "" {
		var alt []string
		for _, u := range ch {
			if u.Object != "" && !slices.Contains(alt, regexp.QuoteMeta(u.Object)) {
				alt = append(alt, regexp.QuoteMeta(u.Object))
			}
		}
		sel += fmt.Sprintf(",%s=~%q", objLabel, strings.Join(alt, "|"))
		by += ", " + objLabel
	}
	if counter {
		agg = "sum"
	}
	q := fmt.Sprintf("%s by (%s) (%s{%s})", agg, by, metric, sel)
	if !counter && scale != 1 && scale != 0 {
		q = fmt.Sprintf("(%s) * %g", q, scale)
	}
	ser, err := vc.QueryRange(ctx, q, from, to, defDataStep)
	if err != nil {
		return nil, nil, err
	}
	type acc struct{ sum, n map[float64]float64 }
	fold := map[string]*acc{}
	for _, x := range ser {
		k := ""
		if objLabel != "" {
			k = x.Labels[objLabel]
		}
		a := fold[k]
		if a == nil {
			a = &acc{map[float64]float64{}, map[float64]float64{}}
			fold[k] = a
		}
		for _, p := range x.Points {
			if math.IsNaN(p[1]) {
				continue
			}
			a.sum[p[0]] += p[1]
			a.n[p[0]]++
		}
	}
	data, raw = map[string][][2]float64{}, map[string][][2]float64{}
	for k, a := range fold {
		pts := make([][2]float64, 0, len(a.sum))
		for t, v := range a.sum {
			if agg == "avg" {
				v /= a.n[t]
			}
			pts = append(pts, [2]float64{t, v})
		}
		sort.Slice(pts, func(i, j int) bool { return pts[i][0] < pts[j][0] })
		if counter {
			raw[k] = pts
			rates, _ := defchange.CounterRates(pts)
			for i := range rates {
				rates[i][1] *= scale
			}
			pts = rates
		}
		data[k] = pts
	}
	return data, raw, nil
}

// addPoints adds b to a by time (a time missing on one side keeps the other's value).
func addPoints(a, b [][2]float64) [][2]float64 {
	if len(a) == 0 {
		return b
	}
	m := map[float64]float64{}
	for _, p := range a {
		m[p[0]] = p[1]
	}
	for _, p := range b {
		m[p[0]] += p[1]
	}
	out := make([][2]float64, 0, len(m))
	for t, v := range m {
		out = append(out, [2]float64{t, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0] < out[j][0] })
	return out
}

// ---- what the baselines ask ----

// defKindPlatform: a latency family kind (insights, anomaly) -> platform.
var defKindPlatform = map[string]string{"sg": defchange.PlatPowerMax, "pflex": defchange.PlatPowerFlex, "ontap": defchange.PlatONTAP}

// defRebase is what a number of kind/system from a window ending at
// before must be multiplied by to compare with now (ok), or drop when
// the old number cannot be translated (an expected change with no measured
// step): leave it out.
func defRebase(set *defchange.Set, kind, system string, before, now time.Time) (factor float64, drop bool) {
	plat := defKindPlatform[kind]
	if plat == "" || set == nil {
		return 1, false
	}
	f, ok := set.Factor(plat, system, defchange.FamLatency, before, now)
	return f, !ok
}

// defRebaseMedian puts a 4-week median of kind/system on today's
// definition. With a step in the last 2 weeks most of the window is the old
// level: times the step (left out, drop, when the step was not measured).
// Older steps: the median is already the new level.
func defRebaseMedian(set *defchange.Set, kind, system string, v float64, now time.Time) (float64, bool) {
	plat := defKindPlatform[kind]
	if plat == "" || set == nil {
		return v, false
	}
	if set.First(plat, system, defchange.FamLatency, now.Add(-14*24*time.Hour), now) == nil {
		return v, false
	}
	f, ok := set.Factor(plat, system, defchange.FamLatency, now.Add(-28*24*time.Hour), now)
	if !ok {
		return v, true
	}
	return v * f, false
}

// DefChangeMark is a marker as charts and rows show it.
type DefChangeMark struct {
	At   time.Time
	Text string
	ID   string
}

func defMark(m *defchange.Marker) *DefChangeMark {
	return &DefChangeMark{At: m.At, Text: m.Text, ID: m.ID}
}

// defForecast is forecast, re-baselined: with a used-space step from a new
// definition inside the history, the trend is fitted on the days after it
// only (fewer than minTrendDays: no trend yet), so the step is not growth.
func defForecast(set *defchange.Set, p *Pool) {
	if len(p.History) == 0 || set == nil {
		forecast(p)
		return
	}
	first := time.Unix(int64(p.History[0][0]), 0)
	last := time.Unix(int64(p.History[len(p.History)-1][0]), 0).Add(24 * time.Hour)
	m := set.Last(p.Platform, p.Array, defchange.FamCapacity, first, last)
	if m == nil {
		forecast(p)
		return
	}
	q := *p
	q.History = nil
	for _, h := range p.History {
		if h[0] >= float64(m.At.Unix()) { // a day that starts after the change: all new definition
			q.History = append(q.History, h)
		}
	}
	forecast(&q)
	p.GrowthPerDay, p.DaysLeft, p.DaysLow, p.DaysHigh, p.New = q.GrowthPerDay, q.DaysLeft, q.DaysLow, q.DaysHigh, q.New
	p.DefChange = defMark(m)
}

var reDefMetric = regexp.MustCompile(`[a-zA-Z_][a-zA-Z0-9_]*`)

// defForQuery: the markers and the platform, family and system label of the
// first metric in a query that has them ("" family: none, the replay is plain).
func defForQuery(ctx context.Context, vc *VMClient, q string) (set *defchange.Set, plat, fam, label string) {
	for _, n := range reDefMetric.FindAllString(q, -1) {
		if p, f, l := defchange.MetricFamily(n); f != "" {
			set = DefChanges(ctx, vc, time.Now())
			if set.Len() == 0 {
				return set, "", "", ""
			}
			return set, p, f, l
		}
	}
	return nil, "", "", ""
}

// ---- HTTP ----

func (s *Server) defchanges(w http.ResponseWriter, r *http.Request) {
	res := defLoad(r.Context(), s.Metrics, time.Now())
	out := *res
	q := r.URL.Query()
	plat, sys, st := q.Get("platform"), q.Get("system"), q.Get("status")
	all := q.Get("all") == "1"
	out.CanEdit, out.Why = false, "the Settings store is off in this build"
	if s.Settings != nil {
		out.CanEdit, out.Why, _ = s.canEditSettings(r)
	}
	out.Markers = []defchange.Marker{}
	for _, m := range res.Markers {
		switch {
		case plat != "" && m.Platform != plat, sys != "" && m.System != sys:
			continue
		case st == "dismissed" && !m.Dismissed:
			continue
		case st != "" && st != "dismissed" && m.Status != st:
			continue
		case st == "" && !all && m.Status != defchange.Marked && m.Status != defchange.Expected:
			continue
		}
		out.Markers = append(out.Markers, m)
	}
	writeJSON(w, &out)
}

type defDismissReq struct {
	ID   string
	Note string
	Undo bool
}

// defDismiss serves POST /api/defchanges/dismiss: an admin says a marked step
// was real (Undo: marks it again). Kept in the Settings overlay.
func (s *Server) defDismiss(w http.ResponseWriter, r *http.Request) {
	sc := s.Settings
	if sc == nil {
		writeErr(w, http.StatusNotFound, errors.New("the Settings store is off in this build"))
		return
	}
	can, why, user := s.canEditSettings(r)
	if !can {
		writeErr(w, http.StatusForbidden, errors.New(why))
		return
	}
	var in defDismissReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil || in.ID == "" {
		writeErr(w, http.StatusBadRequest, errors.New("send {ID, Note, Undo}"))
		return
	}
	res := defLoad(r.Context(), s.Metrics, time.Now())
	if !slices.ContainsFunc(res.Markers, func(m defchange.Marker) bool { return m.ID == in.ID }) {
		writeErr(w, http.StatusNotFound, fmt.Errorf("no marker %q", in.ID))
		return
	}
	note := strings.TrimSpace(in.Note)
	note = note[:min(len(note), 300)]
	now := time.Now().UTC().Truncate(time.Second)
	sc.mu.Lock()
	defer sc.mu.Unlock()
	for try := 0; ; try++ {
		base, ov, ver, err := s.readSettings(r.Context())
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		before, err := config.Effective(ov.Apply(base))
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		ds := slices.DeleteFunc(slices.Clone(before.API.DefChange.Dismissed), func(d config.DefDismissal) bool { return d.ID == in.ID })
		what := "Definition change marked again: " + in.ID
		if !in.Undo {
			ds = append(ds, config.DefDismissal{ID: in.ID, By: user, At: now.Format(time.RFC3339), Note: note})
			what = "Definition change dismissed (it was real): " + in.ID
		}
		if n := len(ds); n > config.MaxDefDismissals {
			ds = ds[n-config.MaxDefDismissals:]
		}
		if note != "" {
			what += ": " + note
		}
		ov.DefChangeDismissed = &ds
		ov.History = append(ov.History, config.Change{At: now, User: user, What: what})
		if n := len(ov.History); n > config.MaxHistory {
			ov.History = ov.History[n-config.MaxHistory:]
		}
		if err := config.CheckOverlay(base, ov); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		eff, err := config.Effective(ov.Apply(base))
		if err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		data, err := config.MarshalOverlay(ov)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		if len(data) > config.MaxOverlayBytes {
			writeErr(w, http.StatusRequestEntityTooLarge, config.ErrOverlayTooBig)
			return
		}
		_, err = sc.Store.Write(r.Context(), data, ver)
		if errors.Is(err, ErrSettingsConflict) && try < 3 {
			continue
		}
		if err != nil {
			writeErr(w, http.StatusBadGateway, fmt.Errorf("could not save: %w", err))
			return
		}
		slog.Info("settings changed", "user", user, "section", "defchange_dismissed", "what", what, "where", sc.Store.Where())
		if sc.Apply != nil {
			sc.Apply(eff)
		}
		SetDefChange(eff.API.DefChange)
		defReset()
		s.defchanges(w, r)
		return
	}
}

// defchangesTool is the MCP tool definition_changes.
func (s *Server) defchangesTool(ctx context.Context, a args) (any, error) {
	res := defLoad(ctx, s.Metrics, time.Now())
	type row struct {
		ID, Status, Component, System, Family, Metric, From, To, At, Why, Text string
		Object, Scope, MixedFrom, MixedTo, LeftOut                             string             `json:",omitempty"`
		Before, After, ChangePct                                               float64            `json:",omitempty"`
		Drivers                                                                []defchange.Driver `json:",omitempty"`
		Known                                                                  string             `json:",omitempty"`
		Dismissed                                                              bool               `json:",omitempty"`
	}
	var rows []row
	for _, m := range res.Markers {
		if p := a.str("platform"); p != "" && !strings.EqualFold(m.Platform, p) {
			continue
		}
		if sy := a.str("system"); sy != "" && !strings.EqualFold(m.System, sy) {
			continue
		}
		if st := a.str("status"); st != "" && m.Status != st {
			continue
		}
		x := row{ID: m.ID, Status: m.Status, Component: m.Component, System: m.System, Family: m.Family, Metric: m.Metric, From: m.From, To: m.To,
			At: m.At.Format(time.RFC3339), Why: m.Why, Text: m.Text, Before: m.Before, After: m.After, ChangePct: m.ChangePct, Drivers: m.Drivers, Dismissed: m.Dismissed}
		if m.Known != nil {
			x.Known = m.Known.Note + " " + m.Known.Link
		}
		x.Object, x.Scope = m.Object, m.Scope
		if !m.MixedFrom.IsZero() {
			x.MixedFrom, x.MixedTo = m.MixedFrom.Format(time.RFC3339), "still mixed"
			if !m.MixedTo.IsZero() {
				x.MixedTo = m.MixedTo.Format(time.RFC3339)
			}
		}
		if !m.QuietFrom.IsZero() {
			x.LeftOut = m.QuietFrom.Format(time.RFC3339) + " .. " + m.QuietTo.Format(time.RFC3339)
		}
		rows = append(rows, x)
	}
	return map[string]any{"markers": rows, "upgrades": len(res.Upgrades), "active": res.Active, "window": res.Window, "errors": res.Errors,
		"note": "Each object at its own upgrade: ONTAP per node at its giveback (takeover left out) and the cluster when its last node is done, ESXi per host, PowerMax per array, MDS per switch, PowerFlex per system, Unisphere/vCenter/Aria/Harvest as sources; MixedFrom..MixedTo is the system's mixed-version window. marked: the number stepped at the upgrade while IOPS and MB/s stayed steady (not real); expected: a known change for that upgrade; real: the workload changed too (not marked). Active markers are ignored by the anomaly, insights, decay, surge, runway and alert-draft baselines."}, nil
}
