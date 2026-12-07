package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Thresholds for "slow": a VM or storage group is slow when its write latency
// now is at least slowMs AND at least slowRatio times its 4-week median.
const (
	slowMs    = 5.0
	slowRatio = 2.0
)

// Measure is a value now (15-minute average) and its 4-week median.
type Measure struct {
	Now    *float64
	Normal *float64
}

// GroupHealth is one PowerMax storage group's write latency and IOPS.
type GroupHealth struct {
	Array, Name string
	Measure
	IOPS *float64
}

// PortHealth is one MDS port's utilisation and CRC errors in the last hour.
type PortHealth struct {
	Switch, Port string
	Util         *float64 // 0..1, 15-minute average
	CRC          *float64 // errors in the last hour
}

// HopHealth is the metric side of a VM's SAN path, hop by hop.
type HopHealth struct {
	Write     Measure // VM write latency, ms (Aria)
	ReadNow   *float64
	PeakNow   *float64
	IOPSNow   *float64
	Groups    []GroupHealth
	Ports     []PortHealth
	Errors    []string
	SlowMs    float64
	SlowRatio float64
}

// metricRE quotes a value for a PromQL regex matcher.
func metricRE(vals []string) string {
	q := make([]string, len(vals))
	for i, v := range vals {
		q[i] = regexp.QuoteMeta(v)
	}
	return strconv.Quote(strings.Join(q, "|"))
}

// instant runs q at now and returns the last value per series key.
func (s *Server) instant(ctx context.Context, q string, key func(map[string]string) string) (map[string]float64, error) {
	now := time.Now()
	ser, err := s.Metrics.QueryRange(ctx, q, now, now, time.Minute)
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for _, x := range ser {
		if n := len(x.Points); n > 0 && !math.IsNaN(x.Points[n-1][1]) {
			out[key(x.Labels)] = x.Points[n-1][1]
		}
	}
	return out, nil
}

func ptr(m map[string]float64, k string) *float64 {
	if v, ok := m[k]; ok {
		return &v
	}
	return nil
}

func (s *Server) hops(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	t, err := s.Snaps.Get()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	vc, name := r.PathValue("vc"), r.PathValue("name")
	d, err := t.VM(ctx, vc, name)
	if err != nil {
		writeErr(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	h, err := s.hopsCache.get(vc+"/"+name, func() (*HopHealth, error) { return s.loadHops(ctx, d), nil })
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, h)
}

func (s *Server) loadHops(ctx context.Context, d *topology.VMDetail) *HopHealth {
	h := &HopHealth{SlowMs: slowMs, SlowRatio: slowRatio}
	one := func(m map[string]string) string { return "" }
	vm := fmt.Sprintf("{vm=%s}", strconv.Quote(d.Name))
	try := func(q string, key func(map[string]string) string) map[string]float64 {
		v, err := s.instant(ctx, q, key)
		if err != nil {
			h.Errors = append(h.Errors, err.Error())
		}
		return v
	}
	h.Write.Now = ptr(try("max(avg_over_time(sanset_vm_write_latency_ms"+vm+"[15m]))", one), "")
	h.Write.Normal = ptr(try("max(quantile_over_time(0.5, sanset_vm_write_latency_ms"+vm+"[28d]))", one), "")
	h.ReadNow = ptr(try("max(avg_over_time(sanset_vm_read_latency_ms"+vm+"[15m]))", one), "")
	h.PeakNow = ptr(try("max(max_over_time(sanset_vm_write_latency_peak_ms"+vm+"[15m]))", one), "")
	if w, rd := try("sum(avg_over_time(sanset_vm_write_iops"+vm+"[15m]))", one), try("sum(avg_over_time(sanset_vm_read_iops"+vm+"[15m]))", one); len(w)+len(rd) > 0 {
		v := w[""] + rd[""]
		h.IOPSNow = &v
	}

	// Storage groups and switch ports on the path.
	groups := map[[2]string]bool{}
	ports := map[[2]string]bool{}
	for _, p := range d.Paths {
		for _, g := range p.StorageGroups {
			groups[[2]string{p.Array, g}] = true
		}
		if p.Switch != "" {
			ports[[2]string{p.Switch, p.SwitchPort}] = true
		}
		for _, t := range p.Targets {
			if t.Switch != "" {
				ports[[2]string{t.Switch, t.SwitchPort}] = true
			}
		}
	}
	if len(groups) > 0 {
		var arrays, ids []string
		for k := range groups {
			arrays, ids = append(arrays, k[0]), append(ids, k[1])
		}
		sel := fmt.Sprintf("{array=~%s,id=~%s}", metricRE(uniq(arrays)), metricRE(uniq(ids)))
		key := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
		now := try("max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time"+sel+"[15m]))", key)
		norm := try("max by (array, id) (quantile_over_time(0.5, sanset_powermax_storage_group_write_response_time"+sel+"[28d]))", key)
		iops := try("sum by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios"+sel+"[15m]))", key)
		for k := range groups {
			id := k[0] + "/" + k[1]
			h.Groups = append(h.Groups, GroupHealth{Array: k[0], Name: k[1], Measure: Measure{ptr(now, id), ptr(norm, id)}, IOPS: ptr(iops, id)})
		}
		sort.Slice(h.Groups, func(i, j int) bool { return h.Groups[i].Array+h.Groups[i].Name < h.Groups[j].Array+h.Groups[j].Name })
	}
	if len(ports) > 0 {
		var sws, pts []string
		for k := range ports {
			sws, pts = append(sws, k[0]), append(pts, k[1])
		}
		sel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(pts)))
		key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
		util := try("max by (instance, port) (avg_over_time(sanset_mds_port_utilization_ratio"+sel+"[15m]))", key)
		crc := try("max by (instance, port) (increase(sanset_mds_port_crc_errors_total"+sel+"[1h]))", key)
		for k := range ports {
			id := k[0] + "/" + k[1]
			h.Ports = append(h.Ports, PortHealth{Switch: k[0], Port: k[1], Util: ptr(util, id), CRC: ptr(crc, id)})
		}
		sort.Slice(h.Ports, func(i, j int) bool { return h.Ports[i].Switch+h.Ports[i].Port < h.Ports[j].Switch+h.Ports[j].Port })
	}
	h.Errors = uniq(h.Errors)
	return h
}

