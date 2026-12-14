package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/topology"
)

// Thresholds for "slow": a VM or storage group is slow when its write latency
// now is at least lim().SlowMs AND at least lim().SlowRatio times its 4-week median.

// Measure is a value now (15-minute average) and its 4-week median.
type Measure struct {
	Now    *float64
	Normal *float64
}

// GroupHealth is one PowerMax storage group's write latency and IOPS.
type GroupHealth struct {
	Array, Name string
	Measure
	IOPS  *float64
	Read  *float64 `json:",omitempty"` // read response time now, ms (VM page only)
	IOMix          // I/O size and read share (LUN page only)
	// Devices in the group (VM page: "1 of its 29 devices"); 0 = not known.
	Devices int `json:",omitempty"`
}

// VolumeHealth is one PowerFlex volume or ONTAP LUN behind a VM's disk.
type VolumeHealth struct {
	NAA      string
	Platform string // powerflex | netapp | powermax (a device's own numbers, unisphere.device_metrics)
	// PowerFlex: System, Pool, Name (volume). NetApp: System (cluster), Pool (SVM/volume), Name (LUN), Node.
	// PowerMax: System (array), Name (device).
	System, Pool, Name, Node string
	Measure                           // write latency, ms
	Read                     *float64 // read latency now, ms
	IOPS                     *float64
	IOMix                    // I/O size and read share (LUN page only)
	// NetApp LUN page only (device_why.go): where ONTAP spends the time (the
	// biggest delay center, plain words, ms) and the writes not 4 KB aligned
	// (%). Left out in a detective game day: they name the cause.
	Delay      string   `json:",omitempty"`
	DelayMs    *float64 `json:",omitempty"`
	Misaligned *float64 `json:",omitempty"`
}

// PortHealth is one MDS port's utilisation and CRC errors in the last hour.
// FEPortHealth is a PowerMax front-end port's busy % (Unisphere FEPort).
type FEPortHealth struct {
	Array, Port       string
	Busy              *float64 // %, 15-minute average
	BusyWarn, BusyBad float64
}

type PortHealth struct {
	Switch, Port string
	Util         *float64 // 0..1, 15-minute average
	CRC          *float64 // errors in the last hour
	TxWait       *float64 // % of the last 15 minutes at zero transmit credits (slow drain)
}

// HopHealth is the metric side of a VM's SAN path, hop by hop.
type HopHealth struct {
	Write   Measure // VM write latency, ms (Aria)
	Read    Measure // VM read latency, ms (Aria)
	ReadNow *float64
	PeakNow *float64
	IOPSNow *float64
	Groups  []GroupHealth
	Volumes []VolumeHealth // PowerFlex volumes and ONTAP LUNs
	Ports   []PortHealth
	FEPorts []FEPortHealth // PowerMax front-end ports the VM's HBAs are zoned to
	FIs     []FIHealth     // UCS fabric interconnects on the path (fi.go)
	// TargetPorts: each array target port the paths reach (NetApp LIF, PowerMax
	// front-end port) with latency, busy % and MB/s; PortNotes: "1 of 4 NetApp LIFs busy (lif_fc_b2 92%)" (portperf.go).
	TargetPorts []TargetPortHealth
	PortNotes   []string
	Errors      []string
	SlowMs      float64
	SlowRatio   float64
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
	now := evalAt(ctx) // the time asked for (game day replay), else now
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

// metricsParallel is how many VictoriaMetrics queries one answer runs at once.
const metricsParallel = 4

// parallel runs the independent loads fns, at most metricsParallel at a time.
func parallel(fns ...func()) {
	sem := make(chan struct{}, metricsParallel)
	var wg sync.WaitGroup
	for _, f := range fns {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer logx.Recover("estate:120")
			defer func() { <-sem; wg.Done() }()
			f()
		}()
	}
	wg.Wait()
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
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	t := ref.Snap
	vc, name := r.PathValue("vc"), r.PathValue("name")
	d, err := s.vmDetail(t, vc, name)
	if err != nil {
		writeErr(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	// Keyed by snapshot too: after a rebuild the VM's path (and so its
	// hops) may differ, and the old answer would be served for 10 minutes.
	h, err := s.hopsCache.get(ref.SHA+"|"+vc+"/"+name, func() (*HopHealth, error) {
		// Not the request's context: other requests may be waiting on this
		// load, and a cancelled request must not leave an all-null answer in
		// the cache for a minute.
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		h := s.loadHops(ctx, s.vmNameIndex(t), d)
		for i := range h.Groups {
			h.Groups[i].Devices, _ = t.GroupDeviceCount(ctx, h.Groups[i].Array, h.Groups[i].Name)
		}
		return h, ctx.Err() // out of time: serve what came back, do not cache it
	})
	if h == nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, h)
}

func (s *Server) loadHops(ctx context.Context, vi vmIndex, d *topology.VMDetail) *HopHealth {
	h := &HopHealth{SlowMs: lim().SlowMs, SlowRatio: lim().SlowRatio}
	one := func(m map[string]string) string { return "" }
	vm := vi.sel1(d.VC, d.Name)
	// The reads are independent: they run side by side, at most
	// metricsParallel at once for this answer (try holds the slot).
	sem := make(chan struct{}, metricsParallel)
	var mu sync.Mutex
	try := func(q string, key func(map[string]string) string) map[string]float64 {
		sem <- struct{}{}
		v, err := s.instant(ctx, q, key)
		<-sem
		if err != nil {
			mu.Lock()
			h.Errors = append(h.Errors, err.Error())
			mu.Unlock()
		}
		return v
	}
	// Normals: the collector's stored 4-week medians (cached, no query here),
	// else live 28-day reads until they are loaded or for a kind not stored yet.
	st := s.storedNow()
	var wNow, wNorm, rNow, rNorm, peak, wIOPS, rIOPS map[string]float64
	loads := []func(){
		func() { wNow = try("max(avg_over_time(sanset_vm_write_latency_ms"+vm+"[15m]))", one) },
		func() { rNow = try("max(avg_over_time(sanset_vm_read_latency_ms"+vm+"[15m]))", one) },
		func() { peak = try("max(max_over_time(sanset_vm_write_latency_peak_ms"+vm+"[15m]))", one) },
		func() { wIOPS = try("max(avg_over_time(sanset_vm_write_iops"+vm+"[15m]))", one) },
		func() { rIOPS = try("max(avg_over_time(sanset_vm_read_iops"+vm+"[15m]))", one) },
		func() { h.Volumes = s.volumeHealth(ctx, d.Paths, st, try) },
		func() {
			h.FIs = s.fiHealth(ctx, d.Paths, try)
			s.fiMDSEnd(ctx, h.FIs, try) // UCS Central has no port counters: the MDS end of the uplinks
		},
	}
	vmNorm := func(kind string, m map[string]float64, metric string, dst *map[string]float64) {
		if st != nil && st.kinds[kind] {
			if v, ok := vi.get(m, d.VC, d.Name); ok {
				*dst = map[string]float64{"": v}
			}
			return
		}
		loads = append(loads, func() {
			*dst = try(norm28("max(quantile_over_time(0.5, "+metric+vm+"[28d]))"), one)
		})
	}
	var mW, mR map[string]float64
	if st != nil {
		mW, mR = st.vmW, st.vmR
	}
	vmNorm("vm", mW, "sanset_vm_write_latency_ms", &wNorm)
	vmNorm("vm_read", mR, "sanset_vm_read_latency_ms", &rNorm)

	// Storage groups and switch ports on the path.
	groups := map[[2]string]bool{}
	ports := map[[2]string]bool{}
	fes := map[[2]string]bool{}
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
			if t.FEPort != "" {
				fes[[2]string{t.Array, t.FEPort}] = true
			}
		}
	}
	var busy, gNow, gNorm, gIOPS, gRead, util, crc, tw map[string]float64
	arrayKey := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
	portKey := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
	if len(fes) > 0 {
		var arrays, ids []string
		for k := range fes {
			arrays, ids = append(arrays, k[0]), append(ids, k[1])
		}
		sel := fmt.Sprintf("{array=~%s,id=~%s}", metricRE(uniq(arrays)), metricRE(uniq(ids)))
		loads = append(loads, func() {
			busy = try("max by (array, id) (avg_over_time(sanset_powermax_fe_port_percent_busy"+sel+"[15m]))", arrayKey)
		})
	}
	if len(groups) > 0 {
		var arrays, ids []string
		for k := range groups {
			arrays, ids = append(arrays, k[0]), append(ids, k[1])
		}
		sel := fmt.Sprintf("{array=~%s,id=~%s}", metricRE(uniq(arrays)), metricRE(uniq(ids)))
		loads = append(loads,
			func() {
				gNow = try("max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time"+sel+"[15m]))", arrayKey)
			},
			func() {
				gIOPS = try("max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios"+sel+"[15m]))", arrayKey)
			},
			func() {
				gRead = try("max by (array, id) (avg_over_time(sanset_powermax_storage_group_read_response_time"+sel+"[15m]))", arrayKey)
			})
		if st != nil && st.kinds["sg"] {
			gNorm = map[string]float64{}
			for k := range groups {
				if v, ok, _ := st.norm("sg", k[0], k[1]); ok {
					gNorm[k[0]+"/"+k[1]] = v
				}
			}
		} else {
			loads = append(loads, func() {
				gNorm = try(norm28("max by (array, id) (quantile_over_time(0.5, sanset_powermax_storage_group_write_response_time"+sel+"[28d]))"), arrayKey)
			})
		}
	}
	if len(ports) > 0 {
		var sws, pts []string
		for k := range ports {
			sws, pts = append(sws, k[0]), append(pts, k[1])
		}
		sel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(pts)))
		loads = append(loads,
			func() {
				util = try("max by (instance, port) (avg_over_time(sanset_mds_port_utilization_ratio"+sel+"[15m]))", portKey)
			},
			func() {
				crc = try("max by (instance, port) ("+counterInc("sanset_mds_port_crc_errors_total", sel, "1h")+")", portKey)
			},
			func() {
				tw = try("max by (instance, port) ("+counterInc("sanset_mds_port_txwait_total", sel, "15m")+")", portKey)
			})
	}
	all(loads...)

	h.Write.Now, h.Write.Normal = ptr(wNow, ""), ptr(wNorm, "")
	h.Read.Now, h.Read.Normal = ptr(rNow, ""), ptr(rNorm, "")
	h.ReadNow = h.Read.Now
	h.PeakNow = ptr(peak, "")
	if len(wIOPS)+len(rIOPS) > 0 {
		v := wIOPS[""] + rIOPS[""]
		h.IOPSNow = &v
	}
	for k := range fes {
		h.FEPorts = append(h.FEPorts, FEPortHealth{Array: k[0], Port: k[1], Busy: ptr(busy, k[0]+"/"+k[1]), BusyWarn: lim().FEBusyWarn, BusyBad: lim().FEBusyBad})
	}
	sort.Slice(h.FEPorts, func(i, j int) bool {
		return h.FEPorts[i].Array+h.FEPorts[i].Port < h.FEPorts[j].Array+h.FEPorts[j].Port
	})
	for k := range groups {
		id := k[0] + "/" + k[1]
		h.Groups = append(h.Groups, GroupHealth{Array: k[0], Name: k[1], Measure: Measure{ptr(gNow, id), ptr(gNorm, id)}, IOPS: ptr(gIOPS, id), Read: ptr(gRead, id)})
	}
	sort.Slice(h.Groups, func(i, j int) bool { return h.Groups[i].Array+h.Groups[i].Name < h.Groups[j].Array+h.Groups[j].Name })
	for k, v := range tw {
		tw[k] = min(v*txwaitTick/900*100, 100)
	}
	for k := range ports {
		id := k[0] + "/" + k[1]
		h.Ports = append(h.Ports, PortHealth{Switch: k[0], Port: k[1], Util: ptr(util, id), CRC: ptr(crc, id), TxWait: ptr(tw, id)})
	}
	sort.Slice(h.Ports, func(i, j int) bool { return h.Ports[i].Switch+h.Ports[i].Port < h.Ports[j].Switch+h.Ports[j].Port })
	pp := portPerfOf(func(q string, key func(map[string]string) string) map[string]float64 { return try(q, key) }, d.Paths, util, tw)
	h.TargetPorts, h.PortNotes = pp.Ports, pp.Notes
	h.Errors = uniq(h.Errors)
	return h
}

