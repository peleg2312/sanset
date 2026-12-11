package api

// Capacity surge (docs/capacity-surge.md): a pool, SRP, aggregate or
// PowerFlex pool that grew far more in the last 3 hours than it usually
// does, and who grew it ("+9 TB in 3 h, 80% from 4 PVCs in ns etl").
//
//   - The collector checks every pool hourly (SurgeSamples: one small range
//     read per platform) and writes sanset_capacity_growth_3h_bytes and
//     sanset_capacity_surge (0/1) for Grafana.
//   - /api/capacity/surges (Capacity page, brief, MCP) runs the same check,
//     cached, and attributes each surge: storage groups (PowerMax allocated
//     GB) or FlexVols (Harvest volume_size_used) that grew, and the
//     OpenShift claims on them. PowerFlex has no per-volume used number: its
//     surges come without attribution.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/defchange"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/topology"
)

const (
	surgeWindow = 3 * time.Hour
	surgeUsual  = 7 * 24 * time.Hour // usual growth: the week before the window
	surgeTimes  = 4                  // a surge is at least 4x the usual 3-hour growth
)

// Surge is one pool that grew suddenly.
type Surge struct {
	Platform, Array, Pool string
	Grew                  float64 // bytes in the last 3 hours
	Usual                 float64 // usual 3-hour growth (the week before)
	Used, Total           float64
	Top                   []SurgeBy // who grew, most first
	Share                 float64   // of Grew, what Top covers (0..1)
	Text                  string    // one line for people
}

// SurgeBy is one storage group or volume that grew inside a surging pool.
type SurgeBy struct {
	Kind       string // sg | volume
	Name       string
	Grew       float64
	Claims     []string `json:",omitempty"` // OpenShift claims (namespace/name) on it
	Namespaces []string `json:",omitempty"`
}

// poolGrowth is one pool's last 3 hours against its usual growth.
type poolGrowth struct {
	src               poolSource
	array, pool       string
	grew, usual, used float64
	total             float64
	surge             bool
	points            int
}

func isSurge(g poolGrowth, t *config.Thresholds) bool {
	if g.grew <= 0 || g.grew < surgeTimes*math.Max(g.usual, 0) {
		return false
	}
	return g.grew >= t.SurgeTB*(1<<40) || g.total > 0 && 100*g.grew/g.total >= t.SurgePct
}

// poolGrowths reads every pool's used bytes every 3 hours over the last
// week (one range read per platform, ~57 points a pool) and its size.
func poolGrowths(ctx context.Context, vc *VMClient, now time.Time, t *config.Thresholds) ([]poolGrowth, error) {
	end := now.Truncate(time.Minute)
	var out []poolGrowth
	var errs []error
	defs := DefChanges(ctx, vc, now) // definition changes at upgrades (defchange.go)
	for _, src := range capacitySources {
		by := src.By[0] + ", " + src.By[1]
		key := func(l map[string]string) string { return l[src.By[0]] + "\x00" + l[src.By[1]] }
		used, err := vc.QueryRange(ctx, fmt.Sprintf("max by (%s) (last_over_time(%s[30m]))", by, src.Used), end.Add(-surgeUsual-surgeWindow), end, surgeWindow)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", src.Platform, err))
			continue
		}
		total := map[string]float64{}
		if ts, err := vc.QueryRange(ctx, fmt.Sprintf("max by (%s) (last_over_time(%s[1h]))", by, src.Total), end, end, time.Minute); err == nil {
			for _, x := range ts {
				if v, ok := lastPoint(x); ok {
					total[key(x.Labels)] = v
				}
			}
		}
		for _, x := range used {
			pts := x.Points
			n := len(pts)
			// The newest point must be now and the one before it 3 h ago.
			if n < 2 || int64(pts[n-1][0]) != end.Unix() || int64(pts[n-2][0]) != end.Add(-surgeWindow).Unix() {
				continue
			}
			g := poolGrowth{src: src, array: x.Labels[src.By[0]], pool: x.Labels[src.By[1]], used: pts[n-1][1], total: total[key(x.Labels)], points: n}
			g.grew = pts[n-1][1] - pts[n-2][1]
			if n >= 4 {
				g.usual = (pts[n-2][1] - pts[0][1]) / float64(n-2)
			}
			g.surge = isSurge(g, t)
			// A used-space step from a new definition at an upgrade is not growth.
			if g.surge && defs.First(src.Platform, g.array, defchange.FamCapacity, end.Add(-surgeWindow-time.Hour), end) != nil {
				g.surge = false
			}
			out = append(out, g)
		}
	}
	return out, errors.Join(errs...)
}

