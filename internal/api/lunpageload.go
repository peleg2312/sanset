package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// The LUN page's Load block (docs/per-lun.md): read and write IOPS and throughput of
// the LUN itself (NetApp LUN, PowerFlex volume, PowerMax device when the per-device pull
// is on), else of its PowerMax storage group (Scope "group"), each against its 4-week
// normal, plus the 24 h or chosen-range lines. Latency comes from /api/lunstats.
//
//	NetApp ONTAP   Harvest lun_read_ops, lun_write_ops (lun_total_ops where newer), lun_read_data, lun_write_data (bytes/s)
//	PowerFlex      sanset_powerflex_volume_{read,write}_iops and _bytes_per_second
//	PowerMax SG    sanset_powermax_storage_group_host_{reads,writes,mbs}: reads and writes, MB/s total
//	PowerMax dev   sanset_powermax_device_io_rate and _host_mbs: totals only, no read and write split

// LunLoad is one LUN's load now and normal. A field the source does not report is nil, never 0.
type LunLoad struct {
	Source, Scope, Object     string // "Harvest", "lun" or "group", the object's name
	IOPS, ReadIOPS, WriteIOPS *Measure
	Bps, ReadBps, WriteBps    *Measure // bytes per second
	Series                    map[string][]Series
	Range, Step               string
	// The highest sample next to each average (loadmax.go): Max the last 15
	// minutes' (by quantity: "iops", "read_bps"...), RangeMax the chosen
	// range's; series "<quantity>_max" is the highest sample in each step.
	// MaxKind "array": Harvest's own samples, finer than the 5-minute line;
	// "array5": 5-minute samples (PowerMax, PowerFlex, or Harvest polling
	// every 5 minutes), the same as the average at a 5-minute step.
	Max, RangeMax map[string]float64 `json:",omitempty"`
	MaxKind       string             `json:",omitempty"`
}

// loadQty is one quantity's PromQL, given how a metric name is wrapped (the selector goes inside).
type loadQty func(w func(metric string) string) string

func qOne(name string) loadQty { return func(w func(string) string) string { return w(name) } }
func qSum(a, b string) loadQty {
	return func(w func(string) string) string { return "(" + w(a) + " + " + w(b) + ")" }
}
func qScale(q loadQty, f float64) loadQty {
	if f == 1 {
		return q
	}
	return func(w func(string) string) string {
		return "(" + q(w) + " * " + strconv.FormatFloat(f, 'f', -1, 64) + ")"
	}
}

// loadSpec is what one LUN's load is read from.
type loadSpec struct {
	Source, Scope, Object string
	sel                   string
	iops, rIOPS, wIOPS    loadQty
	bps, rBps, wBps       loadQty
	// bpsScale turns the source's throughput unit into bytes per second (Unisphere: MB/s);
	// applied in Go, not in the query, so every metrics store (and the demo's fake one,
	// which reads no arithmetic) gives the same number.
	bpsScale float64
}

// loadSpecOf picks the object: the LUN's own numbers, else (PowerMax) its storage group's. hasDev says
// the PowerMax device has numbers of its own.
func loadSpecOf(d *topology.LUNDetail, hasDev bool) (loadSpec, bool) {
	q := strconv.Quote
	switch {
	case d.PowerMax != nil && hasDev && d.PowerMax.Device != "":
		return loadSpec{Source: "Unisphere", Scope: "lun", Object: d.PowerMax.Device,
			sel:  fmt.Sprintf("{array=%s,device=%s}", q(d.PowerMax.Array), q(d.PowerMax.Device)),
			iops: qOne("sanset_powermax_device_io_rate"), bps: qOne("sanset_powermax_device_host_mbs"), bpsScale: 1 << 20}, true
	case d.PowerMax != nil && len(d.PowerMax.StorageGroups) > 0:
		g := d.PowerMax.StorageGroups[0]
		return loadSpec{Source: "Unisphere", Scope: "group", Object: g,
			sel:  fmt.Sprintf("{array=%s,id=%s}", q(d.PowerMax.Array), q(g)),
			iops: qOne("sanset_powermax_storage_group_host_ios"), rIOPS: qOne("sanset_powermax_storage_group_host_reads"), wIOPS: qOne("sanset_powermax_storage_group_host_writes"),
			bps: qOne("sanset_powermax_storage_group_host_mbs"), bpsScale: 1 << 20}, true
	case d.PowerFlex != nil:
		return loadSpec{Source: "PowerFlex", Scope: "lun", Object: d.PowerFlex.Name,
			sel:   fmt.Sprintf("{system=%s,volume=%s}", q(d.PowerFlex.System), q(d.PowerFlex.Name)),
			// Totals are read + write, added in Go (sumParts).
			rIOPS: qOne("sanset_powerflex_volume_read_iops"), wIOPS: qOne("sanset_powerflex_volume_write_iops"),
			rBps: qOne("sanset_powerflex_volume_read_bytes_per_second"), wBps: qOne("sanset_powerflex_volume_write_bytes_per_second")}, true
	case d.NetApp != nil && d.NetApp.LUN != "":
		n := d.NetApp
		return loadSpec{Source: "Harvest", Scope: "lun", Object: n.LUN,
			sel:  naLUNSel([]string{n.Cluster}, []string{n.Volume}, []string{n.LUN}),
			iops: func(w func(string) string) string { return naOps(w) }, rIOPS: qOne("lun_read_ops"), wIOPS: qOne("lun_write_ops"),
			rBps: qOne("lun_read_data"), wBps: qOne("lun_write_data")}, true // total MB/s = read + write, in Go
	}
	return loadSpec{}, false
}