func uniq(v []string) []string {
	sort.Strings(v)
	out := v[:0]
	for i, x := range v {
		if i == 0 || x != v[i-1] {
			out = append(out, x)
		}
	}
	return out
}

// SlowVM is a VM whose write latency is far above its normal.
type SlowVM struct {
	VC, Name, Cluster, Host, Datastore string
	Fabrics                            int
	Measure
	Cause string // key into Causes
}

// Cause groups slow VMs by the hop that is off normal.
type Cause struct {
	Key     string
	Kind    string // group: a storage group is slow; host: nothing on the array is, look at the host and fabric
	Array   string
	Group   string
	Host    string
	Measure          // the storage group's latency (Kind group)
	VMs     []string // vc/name, slowest first, at most 12
	Count   int
}

// ArrayHealth is one array's load and how far its worst storage group is from normal.
type ArrayHealth struct {
	Array      string
	IOPS       float64
	Groups     int
	SlowGroups int
	Worst      string   // worst storage group by ratio to normal
	WorstNow   *float64 // its latency now
	Ratio      float64  // its latency now / normal
}

// Estate is the estate-wide health the home page and lists show.
type Estate struct {
	SlowMs, SlowRatio float64
	Slow              []SlowVM // slowest first, at most 200
	SlowTotal         int
	Causes            []Cause
	Arrays            []ArrayHealth
	Groups            []GroupHealth // slow storage groups, worst first
	Errors            []string
	At                time.Time
}