// SurgeSamples is the hourly surge check, for the collector to store.
func SurgeSamples(ctx context.Context, vc *VMClient, now time.Time, t *config.Thresholds) ([]metrics.Sample, error) {
	gs, err := poolGrowths(ctx, vc, now, t)
	var out []metrics.Sample
	for _, g := range gs {
		l := []metrics.Label{metrics.L("platform", g.src.Platform), metrics.L("array", g.array), metrics.L("pool", g.pool)}
		out = append(out, metrics.NewSample("sanset_capacity_growth_3h_bytes", g.grew, now, l...),
			metrics.NewSample("sanset_capacity_surge", b2f(g.surge), now, l...))
	}
	return out, err
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

type surgesResp struct {
	Surges            []Surge
	Pools             int // pools checked
	SurgeTB, SurgePct float64
	Errors            []string
	At                time.Time
}

const surgeTTL = 10 * time.Minute

func (s *Server) surges(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errMetricsOff)
		return
	}
	v, err := s.loadSurges()
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, v)
}

func (s *Server) loadSurges() (*surgesResp, error) {
	return s.surgeCache.getTTL("all", surgeTTL, func() (*surgesResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		now := time.Now()
		gs, err := poolGrowths(ctx, s.Metrics, now, lim())
		out := &surgesResp{Surges: []Surge{}, Pools: len(gs), SurgeTB: lim().SurgeTB, SurgePct: lim().SurgePct, At: now.UTC()}
		if err != nil {
			if len(gs) == 0 {
				return nil, err
			}
			out.Errors = append(out.Errors, err.Error())
		}
		var hot []poolGrowth
		for _, g := range gs {
			if g.surge {
				hot = append(hot, g)
			}
		}
		if len(hot) == 0 {
			return out, nil
		}
		var pvs []topology.PVLink
		if s.Snaps != nil {
			if ref, err := s.Snaps.Acquire(); err == nil {
				pvs, _ = ref.Snap.PVLinks(ctx)
				ref.Release()
			}
		}
		by, berr := s.growers(ctx, now, hot)
		if berr != nil {
			out.Errors = append(out.Errors, "who grew: "+berr.Error())
		}
		for _, g := range hot {
			out.Surges = append(out.Surges, attribute(g, by[g.src.Platform+"\x00"+g.array+"\x00"+g.pool], pvs))
		}
		sort.Slice(out.Surges, func(i, j int) bool { return out.Surges[i].Grew > out.Surges[j].Grew })
		return out, nil
	})
}

// growers reads what grew in the last 3 hours inside the surging pools:
// PowerMax storage groups on the array (Unisphere has no SRP per group:
// with one SRP per array, the usual case, it is the same) and ONTAP FlexVols
// on the aggregate. Keyed platform\x00array\x00pool.
func (s *Server) growers(ctx context.Context, now time.Time, hot []poolGrowth) (map[string][]SurgeBy, error) {
	end := now.Truncate(time.Minute)
	out := map[string][]SurgeBy{}
	want := map[string]bool{}
	for _, g := range hot {
		want[g.src.Platform] = true
	}
	delta := func(q string, scale float64, each func(l map[string]string, grew float64)) error {
		ser, err := s.Metrics.QueryRange(ctx, q, end.Add(-surgeWindow), end, surgeWindow)
		if err != nil {
			return err
		}
		for _, x := range ser {
			if n := len(x.Points); n == 2 && x.Points[1][1] > x.Points[0][1] {
				each(x.Labels, (x.Points[1][1]-x.Points[0][1])*scale)
			}
		}
		return nil
	}
	var errs []error
	if want["powermax"] {
		pools := map[string][]string{} // array -> surging SRPs
		for _, g := range hot {
			if g.src.Platform == "powermax" {
				pools[g.array] = append(pools[g.array], g.pool)
			}
		}
		errs = append(errs, delta("max by (array, id) (last_over_time("+allocMetric+"[30m]))", 1<<30, func(l map[string]string, grew float64) {
			for _, p := range pools[l["array"]] {
				k := "powermax\x00" + l["array"] + "\x00" + p
				out[k] = append(out[k], SurgeBy{Kind: "sg", Name: l["id"], Grew: grew})
			}
		}))
	}
	if want["ontap"] {
		errs = append(errs, delta("max by (cluster, svm, volume, aggr) (last_over_time(volume_size_used[30m]))", 1, func(l map[string]string, grew float64) {
			k := "ontap\x00" + l["cluster"] + "\x00" + l["aggr"]
			out[k] = append(out[k], SurgeBy{Kind: "volume", Name: l["svm"] + "/" + l["volume"], Grew: grew})
		}))
	}
	return out, errors.Join(errs...)
}

