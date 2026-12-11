package api

// Insights: what stands out now, without anyone asking about one VM.
//
//   - Off normal: storage groups, PowerFlex volumes and NetApp volumes slow by
//     the one rule (slowRule): write latency over the last 15 minutes over
//     lim().SlowMs and, when the normal is known, lim().SlowRatio times it. "Normal" is the 4-week median, the same
//     baseline the VM diagnosis uses. The collector precomputes it every six
//     hours as sanset_baseline_write_latency_ms (BaselineSamples), so this
//     page reads a few thousand stored numbers instead of 28 days of samples;
//     until the first run it computes the median itself.
//   - Filling up: pools that will be full within N days at their growth
//     (the Capacity page's own trend line).
//
// The same numbers go to Grafana: the collector writes the baselines and the
// runway (sanset_capacity_days_left), so alerts can say "3x normal" or
// "full in 30 days" without SANset in the loop.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/defchange"
	"github.com/peleg2312/sanset/internal/metrics"
)

// baseFamily is one kind of object with a write latency to baseline.
type baseFamily struct {
	Kind   string   // sg | pflex | ontap
	Label  string   // shown to people
	Metric string   // write latency series
	By     []string // first: system label; the rest join into the id
	Scale  float64  // to milliseconds
}

var baseFamilies = []baseFamily{
	{"sg", "PowerMax storage group", "sanset_powermax_storage_group_write_response_time", []string{"array", "id"}, 1},
	{"pflex", "PowerFlex volume", "sanset_powerflex_volume_write_latency_ms", []string{"system", "volume"}, 1},
	{"ontap", "NetApp volume", "lun_avg_write_latency", []string{"cluster", "svm", "volume"}, 0.001}, // Harvest: microseconds
	{"vast", "VAST volume", "sanset_vast_volume_write_latency_ms", []string{"cluster", "volume"}, 1},
}

// BaselineMetric holds the precomputed 4-week median write latency (kind
// vm_read: a VM's read latency; the name stays for Grafana).
const BaselineMetric = "sanset_baseline_write_latency_ms"

func (f baseFamily) by() string { return strings.Join(f.By, ", ") }

func (f baseFamily) scale(q string) string {
	if f.Scale == 1 {
		return q
	}
	return fmt.Sprintf("(%s) * %g", q, f.Scale)
}

func (f baseFamily) key(l map[string]string) string {
	id := make([]string, 0, len(f.By)-1)
	for _, b := range f.By[1:] {
		id = append(id, l[b])
	}
	return l[f.By[0]] + "\x00" + strings.Join(id, "/")
}

func (f baseFamily) normalQuery() string {
	return f.scale(norm28("max by (" + f.by() + ") (" + latAlt(f.Metric, func(m string) string { return "quantile_over_time(0.5, " + m + "[28d])" }) + ")"))
}

// recentQuery counts the objects that reported in the last hour.
func (f baseFamily) recentQuery() string {
	return "count(max by (" + f.by() + ") (" + latAlt(f.Metric, func(m string) string { return "last_over_time(" + m + "[1h])" }) + "))"
}

// BaselineMinAge is how much history an object needs before its 4-week
// median counts as its normal. A median of the first minutes or hours is
// not a normal: one storage group stored 14.57 ms from its first minutes
// against a real 28-day median of 0.51 ms. Without it an object has no
// normal ("normal not known yet") and is judged by the slow limit alone.
const BaselineMinAge = 72 * time.Hour

// norm28 keeps a 4-week median only for series that already had samples
// BaselineMinAge ago. q holds "quantile_over_time(0.5, SEL[28d])" once; the
// same text with count_over_time(SEL[1d] offset 3d) is the age test, so the
// labels of both sides match for "and".
func norm28(q string) string {
	age := strings.ReplaceAll(q, "quantile_over_time(0.5, ", "count_over_time(")
	age = strings.ReplaceAll(age, "[28d]", fmt.Sprintf("[1d] offset %dh", int(BaselineMinAge.Hours())))
	return "(" + q + ") and (" + age + ")"
}

