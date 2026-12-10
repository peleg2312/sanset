package vcenter

import (
	"context"
	"fmt"
	"html"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// Counters are looked up by "group.name.rollup" in the vCenter's counter
// list (their numeric ids differ per vCenter). Optional ones are asked only
// when the vCenter has them.
var (
	vmDiskCounters = []string{
		"virtualDisk.numberReadAveraged.average", "virtualDisk.numberWriteAveraged.average",
		"virtualDisk.read.average", "virtualDisk.write.average",
		"virtualDisk.totalReadLatency.average", "virtualDisk.totalWriteLatency.average",
		"virtualDisk.readOIO.latest", "virtualDisk.writeOIO.latest",
	}
	vmCPUCounters   = []string{"cpu.readiness.average", "cpu.ready.summation"}
	vmExtraCounters = []string{"cpu.usage.average", "mem.usage.average", "mem.vmmemctl.average", "mem.swapped.average",
		"net.received.average", "net.transmitted.average"}
	hbaCounters = []string{
		"storageAdapter.numberReadAveraged.average", "storageAdapter.numberWriteAveraged.average",
		"storageAdapter.read.average", "storageAdapter.write.average",
		"storageAdapter.totalReadLatency.average", "storageAdapter.totalWriteLatency.average",
		"storageAdapter.queueLatency.average", "storageAdapter.outstandingIOs.average",
	}
	lunCounters  = []string{"disk.deviceLatency.average", "disk.kernelLatency.average", "disk.queueLatency.average", "disk.totalLatency.average"}
	hostCounters = []string{"cpu.usage.average", "mem.usage.average"}
)

// Metric names: the Aria collector's (internal/sources/aria), so every page
// and the diagnosis read a vCenter read directly the same way.
var hbaMetric = map[string]string{
	"storageAdapter.totalReadLatency.average":    "sanset_esx_hba_read_latency_ms",
	"storageAdapter.totalWriteLatency.average":   "sanset_esx_hba_write_latency_ms",
	"storageAdapter.numberReadAveraged.average":  "sanset_esx_hba_read_iops",
	"storageAdapter.numberWriteAveraged.average": "sanset_esx_hba_write_iops",
	"storageAdapter.read.average":                "sanset_esx_hba_read_kbps",
	"storageAdapter.write.average":               "sanset_esx_hba_write_kbps",
	"storageAdapter.queueLatency.average":        "sanset_esx_hba_queue_ms",
	"storageAdapter.outstandingIOs.average":      "sanset_esx_hba_outstanding_io",
}

var lunMetric = map[string]string{
	"disk.deviceLatency.average": "sanset_esx_lun_device_latency_ms",
	"disk.kernelLatency.average": "sanset_esx_lun_kernel_latency_ms",
	"disk.queueLatency.average":  "sanset_esx_lun_queue_latency_ms",
	"disk.totalLatency.average":  "sanset_esx_lun_total_latency_ms",
}

var hostMetric = map[string]string{
	"cpu.usage.average": "sanset_esx_cpu_usage_pct",
	"mem.usage.average": "sanset_esx_mem_usage_pct",
}

var vmExtraMetric = map[string]string{
	"cpu.usage.average":       "sanset_vm_cpu_usage_pct",
	"mem.usage.average":       "sanset_vm_mem_usage_pct",
	"mem.vmmemctl.average":    "sanset_vm_mem_balloon_kb",
	"mem.swapped.average":     "sanset_vm_mem_swapped_kb",
	"net.received.average":    "sanset_vm_net_rx_kbps",
	"net.transmitted.average": "sanset_vm_net_tx_kbps",
}

// Counter is one performance counter.
type Counter struct {
	Key   int
	Name  string // group.name.rollup
	Unit  string
	Level int
}

// ReadCounters reads the vCenter's counter list (once a day).
func (c *Client) ReadCounters(ctx context.Context) (map[string]Counter, error) {
	sc, err := c.Content(ctx)
	if err != nil {
		return nil, err
	}
	o, err := c.RetrieveOne(ctx, sc.PerfManager, []string{"perfCounter"})
	if err != nil {
		return nil, err
	}
	var list struct {
		C []struct {
			Key  int `xml:"key"`
			Name struct {
				Key string `xml:"key"`
			} `xml:"nameInfo"`
			Group struct {
				Key string `xml:"key"`
			} `xml:"groupInfo"`
			Unit struct {
				Key string `xml:"key"`
			} `xml:"unitInfo"`
			Rollup string `xml:"rollupType"`
			Level  int    `xml:"level"`
		} `xml:"PerfCounterInfo"`
	}
	if err := unmarshalVal(o.Get("perfCounter"), &list); err != nil {
		return nil, fmt.Errorf("vCenter counter list not readable: %w", err)
	}
	out := make(map[string]Counter, len(list.C))
	for _, x := range list.C {
		n := x.Group.Key + "." + x.Name.Key + "." + x.Rollup
		if _, dup := out[n]; !dup {
			out[n] = Counter{Key: x.Key, Name: n, Unit: x.Unit.Key, Level: x.Level}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("vCenter answered an empty counter list (permission System.View on the performance manager?)")
	}
	return out, nil
}

// MetricID is one counter and instance to ask ("*" every instance, "" the aggregate).
type MetricID struct {
	Counter  int
	Instance string
}

// Spec is one entity's query.
type Spec struct {
	Entity Ref
	IDs    []MetricID
}

// Series is one counter and instance of an entity, one value per sample
// (-1 where the vCenter has none).
type Series struct {
	Counter  int
	Instance string
	Values   []float64
}

// EntityMetrics is one entity's answer.
type EntityMetrics struct {
	Entity   Ref
	Interval []int // seconds of each sample
	Times    []time.Time
	Series   []Series
}

// QueryPerf asks the samples of [start, end) of many entities in one call
// (CSV form: the smallest answer). interval 20 = real time, 300 = 5-minute history.
func (c *Client) QueryPerf(ctx context.Context, specs []Spec, start, end time.Time, interval int) ([]EntityMetrics, error) {
	if len(specs) == 0 {
		return nil, nil
	}
	var out []EntityMetrics
	err := c.authed(ctx, func() error {
		sc, err := c.Content(ctx)
		if err != nil {
			return err
		}
		var b strings.Builder
		b.WriteString(sc.PerfManager.xml("_this"))
		for _, s := range specs {
			b.WriteString("<querySpec>" + s.Entity.xml("entity"))
			b.WriteString("<startTime>" + start.UTC().Format(time.RFC3339) + "</startTime>")
			b.WriteString("<endTime>" + end.UTC().Format(time.RFC3339) + "</endTime>")
			for _, id := range s.IDs {
				fmt.Fprintf(&b, "<metricId><counterId>%d</counterId><instance>%s</instance></metricId>", id.Counter, html.EscapeString(id.Instance))
			}
			fmt.Fprintf(&b, "<intervalId>%d</intervalId><format>csv</format></querySpec>", interval)
		}
		var r struct {
			R []struct {
				Entity Ref    `xml:"entity"`
				Info   string `xml:"sampleInfoCSV"`
				Value  []struct {
					ID struct {
						Counter  int    `xml:"counterId"`
						Instance string `xml:"instance"`
					} `xml:"id"`
					Value string `xml:"value"`
				} `xml:"value"`
			} `xml:"returnval"`
		}
		if err := c.call(ctx, "QueryPerf", b.String(), &r); err != nil {
			return err
		}
		out = out[:0]
		for _, e := range r.R {
			em := EntityMetrics{Entity: e.Entity}
			f := strings.Split(strings.TrimSpace(e.Info), ",")
			for i := 0; i+1 < len(f); i += 2 {
				iv, _ := strconv.Atoi(strings.TrimSpace(f[i]))
				t, err := time.Parse(time.RFC3339, strings.TrimSpace(f[i+1]))
				if err != nil {
					continue
				}
				em.Interval, em.Times = append(em.Interval, iv), append(em.Times, t.UTC())
			}
			for _, v := range e.Value {
				s := Series{Counter: v.ID.Counter, Instance: v.ID.Instance}
				for _, x := range strings.Split(v.Value, ",") {
					n, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
					if err != nil || n < 0 {
						n = -1
					}
					s.Values = append(s.Values, n)
				}
				em.Series = append(em.Series, s)
			}
			out = append(out, em)
		}
		return nil
	})
	return out, err
}

// BucketEnd is the end of the 5-minute bucket a sample ending at t belongs
// to: samples in (B-5m, B] make the point stamped B.
func BucketEnd(t time.Time, step time.Duration) time.Time {
	b := t.Truncate(step)
	if b.Equal(t) {
		return t
	}
	return b.Add(step)
}

// bucket gathers per-sample values of one series into 5-minute points.
type bucket struct {
	sum, max float64
	n        int
}

func (b *bucket) add(v float64) {
	b.sum += v
	b.n++
	if b.n == 1 || v > b.max {
		b.max = v
	}
}

func (b bucket) avg() float64 { return b.sum / float64(b.n) }

// points turns per-sample values into complete buckets: avg and max per
// bucket end, only buckets whose last sample is in (the entity's samples
// reach their end).
func points(times []time.Time, vals []float64, step time.Duration, after time.Time) map[time.Time]bucket {
	if len(times) == 0 {
		return nil
	}
	newest := times[len(times)-1]
	out := map[time.Time]bucket{}
	for i, t := range times {
		if i >= len(vals) || vals[i] < 0 || math.IsNaN(vals[i]) {
			continue
		}
		b := BucketEnd(t, step)
		if b.After(newest) || !b.After(after) {
			continue // not complete yet, or already stored
		}
		x := out[b]
		x.add(vals[i])
		out[b] = x
	}
	return out
}

// round2 keeps two decimals.
func round2(v float64) float64 { return math.Round(v*100) / 100 }

// percent converts a vSphere "percent" counter (hundredths) to percent.
func percent(v float64) float64 { return v / 100 }

// vmSeries are one VM's per-sample values after the disks are summed.
type vmSeries struct {
	rIOPS, wIOPS, rKB, wKB, rLat, wLat, lat, oio, ready []float64
	extra                                               map[string][]float64
}

// vmSamples aggregates a VM's disks per sample: IOPS and KBps summed,
// latency weighted by each disk's IOPS (the plain mean when idle),
// outstanding I/O summed.
func vmSamples(em *EntityMetrics, byKey map[int]string, cpus int) vmSeries {
	n := len(em.Times)
	mk := func() []float64 {
		s := make([]float64, n)
		for i := range s {
			s[i] = -1
		}
		return s
	}
	disk := map[string]map[string][]float64{} // instance -> counter -> values
	agg := map[string][]float64{}             // counter -> aggregate values
	for _, s := range em.Series {
		name := byKey[s.Counter]
		if strings.HasPrefix(name, "virtualDisk.") {
			if s.Instance == "" {
				continue
			}
			if disk[s.Instance] == nil {
				disk[s.Instance] = map[string][]float64{}
			}
			disk[s.Instance][name] = s.Values
		} else if s.Instance == "" {
			agg[name] = s.Values
		}
	}
	out := vmSeries{rIOPS: mk(), wIOPS: mk(), rKB: mk(), wKB: mk(), rLat: mk(), wLat: mk(), lat: mk(), oio: mk(), ready: mk(), extra: map[string][]float64{}}
	at := func(v []float64, i int) (float64, bool) {
		if i < len(v) && v[i] >= 0 {
			return v[i], true
		}
		return 0, false
	}
	insts := make([]string, 0, len(disk))
	for k := range disk {
		insts = append(insts, k)
	}
	sort.Strings(insts)
	for i := 0; i < n; i++ {
		var ri, wi, rk, wk, rl, wl, rlw, wlw, rlm, wlm, oio float64
		var any, rc, wc int
		for _, inst := range insts {
			d := disk[inst]
			r, okR := at(d["virtualDisk.numberReadAveraged.average"], i)
			w, okW := at(d["virtualDisk.numberWriteAveraged.average"], i)
			if okR || okW {
				any++
			}
			ri += r
			wi += w
			if v, ok := at(d["virtualDisk.read.average"], i); ok {
				rk += v
			}
			if v, ok := at(d["virtualDisk.write.average"], i); ok {
				wk += v
			}
			if v, ok := at(d["virtualDisk.totalReadLatency.average"], i); ok {
				rl += v * r
				rlw += r
				rlm += v
				rc++
			}
			if v, ok := at(d["virtualDisk.totalWriteLatency.average"], i); ok {
				wl += v * w
				wlw += w
				wlm += v
				wc++
			}
			for _, k := range []string{"virtualDisk.readOIO.latest", "virtualDisk.writeOIO.latest"} {
				if v, ok := at(d[k], i); ok {
					oio += v
				}
			}
		}
		if any > 0 {
			out.rIOPS[i], out.wIOPS[i], out.rKB[i], out.wKB[i], out.oio[i] = ri, wi, rk, wk, oio
		}
		wavg := func(sum, w, mean float64, c int) float64 {
			if c == 0 {
				return -1
			}
			if w > 0 {
				return sum / w
			}
			return mean / float64(c)
		}
		out.rLat[i] = wavg(rl, rlw, rlm, rc)
		out.wLat[i] = wavg(wl, wlw, wlm, wc)
		if rc+wc > 0 {
			out.lat[i] = wavg(rl+wl, rlw+wlw, rlm+wlm, rc+wc)
		}
		if v, ok := at(agg["cpu.readiness.average"], i); ok {
			out.ready[i] = percent(v)
		} else if v, ok := at(agg["cpu.ready.summation"], i); ok && i < len(em.Interval) && em.Interval[i] > 0 {
			out.ready[i] = v / (float64(em.Interval[i]) * 1000) * 100 / float64(max(cpus, 1))
		}
	}
	for name := range vmExtraMetric {
		v, ok := agg[name]
		if !ok {
			continue
		}
		s := mk()
		for i := 0; i < n && i < len(v); i++ {
			if v[i] < 0 {
				continue
			}
			s[i] = v[i]
			if strings.HasSuffix(vmExtraMetric[name], "_pct") {
				s[i] = percent(v[i])
			}
		}
		out.extra[vmExtraMetric[name]] = s
	}
	return out
}

// emit appends the 5-minute points (avg, and max as peak when peak != "").
func emit(out []metrics.Sample, times []time.Time, vals []float64, step time.Duration, after time.Time, name, peak string, labels []metrics.Label) ([]metrics.Sample, time.Time) {
	var newest time.Time
	for b, x := range points(times, vals, step, after) {
		out = append(out, metrics.NewSample(name, round2(x.avg()), b, labels...))
		if peak != "" {
			out = append(out, metrics.NewSample(peak, round2(x.max), b, labels...))
		}
		if b.After(newest) {
			newest = b
		}
	}
	return out, newest
}