// attribute picks the objects that grew most, until they cover 80% of the
// surge (at most 5), adds the OpenShift claims on them and writes the line.
func attribute(g poolGrowth, by []SurgeBy, pvs []topology.PVLink) Surge {
	out := Surge{Platform: g.src.Platform, Array: g.array, Pool: g.pool, Grew: g.grew, Usual: math.Max(g.usual, 0), Used: g.used, Total: g.total, Top: []SurgeBy{}}
	slices.SortFunc(by, func(a, b SurgeBy) int { return cmp.Compare(b.Grew, a.Grew) })
	var sum float64
	for _, b := range by {
		if len(out.Top) >= 5 || sum >= 0.8*g.grew {
			break
		}
		b.Claims, b.Namespaces = claimsOn(g, b, pvs)
		out.Top = append(out.Top, b)
		sum += b.Grew
	}
	if g.grew > 0 {
		out.Share = math.Min(1, sum/g.grew)
	}
	out.Text = surgeText(out)
	return out
}

// claimsOn are the OpenShift claims held by a storage group or FlexVol.
func claimsOn(g poolGrowth, b SurgeBy, pvs []topology.PVLink) (claims, nss []string) {
	ns := map[string]bool{}
	for _, p := range pvs {
		hit := false
		switch b.Kind {
		case "sg":
			hit = slices.Contains(p.Groups, g.array+"/"+b.Name)
		case "volume":
			_, vol, _ := strings.Cut(b.Name, "/")
			hit = p.ONTAPVolume != "" && p.ONTAPVolume == vol
		}
		if hit {
			claims = append(claims, p.Claim)
			if p.Namespace != "" {
				ns[p.Namespace] = true
			}
		}
	}
	sort.Strings(claims)
	for n := range ns {
		nss = append(nss, n)
	}
	sort.Strings(nss)
	return claims, nss
}

// surgeText: "+9.1 TB in 3 h (usually 0.2 TB); 80% from 4 PVCs in ns etl".
func surgeText(s Surge) string {
	head := fmt.Sprintf("+%s in 3 h (usually %s)", tib(s.Grew), tib(s.Usual))
	if len(s.Top) == 0 {
		if s.Platform == "powerflex" {
			return head + "; PowerFlex reports no used space per volume"
		}
		return head
	}
	pct := int(math.Round(100 * s.Share))
	var claims int
	ns := map[string]bool{}
	allPV := true
	for _, b := range s.Top {
		claims += len(b.Claims)
		for _, n := range b.Namespaces {
			ns[n] = true
		}
		if len(b.Claims) == 0 {
			allPV = false
		}
	}
	if allPV && len(ns) == 1 {
		for n := range ns {
			return fmt.Sprintf("%s; %d%% from %d PVC%s in ns %s", head, pct, claims, plural(claims), n)
		}
	}
	names := make([]string, 0, len(s.Top))
	for _, b := range s.Top {
		x := fmt.Sprintf("%s +%s", b.Name, tib(b.Grew))
		if n := len(b.Namespaces); n > 0 {
			ns := strings.Join(b.Namespaces[:min(2, n)], ", ")
			if n > 2 {
				ns += fmt.Sprintf(" and %d more", n-2)
			}
			x += fmt.Sprintf(" (%d PVC%s in ns %s)", len(b.Claims), plural(len(b.Claims)), ns)
		}
		names = append(names, x)
	}
	return fmt.Sprintf("%s; %d%% from %s", head, pct, strings.Join(names, ", "))
}