func (f baseFamily) nowQuery() string {
	return f.scale("max by (" + f.by() + ") (" + latAlt(f.Metric, func(m string) string { return "avg_over_time(" + m + "[15m])" }) + ")")
}

// BaselineSamples computes every family's 4-week median write latency, for
// the collector to store (state series: re-emitted until the next run).
// Objects with less than BaselineMinAge of history get none. young is how
// many objects reported in the last hour but have no baseline yet: while it
// is a large share the collector recomputes sooner.
func BaselineSamples(ctx context.Context, vc *VMClient, now time.Time) (out []metrics.Sample, young, total int, err error) {
	var errs []error
	recent := func(q string) int {
		ser, err := vc.QueryRange(ctx, q, now, now, time.Minute)
		if err != nil || len(ser) == 0 || len(ser[0].Points) == 0 {
			return 0
		}
		return int(ser[0].Points[len(ser[0].Points)-1][1])
	}
	defs := DefChanges(ctx, vc, now) // definition changes at upgrades: re-baselined (defchange.go)
	for _, f := range baseFamilies {
		ser, err := vc.QueryRange(ctx, f.normalQuery(), now, now, time.Minute)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f.Kind, err))
			continue
		}
		n := recent(f.recentQuery())
		total += n
		young += max(0, n-len(ser))
		for _, x := range ser {
			n := len(x.Points)
			if n == 0 || math.IsNaN(x.Points[n-1][1]) {
				continue
			}
			sys, id, _ := strings.Cut(f.key(x.Labels), "\x00")
			v, drop := defRebaseMedian(defs, f.Kind, sys, x.Points[n-1][1], now)
			if drop {
				continue
			}
			out = append(out, metrics.NewSample(BaselineMetric, v, now,
				metrics.L("kind", f.Kind), metrics.L("system", sys), metrics.L("id", id)))
		}
	}
	// VMs too (kind "vm", system = vCenter, id = vCenter/name, vmKey): on a bad day thousands of VMs are
	// over the slow limit and /api/estate needs each one's normal to tell
	// slow from always-high; live, that is one 28-day query per minute.
	// Reads too (kind "vm_read"): the VM page shows both normals.
	for _, k := range []struct{ kind, q string }{{"vm", vmNormalQuery}, {"vm_read", vmReadNormalQuery}} {
		ser, verr := vc.QueryRange(ctx, k.q, now, now, time.Minute)
		if verr != nil {
			errs = append(errs, fmt.Errorf("%s: %w", k.kind, verr))
			continue
		}
		if k.kind == "vm" {
			n := recent("count(max by (vc, vm) (last_over_time(sanset_vm_write_latency_ms[1h])))")
			total += n
			young += max(0, n-len(ser))
		}
		for _, x := range ser {
			n := len(x.Points)
			if n == 0 || math.IsNaN(x.Points[n-1][1]) || x.Labels["vm"] == "" {
				continue
			}
			// A series without vc (older data, unmapped vCenter) is stored as
			// "/name"; readers match it by name only where the name is unique.
			out = append(out, metrics.NewSample(BaselineMetric, x.Points[n-1][1], now,
				metrics.L("kind", k.kind), metrics.L("system", x.Labels["vc"]), metrics.L("id", vmKeyOf(x.Labels))))
		}
	}
	return out, young, total, errors.Join(errs...)
}

// vmNormalQuery and vmReadNormalQuery are every VM's 4-week median write
// and read latency (old enough VMs only).
var (
	vmNormalQuery     = norm28("max by (vc, vm) (quantile_over_time(0.5, sanset_vm_write_latency_ms[28d]))")
	vmReadNormalQuery = norm28("max by (vc, vm) (quantile_over_time(0.5, sanset_vm_read_latency_ms[28d]))")
)

// baselineVMKey is the VM key of a stored VM baseline. Baselines stored
// before VMs were keyed by vCenter have id = name: read as "/name".
func baselineVMKey(l map[string]string) string {
	if id := l["id"]; strings.Contains(id, "/") {
		return id
	}
	return vmKey("", l["id"])
}

