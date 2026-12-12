package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// The VM page's "array view": the latency of each of the VM's devices as the
// storage itself measures it, at the source's own resolution (NetApp through
// Harvest every minute, PowerMax and PowerFlex every 5 minutes), and the MDS
// SAN Analytics exchange completion time (ECT) of the flows between the
// host's HBAs and the device's array ports. Aria gives the VM 5-minute
// averages; this shows what the array saw inside them. Only VictoriaMetrics
// reads, bounded: at most arrayViewDevices devices are looked at, the
// arrayViewShown slowest are returned. Asked only when the overlay is on.

// vmPeakSeries are the VM chart's series besides the 5-minute averages:
// Aria's peaks (worst 20 s sample of each 5 minutes, found per Aria by
// internal/sources/aria/peakkeys.go) and the throughput.
var vmPeakSeries = []string{"sanset_vm_read_latency_peak_ms", "sanset_vm_latency_peak_ms",
	"sanset_vm_read_iops_peak", "sanset_vm_write_iops_peak", "sanset_vm_read_kbps", "sanset_vm_write_kbps",
	"sanset_vm_read_kbps_peak", "sanset_vm_write_kbps_peak"}

// vmMax5Suffix names the fallback max series of an IOPS, throughput or CPU
// average: the highest 5-minute average in each step, asked only when the
// step is longer than 5 minutes (at 5 minutes it is the average itself).
// Never called a peak: the UI says "highest 5-min average".
const vmMax5Suffix = "_max5"

// vmMax5Series are the averages that get one. CPU used and ready too: the
// chart's "worst 5 min" (the CPU view has no peak series, from either source).
var vmMax5Series = []string{"sanset_vm_read_iops", "sanset_vm_write_iops", "sanset_vm_read_kbps", "sanset_vm_write_kbps",
	"sanset_vm_cpu_usage_pct", "sanset_vm_cpu_ready_pct"}

// vmSeriesQuery is the VM chart's query of metric m: every sample of each
// step counts, through a rollup over exactly that step, (t-step, t]: the
// average of an average, and the highest of a peak or a _max5 fallback.
// A bare max(m) took one sample per step through VictoriaMetrics' own
// lookback, which reaches past the step: at an Aria -> vCenter switch it
// kept picking Aria's stale last value, and a step with no sample yet
// repeated the previous step's.
func vmSeriesQuery(m, sel string, step time.Duration) string {
	if base, ok := strings.CutSuffix(m, vmMax5Suffix); ok {
		return fmt.Sprintf("max(max_over_time(%s%s[%s]))", base, sel, step)
	}
	if strings.HasSuffix(m, "_peak") || strings.Contains(m, "_peak_") {
		return fmt.Sprintf("max(max_over_time(%s%s[%s]))", m, sel, step)
	}
	return fmt.Sprintf("max(avg_over_time(%s%s[%s]))", m, sel, step)
}

// vmChartNames are the VM chart's series for a step: the averages and peaks,
// and over 5 minutes the highest-average fallbacks.
func vmChartNames(names []string, step time.Duration) []string {
	if step <= 5*time.Minute {
		return names
	}
	for _, m := range vmMax5Series {
		names = append(names, m+vmMax5Suffix)
	}
	return names
}

// hasPeaks says a latency answer carries any peak series.
func hasPeaks(out map[string][]Series) bool {
	for _, m := range []string{"sanset_vm_write_latency_peak_ms", "sanset_vm_read_latency_peak_ms", "sanset_vm_latency_peak_ms",
		"sanset_vm_read_iops_peak", "sanset_vm_write_iops_peak", "sanset_vm_read_kbps_peak", "sanset_vm_write_kbps_peak"} {
		if len(out[m]) > 0 {
			return true
		}
	}
	return false
}

const (
	arrayViewDevices = 6 // devices read per VM
	arrayViewShown   = 4 // devices returned, slowest first
)

// ArrayDisk is one device's array-side latency.
type ArrayDisk struct {
	NAA, Disk           string // device and the datastore or RDM it backs
	Kind, Label, System string // storage object (latObj): "ontaplun", "NetApp LUN", cluster
	ID                  string
	Every               string // the source's resolution: "1m", "5m"
	Write, Read         []Series
	// Fabric is the ECT of the flows host HBA <-> this device's array ports
	// (MDS SAN Analytics), when the switches measure them.
	Fabric      []Series `json:",omitempty"`
	FabricEvery string   `json:",omitempty"`
	mean        float64
}

