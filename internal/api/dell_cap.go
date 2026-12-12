package api

// Capacity in Dell terms (docs/capacity.md, "In Dell terms"): per PowerMax SRP
// usable, used, subscribed, allocated, overcommit, data reduction ratio,
// effective used and snapshot space; per PowerFlex pool usable, used, raw,
// provisioned (thin and thick) and overcommit. All from series the
// collectors already write (SRP answer, pool statistics, inventory sums):
// no new source call. A number not read is null, never 0.

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"sort"
	"time"

	"github.com/peleg2312/sanset/internal/sources/unisphere"
)

// PowerFlex pools get their provisioned size from the inventory sums the
// collector now writes (sources/powerflex/mdm.go); the Capacity page's
// Subscribed column reads it. Set here so capacity.go keeps its lines.
func init() {
	for i := range capacitySources {
		if capacitySources[i].Platform == "powerflex" && capacitySources[i].Subscribed == "" {
			capacitySources[i].Subscribed = "sanset_powerflex_pool_subscribed_bytes"
		}
	}
}

// MarshalJSON writes Subscribed as null when it was not read (0 means "not
// read" in Pool; a platform without the number showed "Subscribed 0").
func (p Pool) MarshalJSON() ([]byte, error) {
	type plain Pool
	var sub *float64
	if p.Subscribed > 0 {
		v := p.Subscribed
		sub = &v
	}
	return json.Marshal(struct {
		plain
		Subscribed *float64
	}{plain(p), sub})
}

// DellPool is one SRP or PowerFlex pool in Dell's words. Bytes; nil = not read.
type DellPool struct {
	Platform, Array, Pool string
	Usable, Used, Free    *float64
	Raw                   *float64 `json:",omitempty"` // PowerFlex: both copies, spare included
	Subscribed            *float64
	Allocated             *float64 // PowerMax: written by hosts (subscribed allocated)
	Thin, Thick           *float64 `json:",omitempty"` // PowerFlex provisioned by volume type
	OvercommitPct         *float64 // subscribed / usable
	DRR                   *float64 // data reduction ratio x:1
	Efficiency            *float64 // overall efficiency x:1
	EffUsedPct            *float64 // effective used capacity percent (Unisphere)
	SnapUsed, SnapTotal   *float64
}

type dellCapResp struct {
	Pools  []DellPool
	Totals []DellPool // one row per array or system (sums; DRR weighted by used)
	Errors []string   `json:",omitempty"`
}

// dellCapMetrics: field -> metric, per platform.
var dellCapMetrics = map[string][][2]string{
	"powermax": {
		{"usable", "sanset_powermax_srp_capacity_bytes"}, {"used", "sanset_powermax_srp_used_bytes"}, {"sub", "sanset_powermax_srp_subscribed_bytes"},
		{"alloc", unisphere.SRPAllocMetric}, {"drr", unisphere.SRPDRRMetric}, {"eff", unisphere.SRPOverallMetric}, {"effpct", unisphere.SRPEffUsedMetric},
		{"snap", unisphere.SRPSnapUsedMetric}, {"snaptot", unisphere.SRPSnapTotalMetric},
	},
	"powerflex": {
		{"usable", "sanset_powerflex_pool_capacity_bytes"}, {"used", "sanset_powerflex_pool_used_bytes"}, {"raw", "sanset_powerflex_pool_raw_capacity_bytes"},
		{"sub", "sanset_powerflex_pool_subscribed_bytes"}, {"thin", "sanset_powerflex_pool_thin_provisioned_bytes"}, {"thick", "sanset_powerflex_pool_thick_provisioned_bytes"},
	},
}