// slowRule is the one slow rule for Home, Insights, Health and the lists:
// write latency now at least lim().SlowMs and, when its normal is known, at
// least lim().SlowRatio times that normal. Without a normal (too little
// history) the limit alone decides.
func slowRule(now, normal float64, known bool) bool {
	return now >= lim().SlowMs && (!known || now >= lim().SlowRatio*normal)
}

// ratioFloorMs is the smallest normal a ratio divides by: a PowerFlex volume
// with a 0.08 ms normal at 8 ms is not "×100" worse than a group at 3x.
const ratioFloorMs = 0.5

// normRatio is now over its normal, the normal floored at ratioFloorMs.
func normRatio(now, norm float64) float64 { return now / math.Max(norm, ratioFloorMs) }

// storedSet is every baseline the collector stored (BaselineSamples), read
// in one query and cached normCacheTTL: they change every six hours.
type storedSet struct {
	obj      map[string]float64 // storage families: kind\x00system\x00id
	vmW, vmR map[string]float64 // VM write and read normals, keyed like vmKeyOf (not canon'd)
	kinds    map[string]bool    // kinds with at least one baseline: absent from a kind that has some = too young
}

// normCacheTTL is how long the stored baselines are kept (they change every 6 h).
const normCacheTTL = 10 * time.Minute

// stored is the cached set of stored baselines.
func (s *Server) stored() (*storedSet, error) {
	return s.normCache.getTTL("all", normCacheTTL, func() (*storedSet, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		m, err := s.instant(ctx, `last_over_time(`+BaselineMetric+`[12h])`, func(l map[string]string) string {
			return l["kind"] + "\x00" + l["system"] + "\x00" + l["id"]
		})
		if err != nil {
			return nil, err
		}
		st := &storedSet{obj: map[string]float64{}, vmW: map[string]float64{}, vmR: map[string]float64{}, kinds: map[string]bool{}}
		for k, v := range m {
			kind, rest, _ := strings.Cut(k, "\x00")
			_, id, _ := strings.Cut(rest, "\x00")
			st.kinds[kind] = true
			switch kind {
			case "vm":
				st.vmW[baselineVMKey(map[string]string{"id": id})] = v
			case "vm_read":
				st.vmR[baselineVMKey(map[string]string{"id": id})] = v
			default:
				st.obj[k] = v
			}
		}
		return st, nil
	})
}

// seasonalStored reads the stored hour-of-week normals of storage groups
// and volumes (not VMs: the VM page reads its own). Written hourly; a
// normal older than 2 hours is not this hour's.
func (s *Server) seasonalStored() map[string]Normal {
	m, _ := s.seasCache.getTTL("all", normCacheTTL, func() (map[string]Normal, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.readSeasonal(ctx), nil
	})
	return m
}

func (s *Server) readSeasonal(ctx context.Context) map[string]Normal {
	key := func(l map[string]string) string { return normKey(l["kind"], l["system"], l["id"]) }
	out := map[string]Normal{}
	mean, err := s.instant(ctx, `last_over_time(`+NormalMetric+`{kind!="vm"}[2h])`, key)
	if err != nil || len(mean) == 0 {
		return out
	}
	std, _ := s.instant(ctx, `last_over_time(`+NormalStdMetric+`{kind!="vm"}[2h])`, key)
	for k, m := range mean {
		kind, rest, _ := strings.Cut(k, "\x00")
		sys, id, _ := strings.Cut(rest, "\x00")
		out[k] = Normal{Kind: kind, System: sys, ID: id, Mean: m, Std: std[k]}
	}
	return out
}

// storedNow is the stored baselines when already loaded (refreshed in the
// background when old), else nil after starting a load: a page that must
// answer fast (the VM page) computes its few normals live meanwhile.
func (s *Server) storedNow() *storedSet {
	if !s.normCache.peek("all") {
		go s.stored()
		return nil
	}
	st, _ := s.stored()
	return st
}