// all runs fns side by side and waits for them. The caller bounds how many
// metric reads run at once (loadHops' try holds a slot per read).
func all(fns ...func()) {
	var wg sync.WaitGroup
	for _, f := range fns {
		wg.Add(1)
		go func() {
			defer logx.Recover("estate:339")
			defer wg.Done()
			f()
		}()
	}
	wg.Wait()
}

// volumeHealth reads latency for the VM's PowerFlex volumes and ONTAP LUNs.
// ONTAP LUNs are found by serial in Harvest's lun_labels (Harvest reports µs).
// It calls try from several goroutines at once.
// The VM page passes its path rows; the device page one row for its device.
//
// Normals come from st (the stored baselines) when it holds the kind; an
// ONTAP LUN then gets its volume's normal (its slowest LUN's 4-week median).
func (s *Server) volumeHealth(ctx context.Context, paths []topology.PathRow, st *storedSet, try func(string, func(map[string]string) string) map[string]float64) []VolumeHealth {
	var out []VolumeHealth
	seen := map[string]bool{}
	var pfSys, pfVol, serials, pmNAAs []string
	nsRows := map[string]*topology.NALUN{} // NAA -> NVMe namespaces: namespace_* numbers (naBoth), by the topology's names
	for _, p := range paths {
		if seen[p.NAA] {
			continue
		}
		switch p.Platform {
		case "":
			// A PowerMax device: its own numbers when the per-device pull is on (below).
			if p.Array != "" && p.Device != "" {
				seen[p.NAA] = true
				pmNAAs = append(pmNAAs, strings.ToLower(p.NAA))
				out = append(out, VolumeHealth{NAA: p.NAA, Platform: "powermax", System: p.Array, Name: p.Device})
			}
		case "powerflex":
			seen[p.NAA] = true
			pfSys, pfVol = append(pfSys, p.PFSystem), append(pfVol, p.PFVolume)
			out = append(out, VolumeHealth{NAA: p.NAA, Platform: "powerflex", System: p.PFSystem, Pool: p.PFPool, Name: p.PFVolume})
		case "netapp":
			seen[p.NAA] = true
			if p.NetAppSerial != "" {
				serials = append(serials, p.NetAppSerial)
			} else if p.NetApp != nil && p.NetApp.NVMe {
				nsRows[p.NAA] = p.NetApp
			}
			v := VolumeHealth{NAA: p.NAA, Platform: "netapp"}
			if n := p.NetApp; n != nil { // from the topology; Harvest's labels below confirm it and add the node
				v.System, v.Pool, v.Name, v.Node = n.Cluster, n.SVM+"/"+n.Volume, n.LUN, n.Node
			}
			out = append(out, v)
		}
	}
	if len(pfVol) > 0 {
		vs := fmt.Sprintf("{system=~%s,volume=~%s}", metricRE(uniq(pfSys)), metricRE(uniq(pfVol)))
		vk := func(l map[string]string) string { return l["system"] + "/" + l["volume"] }
		var w, wn, r, io map[string]float64
		loads := []func(){
			func() {
				w = try("max by (system, volume) (avg_over_time(sanset_powerflex_volume_write_latency_ms"+vs+"[15m]))", vk)
			},
			func() {
				r = try("max by (system, volume) (avg_over_time(sanset_powerflex_volume_read_latency_ms"+vs+"[15m]))", vk)
			},
			func() {
				io = try("sum by (system, volume) (avg_over_time({__name__=~\"sanset_powerflex_volume_(read|write)_iops\","+strings.TrimPrefix(vs, "{")+"[15m]))", vk)
			}}
		storedPF := st != nil && st.kinds["pflex"]
		if !storedPF {
			loads = append(loads, func() {
				wn = try(norm28("max by (system, volume) (quantile_over_time(0.5, sanset_powerflex_volume_write_latency_ms"+vs+"[28d]))"), vk)
			})
		}
		all(loads...)
		for i := range out {
			if v := &out[i]; v.Platform == "powerflex" {
				id := v.System + "/" + v.Name
				v.Measure, v.Read, v.IOPS = Measure{ptr(w, id), ptr(wn, id)}, ptr(r, id), ptr(io, id)
				if storedPF {
					if n, ok, _ := st.norm("pflex", v.System, v.Name); ok {
						v.Normal = &n
					}
				}
			}
		}
	}
	if len(pmNAAs) > 0 {
		sel := "{naa=~" + metricRE(uniq(pmNAAs)) + "}"
		nk := func(l map[string]string) string { return l["naa"] }
		var w, wn, r, io map[string]float64
		all(
			func() {
				w = try("max by (naa) (avg_over_time(sanset_powermax_device_write_response_time"+sel+"[15m]))", nk)
			},
			func() {
				r = try("max by (naa) (avg_over_time(sanset_powermax_device_read_response_time"+sel+"[15m]))", nk)
			},
			func() { io = try("max by (naa) (avg_over_time(sanset_powermax_device_io_rate"+sel+"[15m]))", nk) },
			func() {
				wn = try(norm28("max by (naa) (quantile_over_time(0.5, sanset_powermax_device_write_response_time"+sel+"[28d]))"), nk)
			})
		kept := out[:0]
		for _, v := range out {
			if v.Platform == "powermax" {
				k := strings.ToLower(v.NAA)
				v.Measure, v.Read, v.IOPS = Measure{ptr(w, k), ptr(wn, k)}, ptr(r, k), ptr(io, k)
				if v.Now == nil && v.IOPS == nil {
					continue // no numbers of its own: its storage group stands for it
				}
			}
			kept = append(kept, v)
		}
		out = kept
	}
	if len(serials) > 0 {
		lsets := lunLabelsBySerial(try, serials, "cluster", "svm", "volume", "lun", "node")
		labels := map[string]bool{}
		for _, l := range lsets {
			labels[l["serial_hex"]+"\x00"+strings.Join([]string{l["cluster"], l["svm"], l["volume"], l["lun"], l["node"]}, "\x00")] = true
		}
		bySerial := map[string][]string{}
		var clusters, svms, vols, luns []string
		for k := range labels {
			f := strings.Split(k, "\x00")
			bySerial[f[0]] = f[1:]
			clusters, svms, vols, luns = append(clusters, f[1]), append(svms, f[2]), append(vols, f[3]), append(luns, f[4])
		}
		if len(luns) > 0 {
			// By cluster too: SVM, volume and LUN names repeat across clusters.
			// Any template's LUN labels (ontaplabels.go).
			ls := naLUNSel(clusters, vols, luns)
			lkey := naLUNKey
			by := "max by (" + naLUNBy + ") "
			var w, wn, r, io map[string]float64
			loads := []func(){
				func() {
					w = try(by+"((avg_over_time(lun_avg_write_latency"+ls+"[15m]) or avg_over_time(lun_average_write_latency"+ls+"[15m]))) / 1000", lkey)
				},
				func() {
					r = try(by+"((avg_over_time(lun_avg_read_latency"+ls+"[15m]) or avg_over_time(lun_average_read_latency"+ls+"[15m]))) / 1000", lkey)
				},
				func() {
					io = try(by+naOps(func(m string) string { return "avg_over_time(" + m + ls + "[15m])" }), lkey)
				}}
			storedNA := st != nil && st.kinds["ontap"]
			if !storedNA {
				loads = append(loads, func() {
					wn = try(norm28(by+"((quantile_over_time(0.5, lun_avg_write_latency"+ls+"[28d]) or quantile_over_time(0.5, lun_average_write_latency"+ls+"[28d]))) / 1000"), lkey)
				})
			}
			all(loads...)
			if storedNA {
				wn = map[string]float64{}
				for k := range labels {
					f := strings.Split(k, "\x00")
					if n, ok, _ := st.norm("ontap", f[1], f[2]+"/"+f[3]); ok {
						wn[naKeyStr(f[1], f[2], f[3], f[4])] = n
					}
				}
			}
			for i := range out {
				v := &out[i]
				f, ok := bySerial[topology.NetAppSerial(v.NAA)]
				if v.Platform != "netapp" || !ok {
					continue
				}
				v.System, v.Pool, v.Name, v.Node = f[0], f[1]+"/"+f[2], f[3], f[4]
				id := naKeyStr(f[0], f[1], f[2], f[3])
				v.Measure, v.Read, v.IOPS = Measure{ptr(w, id), ptr(wn, id)}, ptr(r, id), ptr(io, id)
			}
		}
	}
	if len(nsRows) > 0 {
		f := lunFamilies[0]
		var ks []topology.LUNStatKey
		for _, n := range nsRows {
			ks = append(ks, topology.LUNStatKey{Platform: "netapp", Cluster: n.Cluster, SVM: n.SVM, Volume: n.Volume, LUN: n.LUN})
		}
		got, _ := s.loadFamilyStats(ctx, f, ks) // a failed read leaves the row without numbers
		for i := range out {
			if n := nsRows[out[i].NAA]; n != nil {
				if st, ok := got[naKeyStr(n.Cluster, n.SVM, n.Volume, n.LUN)]; ok {
					out[i].Measure, out[i].Read, out[i].IOPS = Measure{st.Write, st.WriteNormal}, st.Read, st.IOPS
				}
			}
		}
	}
	return out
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

// Cause is one root cause on Home (rootcause.go): slow storage grouped by
// what is behind it, or the host side of slow VMs.
type Cause struct {
	Key  string
	Kind string // director | writepend | srdf | array | group | pool | aggr | fabric | fi | host
	// Platform: powermax | powerflex | netapp | fabric; "" for the host side.
	Platform string `json:",omitempty"`
	// Array: PowerMax array, PowerFlex system or ONTAP cluster. Group: the
	// storage group (group), RDF group (srdf), pool (pool), aggregate (aggr)
	// or the port cause (fabric: slow-drain | over-utilization).
	Array      string
	Group      string
	Host       string
	Measure             // the worst member's write latency now and its normal
	Busy       *float64 `json:",omitempty"` // director: the busiest director's % busy
	Items      []string `json:",omitempty"` // director: the busy directors, busiest first
	Rebuilding bool     `json:",omitempty"` // pool: rebuilding now
	Pending    *float64 `json:",omitempty"` // writepend: the array's cache write pending, %
	RDFTime    *float64 `json:",omitempty"` // srdf: SRDF/S write time now, ms
	Remote     string   `json:",omitempty"` // srdf: the remote array
	Members    []string `json:",omitempty"` // slow groups, volumes or ports, worst first (at most 50)
	Objects    int      `json:",omitempty"` // how many slow groups, volumes or ports
	Hosts      int      `json:",omitempty"` // fabric: hosts behind the ports
	VMsOn      int      `json:",omitempty"` // VMs on it (topology): counted without Aria
	VMs        []string // slow VMs (vc/name), slowest first, at most 12
	Count      int      // slow VMs under this cause
	// Triage: acknowledged, assigned, snoozed or in maintenance (triage.go);
	// set per answer, never in the cached estate.
	Triage *TriageState `json:",omitempty"`
	// byVC: slow VMs under this cause per vCenter, so a site's view counts
	// only its own (a fabric or host-side cause spans sites).
	byVC map[string]int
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
	Busy       *float64 `json:",omitempty"` // its busiest FE director, % busy
	// Cause: director (front end saturated), writepend (cache near its
	// write-pending limit), srdf (SRDF/S write time), array or group (slow
	// groups of their own), "" (nothing slow).
	Cause string `json:",omitempty"`
	// NoNumbers: an array in the topology with no storage group latency
	// now (its Unisphere lacks the field, or the array answers nothing):
	// listed and counted, not dropped (Home said "18 PowerMax" for 24).
	NoNumbers bool `json:",omitempty"`

	worstSlow bool // Worst is a slow group
}

// worseGroup says whether a storage group (slow or not, its ratio to normal
// and latency now) is worse than the array's worst so far: a slow group
// first, then the higher ratio, then, at the same ratio (no normal known yet,
// as in the first weeks), the higher latency. Map order must not pick it.
func worseGroup(slow bool, ratio, now float64, a *ArrayHealth) bool {
	if a.WorstNow == nil {
		return true
	}
	if slow != a.worstSlow {
		return slow
	}
	if ratio != a.Ratio {
		return ratio > a.Ratio
	}
	return now > *a.WorstNow
}

// Estate is the estate-wide health the home page and lists show.
type Estate struct {
	SlowMs, SlowRatio float64
	Slow              []SlowVM // slowest first, at most 200
	SlowTotal         int
	SlowOutside       int `json:",omitempty"` // slow in Aria, not in the vCenter exports (not in SlowTotal)
	Causes            []Cause
	Arrays            []ArrayHealth
	Groups            []GroupHealth // slow storage groups, worst first; at most estateGroupsMax sent
	Errors            []string
	At                time.Time
	// Counts before the cut: on a bad day thousands of VMs are slow on
	// hundreds of hosts, each host a cause of its own.
	CausesTotal, GroupsTotal int
	// Host-side causes (no slow storage group on the path) over all causes:
	// how many hosts and how many slow VMs on them.
	HostSideHosts, HostSideVMs int

	// Slow VM numbers while Aria is down: VMsAsOf when they are the last
	// known ones (from that time), VMsUnknown when there are none to keep.
	VMsAsOf    *time.Time `json:",omitempty"`
	VMsUnknown bool       `json:",omitempty"`
	// ArraysAsOf: PowerMax arrays whose Unisphere is late, and its last
	// answer. Their groups, directors and causes are its last numbers.
	ArraysAsOf map[string]time.Time `json:",omitempty"`
	// StaleVCs: only these vCenters' VMs are "as of" or unknown (their Aria
	// is down); empty while VMsAsOf or VMsUnknown is set means every VM.
	StaleVCs []string `json:",omitempty"`
	// StorageCauses counts the causes that are not the host side (before the cut).
	StorageCauses int

	// ArraysUnread: the site has arrays (configured or in the topology), but no
	// PowerMax group, PowerFlex volume or ONTAP volume has a latency reading
	// in the window (the first minutes after a start, before the first array
	// pull lands). Home then says the array metrics are not in yet, never
	// "0 slow" in green. The cached answer is kept briefly (cache.thin).
	ArraysUnread bool `json:",omitempty"`
	// ArraysNotIn names the array platforms the site has (PowerMax,
	// PowerFlex, NetApp) with no latency reading yet: until each is in, the
	// storage numbers leave it out, so Storage is not green.
	ArraysNotIn []string `json:",omitempty"`

	// SlowCapped: more VMs were over the latency floor than were checked
	// against a live normal (no stored VM baselines yet): SlowTotal is a floor.
	SlowCapped bool `json:",omitempty"`

	slowKeys []string // vc/name of every slow VM (Slow keeps the first 200)
	// vmCause: the root cause of every slow VM (Slow names only the first
	// 200), so the slow list cut to one cause finds all of its VMs.
	vmCause map[string]string
	// objCause: every slow storage object under a root cause (rcOut.objCause),
	// so "off normal" outside the open problems leaves all of them out, not
	// only the first causeMembersMax a cause names.
	objCause map[string]string
	// slowByVC: slow VMs per vCenter (all of them, not only the listed 200),
	// for a site's SlowTotal.
	slowByVC map[string]int
}

// What /api/estate sends at most (every page polls it each minute). The
// cached Estate keeps every slow group: the LUN list's slow filter needs them.
const (
	estateCausesMax = 300
	estateGroupsMax = 2000
)

// cut returns a copy of e (cached and shared) with at most estateCausesMax
// causes, the biggest, plus any a listed slow VM points to, and at most
// estateGroupsMax slow groups.
func (e *Estate) cut() *Estate {
	out := *e
	out.CausesTotal, out.GroupsTotal = len(e.Causes), len(e.Groups)
	for _, c := range e.Causes {
		if c.Kind == "host" {
			out.HostSideHosts++
			out.HostSideVMs += c.Count
		} else {
			out.StorageCauses++
		}
	}
	if len(e.Groups) > estateGroupsMax {
		out.Groups = e.Groups[:estateGroupsMax]
	}
	if len(e.Causes) > estateCausesMax {
		need := map[string]bool{}
		for _, v := range e.Slow {
			need[v.Cause] = true
		}
		out.Causes = make([]Cause, 0, estateCausesMax+len(need))
		for i, c := range e.Causes { // already in rank order
			if i < estateCausesMax || need[c.Key] {
				out.Causes = append(out.Causes, c)
			}
		}
	}
	return &out
}

func (s *Server) estate(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	e, err := s.estateFor(ref.Snap, false)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	site, err := siteParam(w, r, ref.Snap)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if site != "" { // one data center (docs/sites.md)
		e = estateAt(r.Context(), ref.Snap, e, site)
	}
	out := e.cut()
	out.Causes = s.markCauses(out.Causes, time.Now())
	writeJSON(w, out)
}

// estateFor is the cached estate. The key holds which sources are stale, so
// the answer is rebuilt as soon as a source stops or comes back (not a
// minute, or a stale-served refresh, later).
//
// fresh: called from another cached answer's load (health scores, apps),
// which must not be rebuilt from a stale estate (see getFresh).
func (s *Server) estateFor(t *topology.Snapshot, fresh bool) (*Estate, error) {
	get := s.estateCache.get
	if fresh {
		get = s.estateCache.getFresh
	}
	return get("estate|"+s.freshSig(), held(s.Snaps, t, func() (*Estate, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadEstate(ctx, t)
	}))
}

// freshSig names the stale sources ("" when all are fresh or ages are unknown).
func (s *Server) freshSig() string {
	if s.Metrics == nil {
		return ""
	}
	f, err := s.loadFreshness()
	if err != nil {
		return ""
	}
	var names []string
	for _, a := range f.Sources {
		if a.Stale {
			names = append(names, a.Type+"/"+a.Name)
		}
		for _, vc := range slices.Sorted(maps.Keys(a.LateVCs)) {
			names = append(names, a.Type+"/"+a.Name+"/"+vc)
		}
	}
	return strings.Join(names, ",")
}

// ariaDown reports whether the Aria that covers vCenter vc is stale ("":
// any Aria) and, if so, the oldest last success among the stale ones
// (zero when never).
func (s *Server) ariaDown(vc string) (bool, time.Time) {
	as := s.ariaStaleNow()
	if vc == "" {
		return as.down(), as.since
	}
	if at, ok := as.vcs[vc]; ok {
		return true, at
	}
	return as.covers(vc), as.since
}

// lateWindow is how far back a late Unisphere's last numbers are kept.
const lateWindow = "24h"

// lateArrays is the PowerMax arrays whose Unisphere is stale, with its last
// answer (zero when never).
func (s *Server) lateArrays() map[string]time.Time {
	f, err := s.loadFreshness()
	if err != nil {
		return nil
	}
	late := map[string]*int64{}
	for _, a := range f.Sources {
		if a.Type == config.TypeUnisphere && a.Stale {
			late[a.Name] = a.LastSuccess
		}
	}
	out := map[string]time.Time{}
	for arr, src := range f.Arrays {
		if _, streams := f.Streams[arr]; streams {
			continue // its own stream is fresh: its numbers are not late
		}
		if at, ok := late[src]; ok {
			out[arr] = time.Time{}
			if at != nil {
				out[arr] = time.Unix(*at, 0)
			}
		}
	}
	return out
}

// keepLate fills the late arrays' storage groups and directors missing
// from the 15-minute reads with their last value in lateWindow. It returns
// the arrays marked "as of" (those with a last answer).
func (s *Server) keepLate(ctx context.Context, late map[string]time.Time, gNow, gIOPS, dirBusy map[string]float64) map[string]time.Time {
	arrs := make([]string, 0, len(late))
	for a := range late {
		arrs = append(arrs, a)
	}
	sel := "{array=~" + metricRE(uniq(arrs)) + "}"
	key := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
	var last [3]map[string]float64
	parallel(
		func() {
			last[0], _ = s.instant(ctx, "max by (array, id) (last_over_time(sanset_powermax_storage_group_write_response_time"+sel+"["+lateWindow+"]))", key)
		},
		func() {
			last[1], _ = s.instant(ctx, "max by (array, id) (last_over_time(sanset_powermax_storage_group_host_ios"+sel+"["+lateWindow+"]))", key)
		},
		func() {
			last[2], _ = s.instant(ctx, "max by (array, id) (last_over_time(sanset_powermax_fe_director_percent_busy"+sel+"["+lateWindow+"]))", key)
		})
	for i, dst := range []map[string]float64{gNow, gIOPS, dirBusy} {
		if dst == nil {
			continue
		}
		for k, v := range last[i] {
			if _, ok := dst[k]; !ok {
				dst[k] = v
			}
		}
	}
	out := map[string]time.Time{}
	for a, at := range late {
		if !at.IsZero() {
			out[a] = at
		}
	}
	return out
}

// lastSlowVMs is the last slow VM set read while Aria was fresh: while it is
// down Home keeps these, marked "as of", rather than show 0 slow.
type lastSlowVMs struct {
	at  time.Time
	now map[string]float64 // VM key -> write latency, ms
}

// arrayReadings is one array platform: whether the site has it, and its
// objects' latency now.
type arrayReadings struct {
	name string
	has  bool
	now  map[string]float64
}

// arraysNotIn names the platforms the site has whose objects have no
// latency reading yet; all is true when that is every one of them.
func arraysNotIn(ps []arrayReadings) (notIn []string, all bool) {
	has := 0
	for _, p := range ps {
		if !p.has {
			continue
		}
		has++
		if len(p.now) == 0 {
			notIn = append(notIn, p.name)
		}
	}
	return notIn, has > 0 && len(notIn) == has
}

// addNoNumbers lists the PowerMax arrays of the topology that have no
// storage group latency now (a missing metric field on their Unisphere, a
// broken array): NoNumbers, with what IOPS they do have. An array is never
// dropped from Home for a missing metric.
func addNoNumbers(arrays map[string]*ArrayHealth, known map[string]string, gIOPS map[string]float64) {
	var iops map[string]float64
	for arr := range known {
		if arr == "" || arrays[arr] != nil {
			continue
		}
		if iops == nil {
			iops = map[string]float64{}
			for k, v := range gIOPS {
				g, _, _ := strings.Cut(k, "/")
				iops[g] += v
			}
		}
		arrays[arr] = &ArrayHealth{Array: arr, NoNumbers: true, IOPS: iops[arr]}
	}
}

func (s *Server) loadEstate(ctx context.Context, t *topology.Snapshot) (*Estate, error) {
	e := &Estate{SlowMs: lim().SlowMs, SlowRatio: lim().SlowRatio, At: time.Now()}
	gkey := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
	two := func(a, b string) func(map[string]string) string {
		return func(l map[string]string) string { return l[a] + "/" + l[b] }
	}
	var gNow, gIOPS, dirBusy, rebuild, naNow map[string]float64
	var stored map[string]float64
	pfNow, pfPool := map[string]float64{}, map[string]string{}
	var ports map[topology.GroupKey][]string
	var dm *topology.DeviceMap
	var cong *congestionResp
	var gErr, storedErr, iopsErr, dmErr, ssErr error
	var ss *slowSet
	var soft [9]error
	var gRead, wp, rdfs map[string]float64
	sync := map[string]rdfSync{}
	var fis fiBad
	var hostFIs map[string][]string
	var pmaxArrays map[string]string // every PowerMax array of the topology -> its Unisphere
	parallel(
		func() {
			if so, err := t.SourceObjects(ctx); err == nil {
				pmaxArrays = so.Arrays
			}
		},
		func() { // UCS fabric interconnects (fihome.go); best effort
			if hostFIs, _ = t.HostFIs(ctx); len(hostFIs) > 0 {
				fis, _ = s.badFIs(ctx, t)
			}
		},
		func() {
			gNow, gErr = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time[15m]))", gkey)
		},
		// Normals: the collector's stored baselines (the ones Insights and
		// Health read), else live; both only for objects old enough to have one.
		func() { stored, storedErr = s.storedNormals(ctx) },
		func() { ss, ssErr = s.slowFor(t, true) },
		func() {
			gIOPS, iopsErr = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios[15m]))", gkey)
		},
		func() {
			dirBusy, soft[0] = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_fe_director_percent_busy[15m]))", gkey)
		},
		func() {
			var m map[string]float64
			m, soft[1] = s.instant(ctx, "max by (system, pool, volume) (avg_over_time(sanset_powerflex_volume_write_latency_ms[15m]))", func(l map[string]string) string {
				return l["system"] + "/" + l["volume"] + "\x00" + l["pool"]
			})
			for k, v := range m {
				k, pool, _ := strings.Cut(k, "\x00")
				pfNow[k], pfPool[k] = v, pool
			}
		},
		func() {
			rebuild, soft[2] = s.instant(ctx, "max by (system, pool) (avg_over_time(sanset_powerflex_pool_rebuild_bytes_per_second[15m]))", two("system", "pool"))
		},
		func() {
			naNow, soft[3] = s.instant(ctx, baseFamilies[2].nowQuery(), func(l map[string]string) string {
				return l["cluster"] + "/" + l["svm"] + "/" + l["volume"]
			})
		},
		func() {
			ports, _ = t.GroupPorts(ctx)
			dm, dmErr = t.DeviceMap(ctx)
		},
		// Write-only slowness (writepend.go): one cheap instant query each.
		func() {
			gRead, soft[5] = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_read_response_time[15m]))", gkey)
		},
		func() {
			wp, soft[6] = s.instant(ctx, "max by (array) (avg_over_time(sanset_powermax_array_percent_cache_wp[15m]))", func(l map[string]string) string { return l["array"] })
		},
		func() {
			var m map[string]float64
			m, soft[7] = s.instant(ctx, "max by (array, sg, rdf_group, remote_array, mode) (last_over_time(sanset_powermax_srdf_state[2h]))", func(l map[string]string) string {
				if !syncMode(l["mode"]) {
					return ""
				}
				return l["array"] + "/" + l["sg"] + "\x00" + l["rdf_group"] + "\x00" + l["remote_array"]
			})
			for k := range m {
				if k == "" {
					continue
				}
				g, rest, _ := strings.Cut(k, "\x00")
				rg, remote, _ := strings.Cut(rest, "\x00")
				if x, ok := sync[g]; !ok || rg < x.Group {
					sync[g] = rdfSync{rg, remote}
				}
			}
		},
		func() {
			rdfs, soft[8] = s.instant(ctx, "max by (array, rdf_group) (avg_over_time(sanset_powermax_rdfs_response_time[15m]))", two("array", "rdf_group"))
		},
		func() {
			sha, _ := s.Snaps.Info()
			cong, soft[4] = s.congCache.getFresh(sha, func() (*congestionResp, error) {
				c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				return s.loadCongestion(c, t)
			})
		},
	)
	if gErr != nil {
		return nil, gErr
	}
	if dmErr != nil {
		return nil, dmErr
	}
	for i, err := range append([]error{storedErr, iopsErr}, soft[:]...) {
		if err != nil {
			e.Errors = append(e.Errors, []string{"normals", "storage group IOPS", "FE directors", "PowerFlex latency", "PowerFlex rebuild", "NetApp latency", "congestion",
				"storage group reads", "write pending", "SRDF state", "SRDF/S write time"}[i]+": "+err.Error())
		}
	}
	// A late Unisphere: its arrays keep their last numbers, marked "as of".
	if late := s.lateArrays(); len(late) > 0 {
		e.ArraysAsOf = s.keepLate(ctx, late, gNow, gIOPS, dirBusy)
	}
	pr := s.present(t)
	e.ArraysNotIn, e.ArraysUnread = arraysNotIn([]arrayReadings{{"PowerMax", pr.PowerMax, gNow}, {"PowerFlex", pr.PowerFlex, pfNow}, {"NetApp", pr.NetApp, naNow}})
	// Stored normals by family; without them, live for PowerMax groups.
	gNorm, pfNorm, naNorm := map[string]float64{}, map[string]float64{}, map[string]float64{}
	for k, v := range stored {
		kind, rest, _ := strings.Cut(k, "\x00")
		sys, id, _ := strings.Cut(rest, "\x00")
		switch kind {
		case "sg":
			gNorm[sys+"/"+id] = v
		case "pflex":
			pfNorm[sys+"/"+id] = v
		case "ontap":
			naNorm[sys+"/"+id] = v
		}
	}
	if len(gNorm) == 0 {
		if m, err := s.groupNormals(ctx); err == nil {
			gNorm = m
		} else {
			e.Errors = append(e.Errors, err.Error())
		}
	}
	slowGroup := func(k string) bool { return slowIn(gNow, gNorm, k) }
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
		slow := slowGroup(k)
		if worseGroup(slow, ratio, now, a) {
			v := now
			a.Ratio, a.Worst, a.WorstNow, a.worstSlow = ratio, g, &v, slow
		}
		if slow {
			a.SlowGroups++
			e.Groups = append(e.Groups, GroupHealth{Array: arr, Name: g, Measure: Measure{ptr(gNow, k), ptr(gNorm, k)}, IOPS: ptr(gIOPS, k)})
		}
	}
	// Nothing read from any array yet (a cold start): Home says so once
	// (ArraysUnread) instead of listing every array without numbers.
	if !e.ArraysUnread {
		addNoNumbers(arrays, pmaxArrays, gIOPS)
	}
	for k, b := range dirBusy {
		arr, _, _ := strings.Cut(k, "/")
		if a := arrays[arr]; a != nil && (a.Busy == nil || b > *a.Busy) {
			v := round2(b)
			a.Busy = &v
		}
	}
	sort.Slice(e.Groups, func(i, j int) bool { return *e.Groups[i].Now > *e.Groups[j].Now })

	// Slow VMs: the set the slow-VM list shows too (slowvms.go).
	if ssErr != nil {
		return nil, ssErr
	}
	slow, vNow, vNorm := ss.slow, ss.vNow, ss.vNorm
	e.SlowTotal, e.SlowCapped, e.SlowOutside = len(slow), ss.capped, ss.outside
	e.slowByVC = map[string]int{}
	for _, k := range slow {
		vc, _ := splitVMKey(k)
		e.slowByVC[vc]++
	}
	e.VMsAsOf, e.VMsUnknown, e.StaleVCs = ss.asOf, ss.unknown, ss.staleVCs

	in := rcIn{dm: dm, gNow: gNow, gNorm: gNorm, ports: ports, dirBusy: dirBusy, pfNow: pfNow, pfNorm: pfNorm, pfPool: pfPool,
		rebuild: rebuild, naNow: naNow, naNorm: naNorm, slow: slow, dirBad: lim().DirBusyBad,
		gRead: gRead, wp: wp, sync: sync, rdfs: rdfs, fiBad: fis, hostFIs: hostFIs}
	if cong != nil {
		in.culprits = cong.Ports
	}
	rc := rootCauses(in)
	e.objCause = rc.objCause
	e.vmCause = rc.vmCause
	for arr, kind := range rc.arrays {
		if a := arrays[arr]; a != nil {
			a.Cause = kind
		}
	}
	for _, a := range arrays {
		e.Arrays = append(e.Arrays, *a)
	}
	sort.Slice(e.Arrays, func(i, j int) bool { return e.Arrays[i].IOPS > e.Arrays[j].IOPS })
	for _, v := range dm.VMs {
		ref := vmKey(v.VC, v.Name)
		ck, ok := rc.vmCause[ref]
		if !ok {
			continue
		}
		e.slowKeys = append(e.slowKeys, ref)
		e.Slow = append(e.Slow, SlowVM{VC: v.VC, Name: v.Name, Cluster: v.Cluster, Host: v.Host, Datastore: v.Datastore, Fabrics: v.Fabrics,
			Measure: Measure{ptr(vNow, ref), ptr(vNorm, ref)}, Cause: ck})
	}
	sort.Slice(e.Slow, func(i, j int) bool {
		a, b := e.Slow[i], e.Slow[j]
		return *a.Now > *b.Now || *a.Now == *b.Now && a.VC+"/"+a.Name < b.VC+"/"+b.Name
	})
	for _, c := range rc.causes {
		e.Causes = append(e.Causes, *c)
	}
	slices.SortFunc(e.Causes, causeOrder)
	// A simulated game's practice view: its VMs and cause first, before the cut (gameday_focus.go).
	s.game.focusSlow(e, slow, func(k string) (SlowVM, bool) {
		for _, v := range dm.VMs {
			if vmKey(v.VC, v.Name) == k {
				return SlowVM{VC: v.VC, Name: v.Name, Cluster: v.Cluster, Host: v.Host, Datastore: v.Datastore, Fabrics: v.Fabrics,
					Measure: Measure{ptr(vNow, k), ptr(vNorm, k)}}, true
			}
		}
		return SlowVM{}, false
	})
	if len(e.Slow) > 200 {
		e.Slow = e.Slow[:200]
	}
	return e, nil
}