// lunLoad serves GET /api/luns/{naa}/load?range=6h.
func (s *Server) lunPageLoad(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errMetricsOff)
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	d, err := ref.Snap.LUN(r.Context(), r.PathValue("naa"))
	ref.Release()
	if err != nil {
		writeErr(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	rng := rangeParam(r.URL.Query().Get("range"))
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	out, err := s.loadLUNPageLoad(ctx, d, rng)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, out)
}

func (s *Server) loadLUNPageLoad(ctx context.Context, d *topology.LUNDetail, rng time.Duration) (*LunLoad, error) {
	hasDev := false
	if dev, ok := deviceOwnObj(d); ok {
		end := time.Now()
		if ser, err := s.Metrics.QueryRange(ctx, "count(last_over_time("+strings.TrimPrefix(strings.TrimSuffix(dev.write, ")"), "max(")+"[30m]))", end, end, time.Minute); err == nil && len(ser) > 0 {
			hasDev = true
		}
	}
	sp, ok := loadSpecOf(d, hasDev)
	out := &LunLoad{Series: map[string][]Series{}, Range: rng.String()}
	if !ok {
		return out, nil
	}
	out.Source, out.Scope, out.Object = sp.Source, sp.Scope, sp.Object
	step := max(rng/300, 5*time.Minute).Truncate(time.Minute)
	out.Step = step.String()
	end := time.Now()
	type qty struct {
		name string
		q    loadQty
		dst  **Measure
	}
	var iops, rio, wio, bps, rb, wb *Measure
	qtys := []qty{{"iops", sp.iops, &iops}, {"read_iops", sp.rIOPS, &rio}, {"write_iops", sp.wIOPS, &wio}, {"bps", sp.bps, &bps}, {"read_bps", sp.rBps, &rb}, {"write_bps", sp.wBps, &wb}}
	one := func(q string) *float64 {
		m, err := s.instant(ctx, q, func(map[string]string) string { return "" })
		if err != nil {
			return nil
		}
		return ptr(m, "")
	}
	var loads []func()
	var errs [6]error
	series := make([][]Series, len(qtys))
	maxSer := make([][]Series, len(qtys))
	nowMax := make([]*float64, len(qtys))
	for i, x := range qtys {
		if x.q == nil {
			continue
		}
		now := "max(" + x.q(func(m string) string { return "avg_over_time(" + m + sp.sel + "[15m])" }) + ")"
		med := "max(" + x.q(func(m string) string { return "quantile_over_time(0.5, " + m + sp.sel + "[28d])" }) + ")"
		line := "max(" + x.q(func(m string) string { return "avg_over_time(" + m + sp.sel + "[" + step.String() + "])" }) + ")"
		m := &Measure{}
		*x.dst = m
		loads = append(loads,
			func() { m.Now = one(now) },
			func() { m.Normal = one(norm28(med)) },
			func() { series[i], errs[i] = s.Metrics.QueryRange(ctx, line, end.Add(-rng), end, step) },
			// The highest sample: a failed read only leaves the max out.
			func() { nowMax[i] = one(maxOf(now)) },
			func() { maxSer[i], _ = s.Metrics.QueryRange(ctx, maxOf(line), end.Add(-rng), end, step) })
	}
	parallel(loads...)
	out.MaxKind = maxArray5
	if sp.Source == "Harvest" {
		out.MaxKind = maxArray
	}
	fine := false // a max point above its average: samples finer than the step
	for i, x := range qtys {
		if nowMax[i] != nil {
			if out.Max == nil {
				out.Max = map[string]float64{}
			}
			out.Max[x.name] = *nowMax[i]
		}
		if len(maxSer[i]) == 0 || len(maxSer[i][0].Points) == 0 {
			continue
		}
		if out.RangeMax == nil {
			out.RangeMax = map[string]float64{}
		}
		hi := math.Inf(-1)
		for _, p := range maxSer[i][0].Points {
			hi = math.Max(hi, p[1])
		}
		out.RangeMax[x.name] = hi
		out.Series[x.name+"_max"] = maxSer[i]
		if len(series[i]) > 0 && above(maxSer[i][0].Points, series[i][0].Points) {
			fine = true
		}
	}
	if out.MaxKind == maxArray && !fine && step == 5*time.Minute && out.RangeMax != nil {
		out.MaxKind = maxArray5 // Harvest polls every 5 minutes here: say what the max really is
	}
	// Units and totals in Go (see loadSpec.bpsScale): a total the spec has no query for is read + write.
	if sp.bpsScale != 0 && sp.bpsScale != 1 {
		for i, x := range qtys {
			if x.q == nil || !strings.HasSuffix(x.name, "bps") {
				continue
			}
			scaleMeasure(*x.dst, sp.bpsScale)
			series[i] = scaleSeriesPts(series[i], sp.bpsScale)
			maxSer[i] = scaleSeriesPts(maxSer[i], sp.bpsScale)
			if out.Max != nil {
				if v, ok := out.Max[x.name]; ok {
					out.Max[x.name] = v * sp.bpsScale
				}
			}
			if v, ok := out.RangeMax[x.name]; ok {
				out.RangeMax[x.name] = v * sp.bpsScale
				out.Series[x.name+"_max"] = maxSer[i]
			}
		}
	}
	if sp.iops == nil && (rio != nil || wio != nil) {
		iops = sumMeasure(rio, wio)
		if l := addSeriesPts(series[1], series[2]); l != nil {
			out.Series["iops"] = l
		}
	}
	if sp.bps == nil && (rb != nil || wb != nil) {
		bps = sumMeasure(rb, wb)
		if l := addSeriesPts(series[4], series[5]); l != nil {
			out.Series["bps"] = l
		}
	}
	keep := func(m *Measure) *Measure {
		if m == nil || (m.Now == nil && m.Normal == nil) {
			return nil
		}
		return m
	}
	out.IOPS, out.ReadIOPS, out.WriteIOPS = keep(iops), keep(rio), keep(wio)
	out.Bps, out.ReadBps, out.WriteBps = keep(bps), keep(rb), keep(wb)
	failed := 0
	for i, x := range qtys {
		if x.q == nil {
			continue
		}
		if errs[i] != nil {
			failed++
			continue
		}
		if len(series[i]) > 0 {
			out.Series[x.name] = series[i]
		}
	}
	if failed == len(qtys)-countNil(qtys[0].q, qtys[1].q, qtys[2].q, qtys[3].q, qtys[4].q, qtys[5].q) && failed > 0 {
		return nil, errors.New("metrics store did not answer")
	}
	return out, nil
}