// norm is a stored storage-family normal; known reports whether the kind
// has stored baselines at all (if not, callers compute it live).
func (st *storedSet) norm(kind, system, id string) (v float64, ok, known bool) {
	if st == nil || !st.kinds[kind] {
		return 0, false, false
	}
	v, ok = st.obj[kind+"\x00"+system+"\x00"+id]
	return v, ok, true
}

// storedNormals is the stored baselines of the storage families (not VMs),
// keyed kind\x00system\x00id.
func (s *Server) storedNormals(context.Context) (map[string]float64, error) {
	st, err := s.stored()
	if err != nil {
		return nil, err
	}
	return st.obj, nil
}

// groupNormals are the PowerMax storage groups' normals keyed array/id:
// stored, else computed live (both only for groups old enough to have one).
func (s *Server) groupNormals(ctx context.Context) (map[string]float64, error) {
	stored, err := s.storedNormals(ctx)
	out := map[string]float64{}
	if err == nil {
		for k, v := range stored {
			if kind, rest, _ := strings.Cut(k, "\x00"); kind == "sg" {
				sys, id, _ := strings.Cut(rest, "\x00")
				out[sys+"/"+id] = v
			}
		}
	}
	if len(out) > 0 {
		return out, nil
	}
	return s.instant(ctx, baseFamilies[0].normalQuery(), func(l map[string]string) string { return l["array"] + "/" + l["id"] })
}

// RunwaySamples turns the capacity trend into series Grafana can alert on.
func RunwaySamples(ctx context.Context, vc *VMClient, now time.Time) ([]metrics.Sample, error) {
	s := &Server{Metrics: vc}
	resp := s.loadCapacity(ctx, "90d", 90, now)
	var out []metrics.Sample
	for _, p := range resp.Pools {
		if p.oldNote() != "" {
			continue // last known numbers raise no new full alert
		}
		l := []metrics.Label{metrics.L("platform", p.Platform), metrics.L("array", p.Array), metrics.L("pool", p.Name)}
		out = append(out, metrics.NewSample("sanset_capacity_growth_bytes_per_day", p.GrowthPerDay, now, l...))
		if p.Total > 0 {
			out = append(out, metrics.NewSample("sanset_capacity_used_ratio", p.Used/p.Total, now, l...))
		}
		if p.DaysLeft != nil {
			out = append(out, metrics.NewSample("sanset_capacity_days_left", *p.DaysLeft, now, l...))
		}
	}
	var err error
	if len(resp.Errors) > 0 {
		err = errors.New(strings.Join(resp.Errors, "; "))
	}
	return out, err
}

// OffNormal is one object whose latency is well above its normal now.
type OffNormal struct {
	Kind, Label, System, ID string
	NowMs, NormalMs, Ratio  float64
	// NoNormal: too little history for a normal (BaselineMinAge); slow by
	// the limit alone. NormalMs and Ratio are 0.
	NoNormal bool `json:",omitempty"`
	// Seasonal: judged against its normal for this hour of the week
	// (NormalMs is that normal, Score its anomaly score). Learning: not
	// enough history for one yet, judged by the 4-week median.
	Seasonal bool    `json:",omitempty"`
	Learning bool    `json:",omitempty"`
	Score    float64 `json:",omitempty"`
	BandMs   float64 `json:",omitempty"` // top of the normal band
}

// outsideMax: off-normal objects outside the open problems that /api/insights sends.
const outsideMax = 30

type insightsResp struct {
	SlowMs, SlowRatio float64
	OffNormal         []OffNormal // worst ratio first, at most 15 of each kind
	OffNormalTotal    int
	OffNormalByKind   map[string]int // how many of each kind, before the cut
	// Outside: off-normal objects that no open problem (root cause) covers,
	// worst first, at most outsideMax; OutsideTotal counts them all. Unset
	// when the root causes could not be read (Home then filters OffNormal).
	Outside      []OffNormal `json:",omitempty"`
	OutsideTotal *int        `json:",omitempty"`
	// ByOwner: every off-normal object counted per owner (the capacity
	// owner rule), most first, at most ownerOffMax; ByOwnerTotal counts owners.
	ByOwner      []OwnerOff `json:",omitempty"`
	ByOwnerTotal int        `json:",omitempty"`
	FillingUp    []Pool     // full within Days, soonest first
	Days         int
	BaselineFrom string // "stored" (collector) or "computed"
	Seasonal     int    // objects with an hour-of-week normal (0: none yet, all learning)
	AnomalyZ     float64
	LearnDays    float64
	Errors       []string
	At           time.Time

	offAll []OffNormal // every off-normal object (OffNormal keeps 15 per kind), for health scores
}