// VMStat is one VM's latency now and its last 24 hours, for list rows.
type VMStat struct {
	Write *float64
	Read  *float64 // read latency now, ms
	IOPS  *float64
	// The read/write split of IOPS and the throughput (VM list, VM page), from
	// Aria's per-VM disk numbers: IOPS per second, Bps bytes per second (decimal
	// units when shown). nil: not known, never 0 for unknown.
	ReadIOPS  *float64 `json:",omitempty"`
	WriteIOPS *float64 `json:",omitempty"`
	ReadBps   *float64 `json:",omitempty"`
	WriteBps  *float64 `json:",omitempty"`
	Bps       *float64 `json:",omitempty"` // read + write
	// The highest of the same window next to the average (docs/sources.md,
	// "Peaks"). The kind says what a max is, so an average is never called a
	// peak: "peak" Aria's worst 20 s of a 5-minute cycle, "avg5" the highest
	// 5-minute average (this Aria keeps no peaks), "array" the highest of the
	// array's own samples (Harvest, every 1 or 5 minutes), "array5" the
	// highest 5-minute sample (PowerMax, PowerFlex). A total adds the read
	// and write maxima (each side's own highest point).
	IOPSMax      *float64  `json:",omitempty"`
	ReadIOPSMax  *float64  `json:",omitempty"`
	WriteIOPSMax *float64  `json:",omitempty"`
	BpsMax       *float64  `json:",omitempty"`
	ReadBpsMax   *float64  `json:",omitempty"`
	WriteBpsMax  *float64  `json:",omitempty"`
	IOPSMaxKind  string    `json:",omitempty"`
	BpsMaxKind   string    `json:",omitempty"`
	Spark        []float64 // write latency, 48 half-hour points (NaN-free: missing = -1)
	// WriteNormal and ReadNormal are the 4-week median latencies (ms), the
	// same baseline as the slow-VM causes; omitted when unknown.
	WriteNormal *float64 `json:",omitempty"`
	ReadNormal  *float64 `json:",omitempty"`
	// NormalUnreadable: the 28-day normal could not be read (the answer is
	// not cached), so "no normal" here is not "no history".
	NormalUnreadable bool `json:",omitempty"`
	IOMix                 // storage groups only: I/O size and read share
	// Scope (LUN list, /api/lunstats): "lun" when the numbers are the LUN's
	// own, "group" when they are its PowerMax storage group's.
	Scope string `json:",omitempty"`
	// Display-ready (rowstats.go), so a list cell only draws: the colour of write
	// and read now, the normal write is held against (Normal: the 4-week
	// WriteNormal, NormalDays 28, else the 24 h median, NormalDays 1) and Line,
	// the SVG path of Spark in a 96 x 22 box.
	WState     string   `json:",omitempty"`
	RState     string   `json:",omitempty"`
	Normal     *float64 `json:",omitempty"`
	NormalDays int      `json:",omitempty"`
	Line       string   `json:",omitempty"`
}