func (s *Server) loadDellCap(array string) (*dellCapResp, error) {
	if s.Metrics == nil {
		return nil, errNoMetrics
	}
	return s.dell.cap.get(array, func() (*dellCapResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		now := time.Now()
		out := &dellCapResp{Pools: []DellPool{}, Totals: []DellPool{}}
		for _, plat := range []string{"powermax", "powerflex"} {
			by := [2]string{"array", "srp"}
			if plat == "powerflex" {
				by = [2]string{"system", "pool"}
			}
			sel := ""
			if array != "" {
				sel = "{" + by[0] + "=" + promQ(array) + "}"
			}
			vals := map[[2]string]map[string]float64{}
			var order [][2]string
			for _, fm := range dellCapMetrics[plat] {
				ser, err := s.Metrics.QueryRange(ctx, "max by ("+by[0]+", "+by[1]+") (last_over_time("+fm[1]+sel+"[3h]))", now, now, time.Minute)
				if err != nil {
					out.Errors = append(out.Errors, plat+" "+fm[0]+": "+shortErr(err))
					continue
				}
				for _, x := range ser {
					n := len(x.Points)
					if n == 0 || math.IsNaN(x.Points[n-1][1]) {
						continue
					}
					k := [2]string{x.Labels[by[0]], x.Labels[by[1]]}
					if vals[k] == nil {
						vals[k] = map[string]float64{}
						order = append(order, k)
					}
					vals[k][fm[0]] = x.Points[n-1][1]
				}
			}
			sort.Slice(order, func(i, j int) bool { return order[i][0]+"\x00"+order[i][1] < order[j][0]+"\x00"+order[j][1] })
			per := map[string][]DellPool{}
			var arrays []string
			for _, k := range order {
				v := vals[k]
				_, u1 := v["usable"]
				_, u2 := v["used"]
				if !u1 && !u2 {
					continue // a pool with no capacity at all is not one
				}
				p := dellPoolOf(plat, k[0], k[1], v)
				out.Pools = append(out.Pools, p)
				if per[k[0]] == nil {
					arrays = append(arrays, k[0])
				}
				per[k[0]] = append(per[k[0]], p)
			}
			for _, a := range arrays {
				out.Totals = append(out.Totals, dellTotal(plat, a, per[a]))
			}
		}
		return out, nil
	})
}

func dellPoolOf(plat, array, pool string, v map[string]float64) DellPool {
	get := func(k string) *float64 {
		if x, ok := v[k]; ok {
			return &x
		}
		return nil
	}
	p := DellPool{Platform: plat, Array: array, Pool: pool, Usable: get("usable"), Used: get("used"), Raw: get("raw"), Subscribed: get("sub"),
		Allocated: get("alloc"), Thin: get("thin"), Thick: get("thick"), DRR: get("drr"), Efficiency: get("eff"), EffUsedPct: get("effpct"),
		SnapUsed: get("snap"), SnapTotal: get("snaptot")}
	if plat == "powermax" && p.Subscribed != nil && *p.Subscribed == 0 {
		p.Subscribed = nil // Unisphere's 0 on an SRP with data is a missing value
	}
	finishDell(&p)
	return p
}

// finishDell derives free and overcommit.
func finishDell(p *DellPool) {
	if p.Usable != nil && p.Used != nil {
		f := math.Max(*p.Usable-*p.Used, 0)
		p.Free = &f
	}
	if p.Usable != nil && *p.Usable > 0 && p.Subscribed != nil {
		o := 100 * *p.Subscribed / *p.Usable
		p.OvercommitPct = &o
	}
}

// dellTotal sums an array's pools. DRR and efficiency are weighted by used
// space; a total is nil when no pool has the number.
func dellTotal(plat, array string, pools []DellPool) DellPool {
	t := DellPool{Platform: plat, Array: array}
	sum := func(dst **float64, v *float64) {
		if v == nil {
			return
		}
		if *dst == nil {
			z := 0.0
			*dst = &z
		}
		**dst += *v
	}
	var drrW, drrS, effW, effS float64
	for _, p := range pools {
		sum(&t.Usable, p.Usable)
		sum(&t.Used, p.Used)
		sum(&t.Raw, p.Raw)
		sum(&t.Subscribed, p.Subscribed)
		sum(&t.Allocated, p.Allocated)
		sum(&t.Thin, p.Thin)
		sum(&t.Thick, p.Thick)
		sum(&t.SnapUsed, p.SnapUsed)
		sum(&t.SnapTotal, p.SnapTotal)
		w := 1.0
		if p.Used != nil && *p.Used > 0 {
			w = *p.Used
		}
		if p.DRR != nil {
			drrW, drrS = drrW+w, drrS+w**p.DRR
		}
		if p.Efficiency != nil {
			effW, effS = effW+w, effS+w**p.Efficiency
		}
	}
	if drrW > 0 {
		v := drrS / drrW
		t.DRR = &v
	}
	if effW > 0 {
		v := effS / effW
		t.Efficiency = &v
	}
	finishDell(&t)
	return t
}

// dellCapAPI answers GET /api/dell/capacity?array=.
func (s *Server) dellCapAPI(w http.ResponseWriter, r *http.Request) {
	out, err := s.loadDellCap(r.URL.Query().Get("array"))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, out)
}

// maxForecastDays: a pool that would take longer than this to fill is not
// growing in any sense that matters (a nearly flat trend gave "Full in
// 36,502,036,084,578 days").
const maxForecastDays = 3650

// capDays drops dates past maxForecastDays: DaysLeft nil reads "not growing",
// DaysHigh nil "may never fill".
func capDays(p *Pool) {
	for _, d := range []**float64{&p.DaysLeft, &p.DaysLow, &p.DaysHigh} {
		if *d != nil && (**d > maxForecastDays || math.IsNaN(**d) || math.IsInf(**d, 0)) {
			*d = nil
		}
	}
}