// arrayEvery is how often a kind of storage object gets a new number.
func arrayEvery(kind string) time.Duration {
	if kind == "ontap" || kind == "ontaplun" {
		return time.Minute // Harvest RestPerf
	}
	return 5 * time.Minute
}

// vmDevices are the VM's SAN devices, home datastore first, then the other
// datastores' and the RDMs, with the disk each backs; at most n.
func vmDevices(d *topology.VMDetail, n int) [][2]string {
	var out [][2]string
	seen := map[string]bool{}
	add := func(naa, disk string) {
		if naa == "" || seen[naa] || len(out) >= n {
			return
		}
		seen[naa] = true
		out = append(out, [2]string{naa, disk})
	}
	for _, ds := range d.Datastores {
		for _, naa := range ds.NAAs {
			add(naa, ds.Name)
		}
	}
	add(d.DatastoreNAA, d.Datastore)
	for _, naa := range d.RDMs {
		add(naa, "RDM")
	}
	return out
}

// flowSel is the SAN Analytics selector of the flows between the VM's HBAs
// and the array ports of one device, from the fabric logins; "" when the
// switches know neither end.
func flowSel(ctx context.Context, t *topology.Snapshot, paths []topology.PathRow, naa string, ends map[string]map[string]string) string {
	inits, tgts := map[string]bool{}, map[string]bool{}
	for _, p := range paths {
		if p.NAA != naa || p.Fabric == "" || p.WWPN == "" {
			continue
		}
		fc, ok := ends[p.Fabric]
		if !ok {
			fc = map[string]string{}
			if m, err := t.Endpoints(ctx, p.Fabric); err == nil {
				for k, e := range m {
					_, id, _ := strings.Cut(k, "/")
					fc[strings.ToLower(e.WWPN)] = id
				}
			}
			ends[p.Fabric] = fc
		}
		if id := fc[strings.ToLower(p.WWPN)]; id != "" {
			inits[id] = true
		}
		for _, tg := range p.Targets {
			if id := fc[strings.ToLower(tg.WWPN)]; id != "" {
				tgts[id] = true
			}
		}
	}
	if len(inits) == 0 || len(tgts) == 0 {
		return ""
	}
	keys := func(m map[string]bool) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	return fmt.Sprintf("{initiator=~%s,target=~%s}", metricRE(keys(inits)), metricRE(keys(tgts)))
}

// flowECT is the ECT in ms of all flows the selector names, together.
func flowECT(sel, window string) string {
	r := func(m string) string { return fmt.Sprintf("sum(rate(sanset_mds_flow_%s%s[%s]))", m, sel, window) }
	return fmt.Sprintf("(%s + %s) / (%s + %s) / 1000", r("read_time_us_total"), r("write_time_us_total"), r("read_ios_total"), r("write_ios_total"))
}