// scaled is *p times f, nil for nil: a rate in another unit, "not known" kept.
func scaled(p *float64, f float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p * f
	return &v
}

// sumPtr adds the numbers that are known; nil when neither is.
func sumPtr(a, b *float64) *float64 {
	if a == nil && b == nil {
		return nil
	}
	var v float64
	if a != nil {
		v += *a
	}
	if b != nil {
		v += *b
	}
	return &v
}

func (s *Server) vmStats(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	// ?vm=vc/name (a bare name is taken as "/name": answered only when the
	// name is unique). The answer is keyed by what was asked.
	asked := uniq(r.URL.Query()["vm"])
	if len(asked) > 200 {
		asked = asked[:200]
	}
	if len(asked) == 0 {
		writeJSON(w, map[string]*VMStat{})
		return
	}
	// Every list page asks this for its 100 rows: seven VictoriaMetrics reads,
	// two of them 28-day medians. Everyone opening the VM list asks for the
	// same rows, so identical asks share one load and the answer is kept a
	// minute (served stale while it reloads, as every cached answer), the
	// load rule for on-demand reads. Colours are worked out per request
	// (dress), so a settings change shows at once.
	key := slices.Clone(asked)
	slices.Sort(key)
	sha, _ := s.Snaps.Info()
	raw, err := s.vmStatsCache.get(sha+"|"+strings.Join(key, "\x00"), func() (map[string]VMStat, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return s.loadVMStats(ctx, asked)
	})
	if err != nil && !errors.Is(err, errPartialStats) {
		code := http.StatusBadGateway
		if errors.Is(err, errNoSnapshot) {
			code = http.StatusServiceUnavailable
		}
		writeErr(w, code, err)
		return
	}
	out := make(map[string]*VMStat, len(asked))
	for _, a := range asked {
		st := VMStat{}
		if v, ok := raw[a]; ok {
			st = v
		}
		out[a] = &st
	}
	dressAll(out, r)
	writeJSON(w, out)
}

