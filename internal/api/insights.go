package api

// Insights: what stands out now, without anyone asking about one VM.
//
//   - Off normal: storage groups, PowerFlex volumes and NetApp volumes whose
//     write latency over the last 15 minutes is at least lim().SlowRatio times
//     their normal and over lim().SlowMs. "Normal" is the 4-week median, the same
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
}

// BaselineMetric holds the precomputed 4-week median write latency.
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
	return f.scale(fmt.Sprintf("max by (%s) (quantile_over_time(0.5, %s[28d]))", f.by(), f.Metric))
}

func (f baseFamily) nowQuery() string {
	return f.scale(fmt.Sprintf("max by (%s) (avg_over_time(%s[15m]))", f.by(), f.Metric))
}

// BaselineSamples computes every family's 4-week median write latency, for
// the collector to store (state series: re-emitted until the next run).
func BaselineSamples(ctx context.Context, vc *VMClient, now time.Time) ([]metrics.Sample, error) {
	var out []metrics.Sample
	var errs []error
	for _, f := range baseFamilies {
		ser, err := vc.QueryRange(ctx, f.normalQuery(), now, now, time.Minute)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f.Kind, err))
			continue
		}
		for _, x := range ser {
			n := len(x.Points)
			if n == 0 || math.IsNaN(x.Points[n-1][1]) {
				continue
			}
			sys, id, _ := strings.Cut(f.key(x.Labels), "\x00")
			out = append(out, metrics.NewSample(BaselineMetric, x.Points[n-1][1], now,
				metrics.L("kind", f.Kind), metrics.L("system", sys), metrics.L("id", id)))
		}
	}
	// VMs too (kind "vm", system = vCenter, id = vCenter/name, vmKey): on a bad day thousands of VMs are
	// over the slow limit and /api/estate needs each one's normal to tell
	// slow from always-high; live, that is one 28-day query per minute.
	ser, err := vc.QueryRange(ctx, vmNormalQuery, now, now, time.Minute)
	if err != nil {
		errs = append(errs, fmt.Errorf("vm: %w", err))
	}
	for _, x := range ser {
		n := len(x.Points)
		if n == 0 || math.IsNaN(x.Points[n-1][1]) || x.Labels["vm"] == "" {
			continue
		}
		// A series without vc (older data, unmapped vCenter) is stored as
		// "/name"; readers match it by name only where the name is unique.
		out = append(out, metrics.NewSample(BaselineMetric, x.Points[n-1][1], now,
			metrics.L("kind", "vm"), metrics.L("system", x.Labels["vc"]), metrics.L("id", vmKeyOf(x.Labels))))
	}
	return out, errors.Join(errs...)
}

// vmNormalQuery is every VM's 4-week median write latency.
const vmNormalQuery = "max by (vc, vm) (quantile_over_time(0.5, sanset_vm_write_latency_ms[28d]))"

// baselineVMKey is the VM key of a stored VM baseline. Baselines stored
// before VMs were keyed by vCenter have id = name: read as "/name".
func baselineVMKey(l map[string]string) string {
	if id := l["id"]; strings.Contains(id, "/") {
		return id
	}
	return vmKey("", l["id"])
}

// RunwaySamples turns the capacity trend into series Grafana can alert on.
func RunwaySamples(ctx context.Context, vc *VMClient, now time.Time) ([]metrics.Sample, error) {
	s := &Server{Metrics: vc}
	resp := s.loadCapacity(ctx, "90d", 90, now)
	var out []metrics.Sample
	for _, p := range resp.Pools {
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
}

type insightsResp struct {
	SlowMs, SlowRatio float64
	OffNormal         []OffNormal // worst ratio first, at most 15 of each kind
	OffNormalTotal    int
	OffNormalByKind   map[string]int // how many of each kind, before the cut
	FillingUp         []Pool         // full within Days, soonest first
	Days              int
	BaselineFrom      string // "stored" (collector) or "computed"
	Errors            []string
	At                time.Time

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
	out.FillingUp = []Pool{}
	for _, p := range v.FillingUp {
		if p.DaysLeft != nil && *p.DaysLeft <= float64(days) {
			out.FillingUp = append(out.FillingUp, p)
		}
	}
	writeJSON(w, out)
}

func (s *Server) loadInsights(ctx context.Context) (*insightsResp, error) {
	out := &insightsResp{SlowMs: lim().SlowMs, SlowRatio: lim().SlowRatio, OffNormal: []OffNormal{}, FillingUp: []Pool{}, At: time.Now().UTC()}
	nows := make([]map[string]float64, len(baseFamilies))
	norms := make([]map[string]float64, len(baseFamilies))
	errs := make([]error, 2*len(baseFamilies))
	var capr *capacityResp
	loads := []func(){func() {
		c, err := s.capCache.get("90d", func() (*capacityResp, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			return s.loadCapacity(ctx, "90d", 90, time.Now()), nil
		})
		if err == nil {
			capr = c
		}
	}}
	// Stored baselines first: one cheap read for every family.
	stored, serr := s.instant(ctx, `last_over_time(`+BaselineMetric+`[12h])`, func(l map[string]string) string {
		return l["kind"] + "\x00" + l["system"] + "\x00" + l["id"]
	})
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
	for i, f := range baseFamilies {
		if err := errors.Join(errs[2*i], errs[2*i+1]); err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("%s: %v", f.Label, err))
			continue
		}
		for k, now := range nows[i] {
			norm, ok := norms[i][k]
			if !ok || now < lim().SlowMs || now < lim().SlowRatio*norm {
				continue
			}
			sys, id, _ := strings.Cut(k, "\x00")
			ratio := math.Inf(1)
			if norm > 0 {
				ratio = now / norm
			}
			out.OffNormal = append(out.OffNormal, OffNormal{Kind: f.Kind, Label: f.Label, System: sys, ID: id,
				NowMs: round2(now), NormalMs: round2(norm), Ratio: math.Round(math.Min(ratio, 999)*10) / 10})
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