// arrayView serves GET /api/vms/{vc}/{name}/arrayview?range=6h.
func (s *Server) arrayView(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errMetricsOff)
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	t := ref.Snap
	vm, err := s.vmDetail(t, r.PathValue("vc"), r.PathValue("name"))
	if err != nil || vm == nil {
		writeErr(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	rng := rangeParam(r.URL.Query().Get("range"))
	base := max(rng/300, 5*time.Minute).Truncate(time.Minute)
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	end := time.Now()

	var disks []*ArrayDisk
	var queries []func()
	var errs []error
	ends := map[string]map[string]string{}
	for _, dv := range vmDevices(vm, arrayViewDevices) {
		ld, err := t.LUN(ctx, dv[0])
		if err != nil {
			continue
		}
		own, hasOwn := deviceOwnObj(ld)
		grp, hasGrp := deviceLatObj(ld)
		if !hasOwn && !hasGrp {
			continue
		}
		o := grp
		if hasOwn {
			o = own
		}
		every := arrayEvery(o.Kind)
		step := base
		if rng <= 6*time.Hour {
			step = every // the source's own resolution
		}
		disk := dv[1]
		if disk == "RDM" { // several per VM: name each by its LUN or device
			disk += " " + o.ID[strings.LastIndex(o.ID, "/")+1:]
		}
		d := &ArrayDisk{NAA: dv[0], Disk: disk, Kind: o.Kind, Label: o.Label, System: o.System, ID: o.ID, Every: shortDur(every)}
		disks = append(disks, d)
		i := len(errs)
		errs = append(errs, nil)
		queries = append(queries, func() {
			d.Write, errs[i] = s.Metrics.QueryRange(ctx, o.write, end.Add(-rng), end, step)
			if len(d.Write) == 0 && hasOwn && hasGrp {
				// The device has no numbers of its own: its storage group's.
				d.Kind, d.Label, d.System, d.ID, d.Every = grp.Kind, grp.Label, grp.System, grp.ID, shortDur(arrayEvery(grp.Kind))
				d.Write, errs[i] = s.Metrics.QueryRange(ctx, grp.write, end.Add(-rng), end, step)
				d.Read, _ = s.Metrics.QueryRange(ctx, grp.read, end.Add(-rng), end, step)
				return
			}
			d.Read, _ = s.Metrics.QueryRange(ctx, o.read, end.Add(-rng), end, step)
		})
		if sel := flowSel(ctx, t, vm.Paths, dv[0], ends); sel != "" {
			fstep := base
			if rng <= 6*time.Hour {
				fstep = 5 * time.Minute // one MDS cycle
			}
			queries = append(queries, func() {
				d.Fabric, _ = s.Metrics.QueryRange(ctx, flowECT(sel, flowWindow), end.Add(-rng), end, fstep)
				d.Fabric = finiteSeries(d.Fabric)
				if len(d.Fabric) > 0 {
					d.FabricEvery = "5m"
				}
			})
		}
	}
	parallel(queries...)
	shown := disks[:0]
	if len(disks) > 0 && len(slicesNonNil(errs)) == len(disks) {
		writeErr(w, http.StatusBadGateway, errs[0]) // the metrics store does not answer
		return
	}
	for _, d := range disks {
		d.Write, d.Read = finiteSeries(d.Write), finiteSeries(d.Read)
		if len(d.Write)+len(d.Read)+len(d.Fabric) == 0 {
			continue
		}
		d.mean = seriesMean(d.Write)
		if d.Every == "1m" && slowerThanStep(d.Write) {
			d.Every = "5m" // Harvest polls less often on this site: say what the line really is
		}
		shown = append(shown, d)
	}
	// The slowest devices first, so a busy datastore among many is never cut.
	sort.SliceStable(shown, func(i, j int) bool { return shown[i].mean > shown[j].mean })
	more := 0
	if len(shown) > arrayViewShown {
		more = len(shown) - arrayViewShown
		shown = shown[:arrayViewShown]
	}
	writeJSON(w, map[string]any{"Range": rng.String(), "Disks": shown, "More": more})
}

// finiteSeries drops NaN and ±Inf points (a division by zero I/Os).
func finiteSeries(ss []Series) []Series {
	out := ss[:0]
	for _, x := range ss {
		pts := x.Points[:0]
		for _, p := range x.Points {
			if !math.IsNaN(p[1]) && !math.IsInf(p[1], 0) {
				pts = append(pts, p)
			}
		}
		if len(pts) > 0 {
			x.Points = pts
			out = append(out, x)
		}
	}
	return out
}

func seriesMean(ss []Series) float64 {
	var sum float64
	n := 0
	for _, x := range ss {
		for _, p := range x.Points {
			sum += p[1]
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

func slicesNonNil(errs []error) []error {
	var out []error
	for _, e := range errs {
		if e != nil {
			out = append(out, e)
		}
	}
	return out
}

// slowerThanStep says whether series asked at 1-minute steps change at most
// every 5 steps (a Harvest RestPerf poller set to 5 minutes): the store
// repeats the last value in between.
func slowerThanStep(ser []Series) bool {
	pts, changes := 0, 0
	for _, x := range ser {
		for i := 1; i < len(x.Points); i++ {
			pts++
			if x.Points[i][1] != x.Points[i-1][1] {
				changes++
			}
		}
	}
	return pts >= 20 && changes*4 < pts
}