// errPartialStats: some of vmStats' reads failed. The answer is still shown
// (those numbers left out) but not cached, so the next ask tries again.
var errPartialStats = errors.New("some VM numbers could not be read")

// errNoSnapshot: no topology snapshot loaded yet.
var errNoSnapshot = errors.New("no topology snapshot loaded")

// loadVMStats reads the numbers vmStats shows for the asked VMs, undressed.
func (s *Server) loadVMStats(ctx context.Context, asked []string) (map[string]VMStat, error) {
	out := map[string]VMStat{}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errNoSnapshot, err)
	}
	vi := s.vmNameIndex(ref.Snap)
	ref.Release()
	keyOf := map[string]string{} // VM key -> asked
	var keys []string
	for _, a := range asked {
		k := a
		if !strings.Contains(a, "/") {
			k = vi.resolve(vmKey("", a))
		}
		if k != "" {
			keyOf[k] = a
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return out, nil
	}
	sel := vi.sel(keys)
	end := time.Now().Truncate(time.Minute)
	// Seven independent reads: run them side by side.
	var (
		ser             []Series
		now, rd, wi, ri map[string]float64
		wn, rn          map[string]float64
		wk, rk          map[string]float64
		eNow, eRd       error
		err1, err2      error
		eWn, eRn        error
		eWk, eRk        error
		ioMax, kbMax    vmMax
		eIoMax, eKbMax  error
	)
	parallel(
		func() {
			ser, err = s.Metrics.QueryRange(ctx, "max by (vc, vm) (avg_over_time(sanset_vm_write_latency_ms"+sel+"[30m]))", end.Add(-24*time.Hour), end, 30*time.Minute)
		},
		func() {
			now, eNow = s.instant(ctx, "max by (vc, vm) (avg_over_time(sanset_vm_write_latency_ms"+sel+"[15m]))", vmKeyOf)
		},
		func() {
			rd, eRd = s.instant(ctx, "max by (vc, vm) (avg_over_time(sanset_vm_read_latency_ms"+sel+"[15m]))", vmKeyOf)
		},
		func() {
			wi, err1 = s.instant(ctx, "max by (vc, vm) (avg_over_time(sanset_vm_write_iops"+sel+"[15m]))", vmKeyOf)
		},
		func() {
			ri, err2 = s.instant(ctx, "max by (vc, vm) (avg_over_time(sanset_vm_read_iops"+sel+"[15m]))", vmKeyOf)
		},
		func() {
			wk, eWk = s.instant(ctx, "max by (vc, vm) (avg_over_time(sanset_vm_write_kbps"+sel+"[15m]))", vmKeyOf)
		},
		func() {
			rk, eRk = s.instant(ctx, "max by (vc, vm) (avg_over_time(sanset_vm_read_kbps"+sel+"[15m]))", vmKeyOf)
		},
		// The highest of the 15 minutes (loadmax.go): Aria's peaks, else the highest 5-minute average.
		func() { ioMax, eIoMax = s.loadVMMax(ctx, vmIOPSSides, sel, 1) },
		func() { kbMax, eKbMax = s.loadVMMax(ctx, vmKBpsSides, sel, vmKBpsBytes) },
		// Normals: a failed read leaves them out and marks the answer partial (not cached).
		func() {
			wn, eWn = s.instant(ctx, norm28("max by (vc, vm) (quantile_over_time(0.5, sanset_vm_write_latency_ms"+sel+"[28d]))"), vmKeyOf)
		},
		func() {
			rn, eRn = s.instant(ctx, norm28("max by (vc, vm) (quantile_over_time(0.5, sanset_vm_read_latency_ms"+sel+"[28d]))"), vmKeyOf)
		},
	)
	if err != nil {
		return nil, err
	}
	// Sparklines: a series with its vCenter wins over one matched by name.
	exact := map[string]bool{}
	for _, x := range ser {
		if x.Labels["vc"] != "" {
			exact[vmKeyOf(x.Labels)] = true
		}
	}
	for _, x := range ser {
		k := vi.resolve(vmKeyOf(x.Labels))
		if k == "" || (x.Labels["vc"] == "" && exact[k]) {
			continue
		}
		a, ok := keyOf[k]
		if !ok {
			continue
		}
		st := out[a]
		for _, p := range x.Points {
			st.Spark = append(st.Spark, p[1])
		}
		out[a] = st
	}
	now, rd, wi, ri, wn, rn = vi.canon(now), vi.canon(rd), vi.canon(wi), vi.canon(ri), vi.canon(wn), vi.canon(rn)
	wk, rk = vi.canon(wk), vi.canon(rk)
	ioMax, kbMax = ioMax.canon(vi), kbMax.canon(vi)
	for k, a := range keyOf {
		st := out[a]
		if eNow == nil {
			st.Write = ptr(now, k)
		}
		if eRd == nil {
			st.Read = ptr(rd, k)
		}
		st.WriteNormal, st.ReadNormal = ptr(wn, k), ptr(rn, k)
		st.NormalUnreadable = eWn != nil || eRn != nil
		if err1 == nil && err2 == nil {
			if _, ok := wi[k]; ok {
				v := wi[k] + ri[k]
				st.IOPS = &v
			}
		}
		st.fillLoad(k, wi, ri, wk, rk, err1 == nil && err2 == nil, eWk == nil && eRk == nil)
		if eIoMax == nil {
			ioMax.fill(&st, k, true)
		}
		if eKbMax == nil {
			kbMax.fill(&st, k, false)
		}
		out[a] = st
	}
	if eNow != nil || eRd != nil || err1 != nil || err2 != nil || eWn != nil || eRn != nil || eWk != nil || eRk != nil || eIoMax != nil || eKbMax != nil {
		return out, errPartialStats
	}
	return out, nil
}