func (s *Server) estate(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	t, err := s.Snaps.Get()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	e, err := s.estateCache.get("estate", func() (*Estate, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadEstate(ctx, t)
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, e)
}

func (s *Server) loadEstate(ctx context.Context, t *topology.Snapshot) (*Estate, error) {
	e := &Estate{SlowMs: slowMs, SlowRatio: slowRatio, At: time.Now()}
	gkey := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
	gNow, err := s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time[15m]))", gkey)
	if err != nil {
		return nil, err
	}
	gNorm, err := s.instant(ctx, "max by (array, id) (quantile_over_time(0.5, sanset_powermax_storage_group_write_response_time[28d]))", gkey)
	if err != nil {
		e.Errors = append(e.Errors, err.Error())
	}
	gIOPS, err := s.instant(ctx, "sum by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios[15m]))", gkey)
	if err != nil {
		e.Errors = append(e.Errors, err.Error())
	}
	slowGroup := func(k string) bool {
		n, ok := gNow[k]
		if !ok || n < slowMs {
			return false
		}
		b, ok := gNorm[k]
		return !ok || n >= slowRatio*b
	}
	arrays := map[string]*ArrayHealth{}
	for k, now := range gNow {
		arr, g, _ := strings.Cut(k, "/")
		a := arrays[arr]
		if a == nil {
			a = &ArrayHealth{Array: arr}
			arrays[arr] = a
		}
		a.Groups++
		a.IOPS += gIOPS[k]
		// A sub-millisecond group that doubles is noise, not the array's worst.
		ratio := 1.0
		if b := gNorm[k]; b > 0 && now >= 1 {
			ratio = now / b
		}
		if ratio > a.Ratio {
			v := now
			a.Ratio, a.Worst, a.WorstNow = ratio, g, &v
		}
		if slowGroup(k) {
			a.SlowGroups++
			e.Groups = append(e.Groups, GroupHealth{Array: arr, Name: g, Measure: Measure{ptr(gNow, k), ptr(gNorm, k)}, IOPS: ptr(gIOPS, k)})
		}
	}
	for _, a := range arrays {
		e.Arrays = append(e.Arrays, *a)
	}
	sort.Slice(e.Arrays, func(i, j int) bool { return e.Arrays[i].IOPS > e.Arrays[j].IOPS })
	sort.Slice(e.Groups, func(i, j int) bool { return *e.Groups[i].Now > *e.Groups[j].Now })

	// Slow VMs: everything at or above slowMs now, then their normal.
	vNow, err := s.instant(ctx, "max by (vm) (avg_over_time(sanset_vm_write_latency_ms[15m]))", func(l map[string]string) string { return l["vm"] })
	if err != nil {
		return nil, err
	}
	var cand []string
	for vm, v := range vNow {
		if v >= slowMs {
			cand = append(cand, vm)
		}
	}
	sort.Slice(cand, func(i, j int) bool { return vNow[cand[i]] > vNow[cand[j]] })
	if len(cand) > 500 {
		cand = cand[:500]
	}
	vNorm := map[string]float64{}
	if len(cand) > 0 {
		vNorm, err = s.instant(ctx, fmt.Sprintf("max by (vm) (quantile_over_time(0.5, sanset_vm_write_latency_ms{vm=~%s}[28d]))", metricRE(cand)),
			func(l map[string]string) string { return l["vm"] })
		if err != nil {
			e.Errors = append(e.Errors, err.Error())
		}
	}
	var slow []string
	for _, vm := range cand {
		if b, ok := vNorm[vm]; !ok || vNow[vm] >= slowRatio*b {
			slow = append(slow, vm)
		}
	}
	e.SlowTotal = len(slow)
	vms, err := t.VMsStorage(ctx, slow)
	if err != nil {
		return nil, err
	}
	causes := map[string]*Cause{}
	for _, v := range vms {
		// The cause is the VM's slow storage group with the highest latency;
		// with none slow, it is the host side (host queue or fabric).
		best, bestNow := "", 0.0
		var bd topology.VMDevice
		for _, dv := range v.Devices {
			k := dv.Array + "/" + dv.Group
			if dv.Group != "" && slowGroup(k) && gNow[k] > bestNow {
				best, bestNow, bd = k, gNow[k], dv
			}
		}
		c := &Cause{Kind: "group", Key: "group:" + best, Array: bd.Array, Group: bd.Group, Measure: Measure{ptr(gNow, best), ptr(gNorm, best)}}
		if best == "" {
			c = &Cause{Kind: "host", Key: "host:" + v.VC + "/" + v.Host, Host: v.Host}
		}
		if have, ok := causes[c.Key]; ok {
			c = have
		} else {
			causes[c.Key] = c
		}
		c.Count++
		ref := v.VC + "/" + v.Name
		if len(c.VMs) < 12 {
			c.VMs = append(c.VMs, ref)
		}
		e.Slow = append(e.Slow, SlowVM{VC: v.VC, Name: v.Name, Cluster: v.Cluster, Host: v.Host, Datastore: v.Datastore, Fabrics: v.Fabrics,
			Measure: Measure{ptr(vNow, v.Name), ptr(vNorm, v.Name)}, Cause: c.Key})
	}
	sort.Slice(e.Slow, func(i, j int) bool { return *e.Slow[i].Now > *e.Slow[j].Now })
	// VMs within a cause are slowest first: e.Slow is sorted, rebuild in that order.
	for _, c := range causes {
		c.VMs = c.VMs[:0]
	}
	for _, v := range e.Slow {
		if c := causes[v.Cause]; len(c.VMs) < 12 {
			c.VMs = append(c.VMs, v.VC+"/"+v.Name)
		}
	}
	if len(e.Slow) > 200 {
		e.Slow = e.Slow[:200]
	}
	for _, c := range causes {
		e.Causes = append(e.Causes, *c)
	}
	sort.Slice(e.Causes, func(i, j int) bool {
		if (e.Causes[i].Kind == "group") != (e.Causes[j].Kind == "group") {
			return e.Causes[i].Kind == "group"
		}
		return e.Causes[i].Count > e.Causes[j].Count
	})
	return e, nil
}