// above says some max point is clearly above the average at the same time.
func above(max, avg [][2]float64) bool {
	a := make(map[float64]float64, len(avg))
	for _, p := range avg {
		a[p[0]] = p[1]
	}
	for _, p := range max {
		if v, ok := a[p[0]]; ok && p[1] > v*1.001+1e-9 {
			return true
		}
	}
	return false
}

func countNil(qs ...loadQty) int {
	n := 0
	for _, q := range qs {
		if q == nil {
			n++
		}
	}
	return n
}

// scaleMeasure multiplies a measure's numbers in place.
func scaleMeasure(m *Measure, f float64) {
	if m == nil {
		return
	}
	m.Now, m.Normal = scaled(m.Now, f), scaled(m.Normal, f)
}

// sumMeasure adds two measures (read + write); nil parts count as unknown, not 0.
func sumMeasure(a, b *Measure) *Measure {
	if a == nil {
		a = &Measure{}
	}
	if b == nil {
		b = &Measure{}
	}
	return &Measure{Now: sumPtr(a.Now, b.Now), Normal: sumPtr(a.Normal, b.Normal)}
}

// scaleSeriesPts multiplies every point of the series.
func scaleSeriesPts(ser []Series, f float64) []Series {
	out := make([]Series, len(ser))
	for i, x := range ser {
		pts := make([][2]float64, len(x.Points))
		for j, p := range x.Points {
			pts[j] = [2]float64{p[0], p[1] * f}
		}
		out[i] = Series{Labels: x.Labels, Points: pts}
	}
	return out
}

// addSeriesPts is one series: the first series of a and of b added point by point by time.
func addSeriesPts(a, b []Series) []Series {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	by := map[float64]float64{}
	var ts []float64
	for _, x := range [][]Series{a, b} {
		if len(x) == 0 {
			continue
		}
		for _, p := range x[0].Points {
			if _, ok := by[p[0]]; !ok {
				ts = append(ts, p[0])
			}
			by[p[0]] += p[1]
		}
	}
	sort.Float64s(ts)
	pts := make([][2]float64, len(ts))
	for i, t := range ts {
		pts[i] = [2]float64{t, by[t]}
	}
	return []Series{{Points: pts}}
}