// fillLoad sets the read/write IOPS and bytes per second of VM k. A side that
// is missing stays nil, and the total is only set when both sides are known:
// half a total would read as the whole load.
func (st *VMStat) fillLoad(k string, wi, ri, wk, rk map[string]float64, iopsOK, kbOK bool) {
	if iopsOK {
		if v, ok := wi[k]; ok {
			st.WriteIOPS = &v
		}
		if v, ok := ri[k]; ok {
			st.ReadIOPS = &v
		}
	}
	if kbOK {
		if v, ok := wk[k]; ok {
			b := v * vmKBpsBytes
			st.WriteBps = &b
		}
		if v, ok := rk[k]; ok {
			b := v * vmKBpsBytes
			st.ReadBps = &b
		}
		if st.WriteBps != nil && st.ReadBps != nil {
			t := *st.WriteBps + *st.ReadBps
			st.Bps = &t
		}
	}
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
	var asked []string
	for _, k := range keys {
		if _, _, ok := strings.Cut(k, "/"); ok {
			asked = append(asked, k)
		}
	}
	out := make(map[string]*VMStat, len(asked))
	if len(asked) == 0 {
		writeJSON(w, out)
		return
	}
	// Every LUN list, OpenShift and LUN page asks this: nine VictoriaMetrics
	// reads, two of them 28-day medians (0.2-1 s each time). Identical asks
	// share one load kept a minute, as /api/vmstats; colours per request.
	key := slices.Clone(asked)
	slices.Sort(key)
	sha, _ := s.Snaps.Info()
	raw, err := s.grpStatsCache.get(sha+"|"+strings.Join(key, "\x00"), func() (map[string]VMStat, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return s.loadGroupStats(ctx, asked)
	})
	if err != nil && !errors.Is(err, errPartialStats) {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	for _, a := range asked {
		st := raw[a]
		out[a] = &st
	}
	dressAll(out, r)
	writeJSON(w, out)
}

// loadGroupStats reads the numbers groupStats shows for the asked
// array/group keys, undressed. errPartialStats: some numbers are missing.
func (s *Server) loadGroupStats(ctx context.Context, asked []string) (map[string]VMStat, error) {
	out := map[string]*VMStat{}
	var ids []string
	for _, k := range asked {
		_, g, _ := strings.Cut(k, "/")
		out[k] = &VMStat{}
		ids = append(ids, g)
	}
	sel := fmt.Sprintf("{id=~%s}", metricRE(uniq(ids)))
	gk := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
	end := time.Now().Truncate(time.Minute)
	var (
		ser             []Series
		now, rd, io     map[string]float64
		wn, rn          map[string]float64
		gr, gw, gmb     map[string]float64    // host reads and writes per second, MB per second
		mx              [4]map[string]float64 // their maxima: IOs, reads, writes, MB/s
		err, e1, e2, e3 error
		eWn, eRn        error
	)
	parallel(
		func() {
			ser, err = s.Metrics.QueryRange(ctx, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time"+sel+"[30m]))", end.Add(-24*time.Hour), end, 30*time.Minute)
		},
		func() {
			now, e1 = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_write_response_time"+sel+"[15m]))", gk)
		},
		func() {
			rd, e2 = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_read_response_time"+sel+"[15m]))", gk)
		},
		func() {
			io, e3 = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios"+sel+"[15m]))", gk)
		},
		// Reads and writes per second and MB per second: a failed read only leaves them out.
		func() {
			gr, _ = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_reads"+sel+"[15m]))", gk)
		},
		func() {
			gw, _ = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_writes"+sel+"[15m]))", gk)
		},
		func() {
			gmb, _ = s.instant(ctx, "max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_mbs"+sel+"[15m]))", gk)
		},
		// The highest 5-minute sample of the same 15 minutes (loadmax.go): a failed read only leaves it out.
		func() {
			mx[0], _ = s.instant(ctx, "max by (array, id) (max_over_time(sanset_powermax_storage_group_host_ios"+sel+"[15m]))", gk)
		},
		func() {
			mx[1], _ = s.instant(ctx, "max by (array, id) (max_over_time(sanset_powermax_storage_group_host_reads"+sel+"[15m]))", gk)
		},
		func() {
			mx[2], _ = s.instant(ctx, "max by (array, id) (max_over_time(sanset_powermax_storage_group_host_writes"+sel+"[15m]))", gk)
		},
		func() {
			mx[3], _ = s.instant(ctx, "max by (array, id) (max_over_time(sanset_powermax_storage_group_host_mbs"+sel+"[15m]))", gk)
		},
		// Normals (the same 4-week median as the slow-VM causes): a failed read only leaves them out.
		func() {
			wn, eWn = s.instant(ctx, norm28("max by (array, id) (quantile_over_time(0.5, sanset_powermax_storage_group_write_response_time"+sel+"[28d]))"), gk)
		},
		func() {
			rn, eRn = s.instant(ctx, norm28("max by (array, id) (quantile_over_time(0.5, sanset_powermax_storage_group_read_response_time"+sel+"[28d]))"), gk)
		},
	)
	if err != nil {
		return nil, err
	}
	// I/O size and read share: a failed read only leaves them out.
	mix := pmaxMix.load(func(q string, key func(map[string]string) string) map[string]float64 {
		m, _ := s.instant(ctx, q, key)
		return m
	}, "array, id", sel, gk)
	for _, x := range ser {
		if st := out[gk(x.Labels)]; st != nil {
			for _, p := range x.Points {
				st.Spark = append(st.Spark, p[1])
			}
		}
	}
	res := make(map[string]VMStat, len(out))
	for k, st := range out {
		if e1 == nil {
			st.Write = ptr(now, k)
		}
		if e2 == nil {
			st.Read = ptr(rd, k)
		}
		if e3 == nil {
			st.IOPS = ptr(io, k)
		}
		st.WriteNormal, st.ReadNormal = ptr(wn, k), ptr(rn, k)
		st.NormalUnreadable = eWn != nil || eRn != nil
		st.ReadIOPS, st.WriteIOPS = ptr(gr, k), ptr(gw, k)
		st.Bps = scaled(ptr(gmb, k), 1<<20)
		fillArrayMax(st, k, maxArray5, []map[string]float64{mx[0]}, [5]map[string]float64{mx[1], mx[2], nil, nil, mx[3]}, 1<<20)
		st.IOMix = mix(k)
		res[k] = *st
	}
	if e1 != nil || e2 != nil || e3 != nil || eWn != nil || eRn != nil {
		return res, errPartialStats
	}
	return res, nil
}