// VMStat is one VM's latency now and its last 24 hours, for list rows.
type VMStat struct {
	Write *float64
	IOPS  *float64
	Spark []float64 // write latency, 48 half-hour points (NaN-free: missing = -1)
}

func (s *Server) vmStats(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	names := uniq(r.URL.Query()["vm"])
	if len(names) > 200 {
		names = names[:200]
	}
	out := map[string]*VMStat{}
	if len(names) == 0 {
		writeJSON(w, out)
		return
	}
	for _, n := range names {
		out[n] = &VMStat{}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	sel := fmt.Sprintf("{vm=~%s}", metricRE(names))
	end := time.Now().Truncate(time.Minute)
	ser, err := s.Metrics.QueryRange(ctx, "max by (vm) (avg_over_time(sanset_vm_write_latency_ms"+sel+"[30m]))", end.Add(-24*time.Hour), end, 30*time.Minute)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	for _, x := range ser {
		st := out[x.Labels["vm"]]
		if st == nil {
			continue
		}
		for _, p := range x.Points {
			st.Spark = append(st.Spark, p[1])
		}
	}
	vk := func(l map[string]string) string { return l["vm"] }
	now, err := s.instant(ctx, "max by (vm) (avg_over_time(sanset_vm_write_latency_ms"+sel+"[15m]))", vk)
	if err == nil {
		for n, st := range out {
			st.Write = ptr(now, n)
		}
	}
	wi, err1 := s.instant(ctx, "sum by (vm) (avg_over_time(sanset_vm_write_iops"+sel+"[15m]))", vk)
	ri, err2 := s.instant(ctx, "sum by (vm) (avg_over_time(sanset_vm_read_iops"+sel+"[15m]))", vk)
	if err1 == nil && err2 == nil {
		for n, st := range out {
			if _, ok := wi[n]; ok {
				v := wi[n] + ri[n]
				st.IOPS = &v
			}
		}
	}
	writeJSON(w, out)
}

// groupStats is vmStats for PowerMax storage groups: ?g=array/sg (up to 200). Device rows in the LUN
// list show their storage group's numbers; per-device latency is on demand on the device page.
func (s *Server) groupStats(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	keys := uniq(r.URL.Query()["g"])
	if len(keys) > 200 {
		keys = keys[:200]
	}
	out := map[string]*VMStat{}
	var ids []string
	for _, k := range keys {
		if _, g, ok := strings.Cut(k, "/"); ok {
			out[k] = &VMStat{}
			ids = append(ids, g)
		}
	}
	if len(ids) == 0 {
		writeJSON(w, out)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	sel := fmt.Sprintf("{id=~%s}", metricRE(uniq(ids)))
	gk := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
	end := time.Now().Truncate(time.Minute)
	ser, err := s.Metrics.QueryRange(ctx, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time"+sel+"[30m]))", end.Add(-24*time.Hour), end, 30*time.Minute)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	for _, x := range ser {
		if st := out[gk(x.Labels)]; st != nil {
			for _, p := range x.Points {
				st.Spark = append(st.Spark, p[1])
			}
		}
	}
	if now, err := s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time"+sel+"[15m]))", gk); err == nil {
		for k, st := range out {
			st.Write = ptr(now, k)
		}
	}
	if io, err := s.instant(ctx, "sum by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios"+sel+"[15m]))", gk); err == nil {
		for k, st := range out {
			st.IOPS = ptr(io, k)
		}
	}
	writeJSON(w, out)
}