func (s *Server) insights(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	days := intParam(r, "days", 90, 3650)
	if days == 0 {
		days = 90
	}
	v, err := s.insCache.get("all", func() (*insightsResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		return s.loadInsights(ctx)
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	out := *v
	out.Days = days
	// Home's "Also slower than normal": what the open problems leave out,
	// from every off-normal object (OffNormal is only the worst of each kind).
	if s.Snaps != nil {
		if ref, err := s.Snaps.Acquire(); err == nil {
			off := v.offAll
			site, serr := siteParam(w, r, ref.Snap)
			if serr != nil {
				ref.Release()
				writeErr(w, http.StatusBadRequest, serr)
				return
			}
			if site != "" {
				off = offAtSite(&out, off, site, nameSitesOf(r, ref.Snap))
			}
			if e, err := s.estateFor(ref.Snap, false); err == nil {
				o, n := outsideCauses(off, e)
				out.Outside, out.OutsideTotal = o[:min(len(o), outsideMax)], &n
			}
			out.ByOwner, out.ByOwnerTotal = offByOwner(off, s.objOwner(ref.Snap))
			ref.Release()
		}
	}
	out.FillingUp = []Pool{}
	var poolNames map[string]string
	var poolSite string
	if s.Snaps != nil {
		if ref, err := s.Snaps.Acquire(); err == nil {
			if st, err := siteParam(nil, r, ref.Snap); err == nil && st != "" {
				poolSite, poolNames = st, nameSitesOf(r, ref.Snap)
			}
			ref.Release()
		}
	}
	for _, p := range v.FillingUp {
		if at := poolNames[p.Array]; poolSite != "" && at != "" && at != poolSite {
			continue
		}
		if p.DaysLeft != nil && *p.DaysLeft <= float64(days) {
			out.FillingUp = append(out.FillingUp, p)
		}
	}
	writeJSON(w, out)
}

func (s *Server) loadInsights(ctx context.Context) (*insightsResp, error) {
	out := &insightsResp{SlowMs: lim().SlowMs, SlowRatio: lim().SlowRatio, AnomalyZ: lim().AnomalyZ, LearnDays: lim().LearnDays, OffNormal: []OffNormal{}, FillingUp: []Pool{}, At: time.Now().UTC()}
	nows := make([]map[string]float64, len(baseFamilies))
	norms := make([]map[string]float64, len(baseFamilies))
	errs := make([]error, 2*len(baseFamilies))
	var capr *capacityResp
	loads := []func(){func() {
		c, err := s.capCache.getFresh("90d", func() (*capacityResp, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			return s.loadCapacity(ctx, "90d", 90, time.Now()), nil
		})
		if err == nil {
			capr = c
		}
	}}
	// Stored baselines first: one cheap read for every family.
	stored, serr := s.storedNormals(ctx)
	seas := s.seasonalStored()
	out.Seasonal = len(seas)
	out.BaselineFrom = "stored"
	if serr != nil || len(stored) == 0 {
		out.BaselineFrom = "computed"
	}
	for i, f := range baseFamilies {
		loads = append(loads, func() {
			nows[i], errs[2*i] = s.instant(ctx, f.nowQuery(), f.key)
		})
		if out.BaselineFrom == "stored" {
			norms[i] = map[string]float64{}
			for k, v := range stored {
				if kind, rest, _ := strings.Cut(k, "\x00"); kind == f.Kind {
					norms[i][rest] = v
				}
			}
			continue
		}
		loads = append(loads, func() {
			norms[i], errs[2*i+1] = s.instant(ctx, f.normalQuery(), f.key)
		})
	}
	parallel(loads...)
	var defs *defchange.Set
	if out.BaselineFrom == "computed" {
		defs = DefChanges(ctx, s.Metrics, time.Now())
	}
	for i, f := range baseFamilies {
		if err := errors.Join(errs[2*i], errs[2*i+1]); err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("%s: %v", f.Label, err))
			continue
		}
		for k, now := range nows[i] {
			sys, id, _ := strings.Cut(k, "\x00")
			// The seasonal normal when the object has one (anomaly.go).
			if n, ok := seas[normKey(f.Kind, sys, id)]; ok {
				score, off := anomalyScore(now, n.Mean, n.Std, lim())
				if !off {
					continue
				}
				out.OffNormal = append(out.OffNormal, OffNormal{Kind: f.Kind, Label: f.Label, System: sys, ID: id, NowMs: round2(now),
					NormalMs: round2(n.Mean), Ratio: math.Round(math.Min(normRatio(now, n.Mean), 999)*10) / 10,
					Seasonal: true, Score: score, BandMs: round2(bandHigh(n.Mean, n.Std, lim()))})
				continue
			}
			// Home's rule: over the limit and, when known, SlowRatio x normal.
			norm, ok := norms[i][k]
			if ok && out.BaselineFrom == "computed" { // stored ones are re-baselined by the collector
				var drop bool
				if norm, drop = defRebaseMedian(defs, f.Kind, sys, norm, time.Now()); drop {
					continue
				}
			}
			if !slowRule(now, norm, ok) {
				continue
			}
			o := OffNormal{Kind: f.Kind, Label: f.Label, System: sys, ID: id, NowMs: round2(now), NoNormal: !ok, Learning: true}
			if ok {
				o.NormalMs, o.Ratio = round2(norm), math.Round(math.Min(normRatio(now, norm), 999)*10)/10
			}
			out.OffNormal = append(out.OffNormal, o)
		}
	}
	sort.Slice(out.OffNormal, func(i, j int) bool {
		a, b := out.OffNormal[i], out.OffNormal[j]
		if a.Ratio != b.Ratio {
			return a.Ratio > b.Ratio
		}
		return a.NowMs > b.NowMs
	})
	// One busy pool can put hundreds of volumes off normal: keep the worst
	// of each kind so the other platforms still show.
	out.OffNormalTotal = len(out.OffNormal)
	out.offAll = append([]OffNormal(nil), out.OffNormal...)
	out.OffNormalByKind = map[string]int{}
	kept := out.OffNormal[:0]
	for _, o := range out.OffNormal {
		out.OffNormalByKind[o.Kind]++
		if out.OffNormalByKind[o.Kind] <= 15 {
			kept = append(kept, o)
		}
	}
	out.OffNormal = kept
	if capr != nil {
		for _, p := range capr.Pools {
			if p.DaysLeft != nil {
				p.History = nil
				out.FillingUp = append(out.FillingUp, p)
			}
		}
		out.Errors = append(out.Errors, capr.Errors...)
	} else {
		out.Errors = append(out.Errors, "capacity: not available")
	}
	if len(out.Errors) > len(baseFamilies) {
		return nil, errors.New(strings.Join(out.Errors, "; "))
	}
	return out, nil
}

// offAtSite narrows an insights answer to site: the off-normal objects whose
// system (array, cluster, vCenter) is at another site go, and the counts and
// the worst-of-each-kind list are worked out again from what is left. An
// object at no known site stays. It returns the site's objects, all of them.
func offAtSite(out *insightsResp, all []OffNormal, site string, names map[string]string) []OffNormal {
	keep := make([]OffNormal, 0, len(all))
	for _, o := range all {
		if at := names[o.System]; at == "" || at == site {
			keep = append(keep, o)
		}
	}
	out.OffNormalTotal = len(keep)
	out.OffNormalByKind = map[string]int{}
	out.OffNormal = []OffNormal{}
	for _, o := range keep {
		out.OffNormalByKind[o.Kind]++
		if out.OffNormalByKind[o.Kind] <= 15 {
			out.OffNormal = append(out.OffNormal, o)
		}
	}
	return keep
}