// offElement is an off-normal object's incident element ("" for kinds that
// have none): sg:array/sg, pfvol:system/volume, navol:cluster/svm/volume.
func offElement(o OffNormal) string {
	switch o.Kind {
	case "sg":
		return "sg:" + o.System + "/" + o.ID
	case "pflex":
		return "pfvol:" + o.System + "/" + o.ID
	case "ontap":
		return "navol:" + o.System + "/" + o.ID
	}
	return ""
}

// coveredSet reports whether a slow storage object (offElement) is already
// under one of the estate's root causes: every one of them, not only the
// members a cause names (at most causeMembersMax).
func (e *Estate) coveredSet() func(el string) bool {
	m := map[string]bool{}
	for k := range e.objCause {
		m[k] = true
	}
	for _, c := range e.Causes {
		switch c.Kind {
		case "director", "writepend", "srdf", "array":
			for _, g := range c.Members {
				m["sg:"+c.Array+"/"+g] = true
			}
		case "group":
			m["sg:"+c.Array+"/"+c.Group] = true
		case "pool":
			for _, v := range c.Members {
				m["pfvol:"+c.Array+"/"+v] = true
			}
		case "aggr":
			for _, v := range c.Members {
				m["navol:"+c.Array+"/"+v] = true
			}
		}
	}
	return func(el string) bool { return m[el] }
}

// outsideCauses is the off-normal objects no root cause covers, in the order
// given, and how many there are.
func outsideCauses(off []OffNormal, e *Estate) ([]OffNormal, int) {
	covered := e.coveredSet()
	var out []OffNormal
	for _, o := range off {
		if el := offElement(o); el != "" && covered(el) {
			continue
		}
		out = append(out, o)
	}
	return out, len(out)
}
