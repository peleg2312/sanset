package api

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// PowerMax inside the array: where in the array the time goes and why
// (docs/diagnosis.md, "PowerMax: inside the array"). Every number is a
// Unisphere metric whose name is in PyU4V 10.5's performance_category_map
// (docs/vendor/powermax-performance.md), stored by the collector as
// sanset_powermax_* (internal/sources/unisphere/deep.go):
//
//	front end   FEDirector QueueDepthUtilization (already read), FEPort AvgIOSize
//	cache       StorageGroup PercentReadHit (or HostReadHits/HostReads), WPCount / MaxWPThreshold;
//	            Array SystemWPEvents, WPCount / SystemMaxWPLimit
//	back end    BEDirector PercentBusy, CompressedReqs / Reqs; DiskGroup ResponseTime;
//	            StorageGroup ReadMissResponseTime, PercentCompressedTracks
//	replication RDFDirector PercentBusy, AvgIOServiceTime; StorageGroup AvgWritePacedDelay (SRDF/A pacing)
//	limit       StorageGroup AvgQOSDelayPerIO (time the host I/O limit adds)
//	workload    StorageGroup VAAIXCopyMB (Storage vMotion, clones)
//	device      sanset_powermax_device_* (unisphere.device_metrics), the group's devices from the topology
//
// diagnose.go calls in at five places, each placed in the order an engineer
// rules things out (comments there and at each function below).

// Limits (Dell publishes none for these; planning figures, docs/diagnosis.md).
const (
	beBusyWarn, beBusyBad   = 55.0, 75.0 // back-end director % busy
	rdfBusyWarn, rdfBusyBad = 60.0, 80.0 // SRDF director % busy
	sgWPWarn, sgWPBad       = 70.0, 90.0 // group write pending, % of its MaxWPThreshold
	wpLimWarn, wpLimBad     = 60.0, 80.0 // array write pending, % of SystemMaxWPLimit
	wpEventsBad             = 10.0       // SystemWPEvents in the worst 5 minutes
	readHitDrop             = 20.0       // points under the normal read hit share = bad
	paceBadMs               = 1.0        // SRDF/A write pacing delay per write
	xcopyBadMB              = 200.0      // VAAI XCOPY, and 5x its normal
	hotDevRatio             = 2.0        // a device this many times the group's latency
	maxGroupDevs            = 300        // devices per group looked at one by one
	compressedShare         = 50.0       // % of back-end requests compressed: compression is the load
)

// pmaxDeep holds the reads; apply turns them into checks.
type pmaxDeep struct {
	hit, hitNorm, miss, missNorm, qos, pace, wp, wpMax, xc, xcNorm, cmp, snaps map[string]float64 // array/sg
	wpEv, wpLim, wpCnt                                                         map[string]float64 // array
	beBusy, beBusyPk, beReq, beCmp                                             map[string]float64 // array/director
	dgRT, dgNorm, dgPk                                                         map[string]float64 // array/disk group
	rdfBusy, rdfSvc                                                            map[string]float64 // array/director
	feKB                                                                       map[string]float64 // array/port
	srpUsed, srpCap                                                            map[string]float64 // array/srp: space (diagnose_arrays.go)
	async, lag                                                                 map[string]float64 // array/sg/rdfg, array/rdfg
	devW, devR                                                                 map[string]float64 // array/device
	devs                                                                       map[topology.GroupKey][]topology.DevSG
	own                                                                        map[string]bool // the VM's NAAs
	arrays                                                                     []string

	// IOPS against the host I/O limit and the busiest device (gd_pmax.go).
	limIOPS, limMBs, sgIOPS, sgMBs map[string]float64 // array/sg
	devIO, devMB                   map[string]float64 // array/device

	dell *dellDiag // the culprits behind a load-driven cause (diagnose_dell_culprit.go)
}

// pmaxDeepQueries starts the reads (diagnose.go, beside the other PowerMax reads).
func (s *Server) pmaxDeepQueries(q *queries, t *topology.Snapshot, d *topology.VMDetail, groups map[[2]string]bool, arrays map[string]bool, fes map[feKey]bool) *pmaxDeep {
	p := &pmaxDeep{own: map[string]bool{}}
	if len(groups) == 0 && len(arrays) == 0 {
		return p
	}
	for _, n := range append([]string{d.DatastoreNAA}, d.RDMs...) {
		p.own[strings.ToLower(n)] = true
	}
	for _, ds := range d.Datastores {
		for _, n := range ds.NAAs {
			p.own[strings.ToLower(n)] = true
		}
	}
	var arr, sgs []string
	var keys []topology.GroupKey
	for k := range groups {
		arr, sgs = append(arr, k[0]), append(sgs, k[1])
		keys = append(keys, topology.GroupKey{Array: k[0], Group: k[1]})
	}
	for a := range arrays {
		arr = append(arr, a)
		p.arrays = append(p.arrays, a)
	}
	sort.Strings(p.arrays)
	arr = uniq(arr)
	as := fmt.Sprintf("{array=~%s}", metricRE(arr))
	ak := func(l map[string]string) string { return l["array"] }
	ik := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
	avg := func(m, sel string) string { return "max by (array, id) (avg_over_time(" + m + sel + "[15m]))" }
	nrm := func(m, sel string) string {
		return norm28("max by (array, id) (quantile_over_time(0.5, " + m + sel + "[28d]))")
	}
	if len(groups) > 0 {
		gs := fmt.Sprintf("{array=~%s,id=~%s}", metricRE(arr), metricRE(uniq(sgs)))
		g := "sanset_powermax_storage_group_"
		q.run(avg(g+"read_hit_percent", gs), ik, &p.hit)
		q.run(nrm(g+"read_hit_percent", gs), ik, &p.hitNorm)
		q.run(avg(g+"read_miss_response_time", gs), ik, &p.miss)
		q.run(nrm(g+"read_miss_response_time", gs), ik, &p.missNorm)
		q.run(avg(g+"qos_delay_per_io", gs), ik, &p.qos)
		q.run(avg(g+"write_paced_delay", gs), ik, &p.pace)
		q.run(avg(g+"wp_count", gs), ik, &p.wp)
		q.run(avg(g+"max_wp_threshold", gs), ik, &p.wpMax)
		q.run(avg(g+"xcopy_mb", gs), ik, &p.xc)
		q.run(nrm(g+"xcopy_mb", gs), ik, &p.xcNorm)
		q.run(avg(g+"compressed_percent", gs), ik, &p.cmp)
		p.limitQueries(q, arr, sgs) // host I/O limit values and the group's IOPS and MB/s (diagnose_pmax_limit.go)
		ss := fmt.Sprintf("{array=~%s,sg=~%s}", metricRE(arr), metricRE(uniq(sgs)))
		q.run("max by (array, sg) (last_over_time(sanset_powermax_sg_snapshots"+ss+"[3h]))", func(l map[string]string) string { return l["array"] + "/" + l["sg"] }, &p.snaps)
		q.run("max by (array, sg, rdf_group, mode) (last_over_time(sanset_powermax_srdf_state"+ss+"[2h]))", func(l map[string]string) string {
			if !strings.Contains(strings.ToLower(l["mode"]), "async") {
				return ""
			}
			return l["array"] + "/" + l["sg"] + "/" + l["rdf_group"]
		}, &p.async)
		q.run("max by (array, rdf_group) (last_over_time(sanset_powermax_srdf_lag_seconds"+as+"[15m]))", func(l map[string]string) string { return l["array"] + "/" + l["rdf_group"] }, &p.lag)
		// The group's devices, one by one, where the collector reads per-device numbers.
		var devIDs []string
		if t != nil {
			if devs, err := t.GroupDevices(q.ctx, keys, maxGroupDevs); err == nil {
				p.devs = devs
				var ids []string
				for _, ds := range devs {
					if len(ds) > maxGroupDevs {
						continue
					}
					for _, x := range ds {
						ids = append(ids, x.DevID)
					}
				}
				if len(ids) > 0 {
					ds := fmt.Sprintf("{array=~%s,device=~%s}", metricRE(arr), metricRE(uniq(ids)))
					dk := func(l map[string]string) string { return l["array"] + "/" + l["device"] }
					q.run("max by (array, device) (avg_over_time(sanset_powermax_device_write_response_time"+ds+"[15m]))", dk, &p.devW)
					q.run("max by (array, device) (avg_over_time(sanset_powermax_device_read_response_time"+ds+"[15m]))", dk, &p.devR)
				}
				devIDs = ids
			}
		}
		// Device IOPS and MB/s (p.devIO, p.devMB), the device and VM that rose
		// most, the group's limit history, the array's top writer (diagnose_dell_culprit.go).
		s.pmaxDellQueries(q, t, p, arr, sgs, devIDs)
	}
	q.run("max by (array) (max_over_time(sanset_powermax_array_system_wp_events"+as+"[15m]))", ak, &p.wpEv)
	pmaxSRPSpaceQueries(q, p, as) // SRP space used (diagnose_arrays.go)
	q.run("max by (array) (avg_over_time(sanset_powermax_array_system_max_wp_limit"+as+"[15m]))", ak, &p.wpLim)
	q.run("max by (array) (avg_over_time(sanset_powermax_array_wp_count"+as+"[15m]))", ak, &p.wpCnt)
	q.run(avg("sanset_powermax_be_director_percent_busy", as), ik, &p.beBusy)
	q.run("max by (array, id) (max_over_time(sanset_powermax_be_director_percent_busy"+as+"[24h]))", ik, &p.beBusyPk)
	q.run(avg("sanset_powermax_be_director_reqs", as), ik, &p.beReq)
	q.run(avg("sanset_powermax_be_director_compressed_reqs", as), ik, &p.beCmp)
	q.run(avg("sanset_powermax_disk_group_response_time", as), ik, &p.dgRT)
	q.run(nrm("sanset_powermax_disk_group_response_time", as), ik, &p.dgNorm)
	q.run("max by (array, id) (max_over_time(sanset_powermax_disk_group_response_time"+as+"[24h]))", ik, &p.dgPk)
	q.run(avg("sanset_powermax_rdf_director_percent_busy", as), ik, &p.rdfBusy)
	q.run(avg("sanset_powermax_rdf_director_io_service_time", as), ik, &p.rdfSvc)
	if len(fes) > 0 {
		var ids []string
		for k := range fes {
			ids = append(ids, k.port)
		}
		q.run(avg("sanset_powermax_fe_port_avg_io_size", fmt.Sprintf("{array=~%s,id=~%s}", metricRE(arr), metricRE(uniq(ids)))), ik, &p.feKB)
	}
	return p
}

// groupOf is the array and group of a group-step item (its link names both).
func groupOf(it *DiagItem) (string, string) {
	return sgOfLink(it.Link)
}

// apply adds the checks to the steps already built and the SRDF directors
// step (diagnose.go, before the hops are kept).
func (p *pmaxDeep) apply(d *Diagnosis, all []DiagHop) []DiagHop {
	if p == nil {
		return all
	}
	if p.dell != nil {
		p.dell.lim, p.dell.sgIOPS = p.limIOPS, p.sgIOPS
		d.dell = p.dell
	}
	var rdfArrays []string
	for i := range all {
		h := &all[i]
		switch h.Key {
		case "group":
			for j := range h.Items {
				it := &h.Items[j]
				a, g := groupOf(it)
				it.Checks = append(it.Checks, p.groupChecks(d, a, g, it)...)
				if findCheck(it, "SRDF/S write time") != nil {
					rdfArrays = append(rdfArrays, a)
				}
				it.Status = worst(it.Checks)
			}
		case "pool":
			for j := range h.Items {
				it := &h.Items[j]
				for _, a := range p.arrays {
					if it.Name == "SRP" && it.Sub == arrayName(a) {
						it.Checks = append(it.Checks, p.cacheChecks(a)...)
						it.Checks = append(it.Checks, p.srpSpaceChecks(a)...) // diagnose_arrays.go
						it.Status = worst(it.Checks)
					}
				}
			}
			for _, a := range p.arrays {
				h.Items = append(h.Items, p.backItems(a)...)
			}
		case "fe":
			for j := range h.Items {
				it := &h.Items[j]
				if !strings.HasPrefix(it.Sub, "front-end port") {
					continue
				}
				for _, a := range p.arrays {
					if it.Sub == "front-end port, "+arrayName(a) {
						if kb := ptr(p.feKB, a+"/"+it.Name); kb != nil {
							it.Checks = append(it.Checks, Check{Label: "Average I/O size", Unit: "KB", Now: kb, State: "ok",
								Note: "all I/O through this port (FEPort AvgIOSize)"})
						}
					}
				}
			}
		}
	}
	if rdf := p.rdfItems(uniq(rdfArrays)); len(rdf) > 0 {
		hop := DiagHop{Key: "pmax-rdf", Layer: "PowerMax SRDF directors", Items: rdf}
		at := len(all)
		for i := range all {
			if all[i].Key == "group" {
				at = i + 1
			}
		}
		all = append(all[:at], append([]DiagHop{hop}, all[at:]...)...)
	}
	return all
}

// groupChecks: where a group's time goes, from its own numbers.
func (p *pmaxDeep) groupChecks(d *Diagnosis, a, g string, it *DiagItem) []Check {
	id := a + "/" + g
	var out []Check
	if hit := ptr(p.hit, id); hit != nil {
		c := Check{Label: "Read cache hits", Unit: "%", Now: hit, Normal: ptr(p.hitNorm, id), State: "ok",
			Note: "share of reads served from cache; a miss waits for the drives"}
		switch n := c.Normal; {
		case n != nil && *hit <= *n-readHitDrop:
			c.State, c.Note = "bad", fmt.Sprintf("%.0f points under its normal: reads miss the cache and go to the drives", *n-*hit)
		case n != nil && *hit <= *n-readHitDrop/2, n == nil && *hit < 40:
			c.State = "warn"
		}
		out = append(out, c)
	}
	if m := ptr(p.miss, id); m != nil {
		c := Check{Label: "Read miss response time", Unit: "ms", Now: m, Normal: ptr(p.missNorm, id),
			Note: "time a read that misses the cache takes from the drives"}
		c.State = ratioCheck(m, c.Normal, 2)
		out = append(out, c)
	}
	if qd := ptr(p.qos, id); qd != nil && *qd > 0 {
		c := Check{Label: "Delay its host I/O limit adds", Unit: "ms", Now: qd, State: "ok", Note: "per I/O (AvgQOSDelayPerIO)"}
		if *qd >= 1 {
			c.State = "warn"
		}
		out = append(out, c)
	}
	if pd := ptr(p.pace, id); pd != nil && *pd > 0 {
		c := Check{Label: "SRDF/A write pacing delay", Unit: "ms", Now: pd, State: "ok", Warn: paceBadMs / 2, Bad: paceBadMs,
			Note: "per write: SRDF/A holds host writes back when it cannot keep up"}
		wr := findCheck(it, "Write response")
		switch {
		case *pd >= paceBadMs && (wr == nil || wr.Now == nil || *pd >= 0.3**wr.Now):
			c.State = "bad"
		case *pd >= paceBadMs/2:
			c.State = "warn"
		}
		out = append(out, c)
	}
	if wp, mx := ptr(p.wp, id), ptr(p.wpMax, id); wp != nil && mx != nil && *mx > 0 {
		pct := min(100, 100**wp / *mx)
		c := limitCheck("Group write pending, of its limit", "%", &pct, nil, sgWPWarn, sgWPBad)
		c.Note = fmt.Sprintf("%.0f of %.0f slots (WPCount of MaxWPThreshold): each device may hold only so much of the cache", *wp, *mx)
		out = append(out, c)
	}
	if xc := ptr(p.xc, id); xc != nil && *xc > 0 {
		c := Check{Label: "VAAI XCOPY (Storage vMotion, clones)", Unit: "MB/s", Now: xc, Normal: ptr(p.xcNorm, id), State: "ok",
			Note: "copies ESXi hands to the array"}
		if *xc >= xcopyBadMB && (c.Normal == nil || *xc >= 5**c.Normal) {
			c.State = "bad"
		}
		out = append(out, c)
	}
	if cp := ptr(p.cmp, id); cp != nil {
		out = append(out, Check{Label: "Compressed data", Unit: "%", Now: cp, State: "ok", Note: "a read miss on compressed data is decompressed too"})
	}
	if n := ptr(p.snaps, id); n != nil && *n > 0 {
		out = append(out, Check{Label: "SnapVX snapshots", Unit: "count", Now: n, State: "ok",
			Note: "writes to snapped data cost extra copy work; Unisphere has no number for it"})
	}
	for k, on := range p.async {
		if on <= 0 || !strings.HasPrefix(k, id+"/") {
			continue
		}
		rg := strings.TrimPrefix(k, id+"/")
		if lag := ptr(p.lag, a+"/"+rg); lag != nil {
			out = append(out, Check{Label: "SRDF/A lag, seconds", Unit: "count", Now: lag, State: "ok",
				Note: "RDF group " + rg + ": how far the remote copy is behind; async does not slow writes"})
		}
	}
	if c, ok := p.hotDevice(d, a, g, it); ok {
		out = append(out, c)
	}
	if c, ok := p.limitCheck(a, g); ok {
		out = append(out, c)
	}
	if c, ok := p.busiestDevice(a, g); ok {
		out = append(out, c)
	}
	return out
}

// hotDevice: the group's slowest device against the group's own latency.
func (p *pmaxDeep) hotDevice(d *Diagnosis, a, g string, it *DiagItem) (Check, bool) {
	devs := p.devs[topology.GroupKey{Array: a, Group: g}]
	if len(devs) < 2 || len(devs) > maxGroupDevs {
		return Check{}, false
	}
	m, kind, label := p.devW, "write", "Write response"
	if d.VM.SlowRead {
		m, kind, label = p.devR, "read", "Read response"
	}
	grp := findCheck(it, label)
	type dv struct {
		id  string
		ms  float64
		own bool
	}
	var all []dv
	for _, x := range devs {
		if v, ok := m[a+"/"+x.DevID]; ok {
			all = append(all, dv{x.DevID, v, p.own[x.NAA]})
		}
	}
	if len(all) < 2 || grp == nil || grp.Now == nil || *grp.Now <= 0 {
		return Check{}, false
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ms > all[j].ms })
	top := all[0]
	c := Check{Label: "Slowest device", Unit: "ms", Now: &top.ms, State: "ok"}
	hot := 0
	for _, x := range all {
		if x.ms >= hotDevRatio**grp.Now && x.ms >= lim().SlowMs {
			hot++
		}
	}
	whose := "not this VM's"
	if top.own {
		whose = "this VM's"
	}
	c.Note = fmt.Sprintf("device %s (%s): %s %s the group's %s", top.id, whose, kind, ratioText(top.ms / *grp.Now), msText(grp.Now))
	if hot > 0 && hot <= max(3, len(all)/5) {
		c.State = "bad"
		if hot > 1 {
			c.Note += fmt.Sprintf("; %d devices over %.0fx", hot, hotDevRatio)
		}
	}
	return c, true
}

// cacheChecks: the array's write-pending limit (beside the existing % of cache).
func (p *pmaxDeep) cacheChecks(a string) []Check {
	var out []Check
	if ev := ptr(p.wpEv, a); ev != nil {
		c := limitCheck("Write-pending limit hits, worst 5 min", "count", ev, nil, 1, wpEventsBad)
		c.Note = "times the array reached its write-pending limit and held host writes back (SystemWPEvents)"
		out = append(out, c)
	}
	// SystemMaxWPLimit is in cache slots like WPCount; a small number would be a percent, not used.
	if cnt, l := ptr(p.wpCnt, a), ptr(p.wpLim, a); cnt != nil && l != nil && *l > 1000 {
		pct := min(100, 100**cnt / *l)
		c := limitCheck("Write pending, of the array's limit", "%", &pct, nil, wpLimWarn, wpLimBad)
		c.Note = "WPCount of SystemMaxWPLimit"
		out = append(out, c)
	}
	return out
}

// backItems: the busiest back-end director and the slowest disk group of an array.
func (p *pmaxDeep) backItems(a string) []DiagItem {
	var out []DiagItem
	if id, busy := topOf(p.beBusy, a); id != "" {
		k := a + "/" + id
		b := limitCheck("Back-end busy", "%", &busy, ptr(p.beBusyPk, k), beBusyWarn, beBusyBad)
		b.Note = fmt.Sprintf("busiest back-end director: moves data between cache and drives (warn %.0f%%, bad %.0f%%)", beBusyWarn, beBusyBad)
		checks := []Check{b}
		if r, c := ptr(p.beReq, k), ptr(p.beCmp, k); r != nil && c != nil && *r > 0 {
			share := min(100, 100**c / *r)
			checks = append(checks, Check{Label: "Compressed requests", Unit: "%", Now: &share, State: "ok",
				Note: "share of its requests that compress or decompress data (CompressedReqs of Reqs)"})
		}
		it := DiagItem{Name: id, Sub: "back-end director, " + arrayName(a), Link: objHref("pmax-director", "array", a, "director", id), Checks: checks}
		it.Status = worst(it.Checks)
		out = append(out, it)
	}
	if id, rt := topOf(p.dgRT, a); id != "" {
		k := a + "/" + id
		c := Check{Label: "Drive response time", Unit: "ms", Now: &rt, Normal: ptr(p.dgNorm, k), Peak: ptr(p.dgPk, k),
			Note: "slowest disk group: how fast the drives answer"}
		c.State = ratioCheck(c.Now, c.Normal, 2)
		if c.Normal == nil && c.State == "ok" {
			// No 4-week normal yet (the first weeks): PowerMax drives are flash and
			// answer well under a millisecond, so 2 / 4 ms is slow on its own.
			switch {
			case rt >= 4:
				c.State = "bad"
			case rt >= 2:
				c.State = "warn"
			}
			c.Bad, c.Warn = 4, 2
		}
		it := DiagItem{Name: "Disk group " + id, Sub: "drives, " + arrayName(a), Checks: []Check{c}}
		it.Status = worst(it.Checks)
		out = append(out, it)
	}
	return out
}

// rdfItems: the SRDF directors of the arrays where a group of the VM is in SRDF/S or Metro.
func (p *pmaxDeep) rdfItems(arrays []string) []DiagItem {
	var out []DiagItem
	for _, a := range arrays {
		var ids []string
		for k := range p.rdfBusy {
			if x, id, _ := strings.Cut(k, "/"); x == a {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		for _, id := range ids {
			k := a + "/" + id
			b := limitCheck("SRDF director busy", "%", ptr(p.rdfBusy, k), nil, rdfBusyWarn, rdfBusyBad)
			b.Note = "carries the remote copy of every synchronous write"
			checks := []Check{b}
			if s := ptr(p.rdfSvc, k); s != nil {
				checks = append(checks, Check{Label: "SRDF I/O service time", Unit: "ms", Now: s, State: "ok"})
			}
			it := DiagItem{Name: id, Sub: "SRDF director, " + arrayName(a), Link: objHref("pmax-director", "array", a, "director", id), Checks: checks}
			it.Status = worst(it.Checks)
			out = append(out, it)
		}
	}
	return out
}

// topOf is the id with the highest value on array a in m ("array/id" keys).
func topOf(m map[string]float64, a string) (string, float64) {
	best, v := "", math.Inf(-1)
	for k, x := range m {
		if arr, id, _ := strings.Cut(k, "/"); arr == a && (x > v || x == v && id < best) {
			best, v = id, x
		}
	}
	return best, v
}

type findFn = func(k, label string, states ...string) (*DiagItem, *Check)
type setFn = func(key, code, title, detail string, next ...string)

// slowGroup is the group item whose check is arraySlow (the one the VM's slowness rests on).
func slowGroup(d *Diagnosis, resp string, arraySlow *Check, find findFn) *DiagItem {
	if arraySlow == nil {
		return nil
	}
	if it, c := find("group", resp, "bad", "warn"); it != nil && c == arraySlow {
		return it
	}
	return nil
}

// pmaxDeepFront, after the FE director and FE port: a director whose queues
// are full while its CPU is not (a busy director is named first, above).
func pmaxDeepFront(d *Diagnosis, set setFn) {
	for _, h := range d.Hops {
		if h.Key != "fe" {
			continue
		}
		for i := range h.Items {
			it := &h.Items[i]
			if !strings.HasPrefix(it.Sub, "director") {
				continue
			}
			qd, busy := findCheck(it, "Queue depth used"), findCheck(it, "Busy")
			if qd == nil || qd.State != "bad" || busy != nil && busy.State == "bad" {
				continue
			}
			set("fe", "pmax-fe-queue", fmt.Sprintf("Front-end director %s has its I/O queues full (%s used)", it.Name, pctText(qd.Now)),
				fmt.Sprintf("Director %s is only %s busy, but its queue slots are %s used (limit %.0f%%): I/O waits in the director's queue before it is worked on. Usually many hosts or LUNs keep deep queues on the same ports: high ESXi queue depth, or too few ports in the port group.",
					it.Name, pctText(busy.Now), pctText(qd.Now), lim().QueueBad),
				"Unisphere > Performance > Analyze > FE Director: Queue Depth Utilization per director; compare the array's other directors.",
				"Spread the port group over more directors; keep ESXi HBA and device queue depth at Dell's value (do not raise DQLEN).")
			return
		}
	}
}

// pmaxDeepBack, before the pool: the back-end directors, then the drives.
// A busy back end slows the drives' measured time too, so the directors
// come first; both are more precise than the pool's response time.
func pmaxDeepBack(d *Diagnosis, resp string, arraySlow *Check, find findFn, set setFn) {
	g := slowGroup(d, resp, arraySlow, find)
	gtext := ""
	if g != nil {
		gtext = fmt.Sprintf(" Group %s: %s %s%s.", g.Name, strings.ToLower(resp), msText(arraySlow.Now), againstNorm(arraySlow.Normal))
	}
	if it, c := find("pool", "Back-end busy", "bad"); it != nil {
		if cr := findCheck(it, "Compressed requests"); cr != nil && cr.Now != nil && *cr.Now >= compressedShare {
			set("pool", "pmax-compression", fmt.Sprintf("The array's back end is busy compressing and decompressing data: director %s at %s", it.Name, pctText(c.Now)),
				fmt.Sprintf("The back-end directors move data between cache and the drives and run data reduction. %s of %s's requests compress or decompress data, and it is %s busy (limit %.0f%%), so reads that miss the cache and writes being destaged wait.%s",
					pctText(cr.Now), it.Name, pctText(c.Now), beBusyBad, gtext),
				"Unisphere > Performance > Analyze > BE Director: % Busy, Compressed Reqs; find the groups with the most read misses and writes.",
				"For data that does not compress (already compressed or encrypted), turn compression off on that storage group (Unisphere > Storage Groups > Compression).")
		} else {
			set("pool", "pmax-be-director", fmt.Sprintf("The array's back end is saturated: back-end director %s at %s", it.Name, pctText(c.Now)),
				fmt.Sprintf("The back-end directors move data between cache and the flash drives. %s is %s busy (limit %.0f%%), so reads that miss the cache and writes being destaged wait for it; every group on %s feels it.%s",
					it.Name, pctText(c.Now), beBusyBad, strings.TrimPrefix(it.Sub, "back-end director, "), gtext),
				"Unisphere > Performance > Analyze > BE Director (% Busy, Reqs), then storage groups by BE requests: who drives the back end.",
				"Look for a rebuild, a drive or engine fault, or a large sequential job (backup, restore, clone) on this array.")
		}
	}
	// Recorded beside the back-end directors (diagnose_rank.go: slow drives
	// keep the directors busy, so they are the upstream of the two).
	if it, c := find("pool", "Drive response time", "bad"); it != nil {
		set("pool", "pmax-drives", fmt.Sprintf("The array's drives answer slowly: %s at %s", strings.ToLower(it.Name[:1])+it.Name[1:], msText(c.Now)),
			fmt.Sprintf("The flash drives of %s on %s answer in %s%s, so every read that misses the cache and every destage waits for them.%s A failed or failing drive, a rebuild to a spare, or very full drives are the usual reasons.",
				strings.ToLower(it.Name[:1])+it.Name[1:], strings.TrimPrefix(it.Sub, "drives, "), msText(c.Now), againstNorm(c.Normal), gtext),
			"Unisphere > System > Hardware: failed or failing drives, spare and rebuild activity.",
			"Unisphere > Performance > Analyze > Disk Group: response time and % busy per disk group.")
	}
}

// pmaxDeepWrite, before array write pending and SRDF/S (pmaxWriteVerdict):
// writes slow, reads normal. Array write pending over its limit is the
// broader cause and is left to pmaxWriteVerdict; then the limit hit in
// bursts, a group at its own limit, and SRDF/S waiting on busy SRDF directors
// (more precise than the SRDF/S time alone).
func pmaxDeepWrite(d *Diagnosis, resp string, arraySlow *Check, find findFn, set setFn) {
	if resp != "Write response" {
		return
	}
	g := slowGroup(d, resp, arraySlow, find)
	if g == nil {
		return
	}
	if rd := findCheck(g, "Read response"); rd == nil || rd.State != "ok" {
		return
	}
	// The whole cache near its limit is pmax-write-pending, right after: the
	// limit hits and the group's own limit are its finer forms then. The
	// SRDF directors are still recorded (record only, "?"): busy SRDF
	// directors fill the cache, so they may be its cause (diagnose_rank.go).
	wpFull, _ := find("pool", "Cache write pending", "bad")
	quiet := ""
	if wpFull != nil {
		quiet = "?"
	}
	a, _ := groupOf(g)
	if it, c := find("pool", "Write-pending limit hits", "bad"); it != nil && it.Sub == arrayName(a) && wpFull == nil {
		var wpNow *float64
		if wp := findCheck(it, "Cache write pending"); wp != nil {
			wpNow = wp.Now
		}
		set("pool", "pmax-wp-limit", fmt.Sprintf("The array keeps hitting its write-pending limit: %s times in 5 minutes", num(c.Now)),
			fmt.Sprintf("Write pending averages %s of cache over 15 minutes, but in bursts it reached the array's limit %s times (SystemWPEvents); each time PowerMax held new host writes back until cache was written to the drives. Group %s writes take %s%s; its reads are normal.",
				pctText(wpNow), num(c.Now), g.Name, msText(arraySlow.Now), againstNorm(arraySlow.Normal)),
			"Unisphere > Performance > Analyze > Array: System WP Events and % Cache WP at 5-minute or real-time resolution: find the bursts.",
			"Find the groups writing in bursts (storage groups by write MB/s): backups, restores, bulk loads; check the back end (drives, BE directors) that destages them.")
	}
	if c := findCheck(g, "Group write pending"); c != nil && c.State == "bad" && wpFull == nil {
		set("group", "pmax-sg-write-pending", fmt.Sprintf("Storage group %s is at its own write-pending limit (%s)", g.Name, pctText(c.Now)),
			fmt.Sprintf("PowerMax caps how much of the cache each device may hold with writes not yet on the drives. %s's devices are at %s of that cap (%s), so its writes wait for its own data to be destaged while the array as a whole has room. Writes take %s%s; reads are normal.",
				g.Name, pctText(c.Now), c.Note[:strings.Index(c.Note, " (")], msText(arraySlow.Now), againstNorm(arraySlow.Normal)),
			"Unisphere > Performance > Analyze > Storage Group: WP Count against Max WP Threshold, write MB/s per device.",
			"Spread the writes over more devices (more, smaller LUNs or more datastores): the cap is per device.")
	}
	if sc := findCheck(g, "SRDF/S write time"); sc != nil && sc.State == "bad" {
		if it, c := find("pmax-rdf", "SRDF director busy", "bad"); it != nil && it.Sub == "SRDF director, "+arrayName(a) {
			set(quiet+"pmax-rdf", "pmax-rdf-director", fmt.Sprintf("SRDF/S waits on busy SRDF directors: %s at %s", it.Name, pctText(c.Now)),
				fmt.Sprintf("Each write of %s waits for the remote array (%s of its %s). The SRDF directors that send those writes are %s busy (limit %.0f%%), so the remote writes queue in them before they reach the link.",
					g.Name, msText(sc.Now), msText(arraySlow.Now), pctText(c.Now), rdfBusyBad),
				"Unisphere > Performance > Analyze > RDF Director (% Busy, I/O service time) and RDF Port (link use).",
				"Spread RDF groups over more SRDF directors or ports, or add links; check for a resync or a bulk SRDF/A or adaptive-copy job on the same directors.")
		}
	}
}

// pmaxDeepGroup, after write pending and SRDF/S, before "the group's own
// workload grew": SRDF/A write pacing, an XCOPY copy inside the array,
// reads missing the cache, one hot device. Each names more precisely
// where the group's time goes than a rise in IOPS or "the group alone".
// Read misses and a hot device give way to the IOPS rise (a bigger
// workload explains both) and to a larger host-side delay (host-over-group).
func pmaxDeepGroup(d *Diagnosis, resp string, arraySlow *Check, vmNow *float64, find findFn, set setFn) {
	g := slowGroup(d, resp, arraySlow, find)
	if g == nil {
		return
	}
	io := findCheck(g, "IOPS")
	grew := io != nil && io.State == "warn"
	hostFirst := false
	if _, gap := find("vm", "VM minus array", "bad"); gap != nil && gap.Now != nil && arraySlow.Now != nil && *gap.Now > *arraySlow.Now && vmNow != nil {
		hostFirst = true
	}
	if c := findCheck(g, "SRDF/A write pacing"); c != nil && c.State == "bad" && resp == "Write response" {
		lag := ""
		if l := findCheck(g, "SRDF/A lag"); l != nil && l.Now != nil {
			lag = fmt.Sprintf(" The remote copy is %s behind.", fmtDur(*l.Now))
		}
		set("group", "pmax-srdfa-pacing", fmt.Sprintf("SRDF/A write pacing slows storage group %s's writes by %s", g.Name, msText(c.Now)),
			fmt.Sprintf("SRDF/A does not slow host writes as long as it keeps up: the remote copy is sent in cycles. It cannot keep up now, so write pacing holds each write back %s (of %s).%s Links, the remote array, or a write burst larger than a cycle can carry.",
				msText(c.Now), msText(arraySlow.Now), lag),
			"Unisphere > Data Protection > SRDF: the RDF group's cycle time, write pacing state and links (symrdf -rdfg <n> query -rdfa).",
			"Check the SRDF links and the remote array; pacing protects the RPO on purpose, so either give SRDF/A more bandwidth or accept the lag.")
	}
	if c := findCheck(g, "VAAI XCOPY"); c != nil && c.State == "bad" {
		set("group", "pmax-xcopy", fmt.Sprintf("Storage group %s is busy copying inside the array (VAAI XCOPY %s)", g.Name, valText(c.Now, "MB/s")),
			fmt.Sprintf("ESXi hands Storage vMotion, clones and template deploys to the array as XCOPY. %s copies %s now (%s normally), and that copy shares its devices with the VMs' own I/O: %s %s%s.",
				g.Name, valText(c.Now, "MB/s"), valText(c.Normal, "MB/s"), strings.ToLower(resp), msText(arraySlow.Now), againstNorm(arraySlow.Normal)),
			"vCenter > Monitor > Tasks: Storage vMotion, clone or deploy from template to or from this group's datastores.",
			"Run bulk moves and clones off-hours, or fewer at once.")
	}
	if grew || hostFirst {
		return
	}
	readSlow := resp == "Read response"
	if rd := findCheck(g, "Read response"); rd != nil && (rd.State == "bad" || rd.State == "warn") {
		readSlow = true
	}
	if c := findCheck(g, "Read cache hits"); c != nil && c.State == "bad" && readSlow {
		rd := findCheck(g, "Read response")
		miss := findCheck(g, "Read miss response")
		mt := ""
		if miss != nil && miss.Now != nil {
			mt = fmt.Sprintf(", here %s each (%s)", msText(miss.Now), normText(miss.Normal))
		}
		cmp := ""
		if cp := findCheck(g, "Compressed data"); cp != nil && cp.Now != nil && *cp.Now >= compressedShare {
			cmp = fmt.Sprintf(" %s of its data is compressed, so each miss is decompressed too.", pctText(cp.Now))
		}
		set("group", "pmax-read-miss", fmt.Sprintf("Reads of storage group %s miss the cache: %s hit (normally %s), so they go to the drives", g.Name, pctText(c.Now), pctText(c.Normal)),
			fmt.Sprintf("A read served from cache takes a fraction of a millisecond; a read that misses waits for the flash drives%s. With %.0f%% of reads missing, the group's reads take %s.%s Usually a new read pattern: a scan, a report or a backup reading cold data, or a working set larger than the cache.",
				mt, 100-*c.Now, msText(rd.Now), cmp),
			"Unisphere > Performance > Analyze > Storage Group: % Read Hit, Read Miss Response Time, BE read requests.",
			"Find the VM or job reading cold data (LUN page: read IOPS by VM); schedule scans and backups off-hours.")
	}
	if c := findCheck(g, "Slowest device"); c != nil && c.State == "bad" {
		dev, _, _ := strings.Cut(strings.TrimPrefix(c.Note, "device "), " ")
		set("group", "pmax-hot-device", fmt.Sprintf("One device of storage group %s is slow: %s at %s", g.Name, dev, msText(c.Now)),
			fmt.Sprintf("Device %s %s answers in %s: %s. The group's average hides it: one hot device is usually one busy VM or job on that LUN, or one LUN with replication or a snapshot the others lack.",
				dev, strings.SplitN(strings.TrimPrefix(c.Note, "device "+dev+" "), ": ", 2)[0], msText(c.Now), strings.SplitN(c.Note, ": ", 2)[1]),
			"Open the LUN page of device "+dev+": its IOPS, latency and which VMs use it.",
			"Move the busiest VMs off that LUN to the group's other LUNs.")
	}
}

// pmaxDeepAfter, once the verdict is set: how much time the host I/O limit
// adds, and SRDF/A lag as a side note (async does not slow the VM).
func pmaxDeepAfter(d *Diagnosis, v *Verdict) {
	pmaxCulpritAfter(d, v) // the device, VM or storage group behind it (diagnose_dell_culprit.go)
	for _, h := range d.Hops {
		if h.Key != "group" {
			continue
		}
		for i := range h.Items {
			it := &h.Items[i]
			if c := findCheck(it, "Delay its host I/O limit"); c != nil && c.Now != nil && v.Case == "pmax-io-limit" && strings.Contains(v.Title, " "+it.Name+" ") {
				of := ""
				if wr := findCheck(it, "Write response"); wr != nil && wr.Now != nil {
					of = " of the group's " + msText(wr.Now)
				}
				v.Detail += fmt.Sprintf(" The limit adds %s to each I/O (Unisphere AvgQOSDelayPerIO)%s.", msText(c.Now), of)
			}
			if c := findCheck(it, "SRDF/A lag"); c != nil && c.Now != nil && *c.Now >= srdfLagWarn {
				v.Also = append(v.Also, fmt.Sprintf("Storage group %s: SRDF/A is %s behind (%s); asynchronous replication does not slow the VM's writes, but the remote copy is late",
					it.Name, fmtDur(*c.Now), strings.SplitN(c.Note, ":", 2)[0]))
			}
			if c := findCheck(it, "SnapVX snapshots"); c != nil && c.Now != nil && v.Case == "pmax-group" && strings.Contains(v.Title, " "+it.Name+" ") {
				v.Also = append(v.Also, fmt.Sprintf("Storage group %s has %s SnapVX snapshots: writes to snapped data cost extra copy work (Unisphere has no number for how much)", it.Name, num(c.Now)))
			}
		}
	}
}

// pmaxDeepParts splits a PowerMax group's latency where Unisphere says how
// (diagnose_where.go arrayParts): reads into cache hits and misses to the
// drives; writes into the host I/O limit's delay, SRDF/A pacing, SRDF/S and
// the rest. nil when the group has no such numbers (arrayParts goes on).
func pmaxDeepParts(d *Diagnosis, a float64) []TimeSlice {
	for _, h := range d.Hops {
		if h.Key != "group" {
			continue
		}
		// The group the budget's array time comes from: the slowest by write response (arrayRT).
		var g *DiagItem
		for i := range h.Items {
			if c := h.Items[i].Checks; len(c) > 0 && c[0].Now != nil && (g == nil || *c[0].Now > *g.Checks[0].Now) {
				g = &h.Items[i]
			}
		}
		if g == nil {
			return nil
		}
		if d.VM.SlowRead {
			hit, miss, rd := findCheck(g, "Read cache hits"), findCheck(g, "Read miss response"), findCheck(g, "Read response")
			if hit == nil || miss == nil || rd == nil || hit.Now == nil || miss.Now == nil || rd.Now == nil || *rd.Now <= 0 {
				return nil
			}
			// The drives' share of the average read: % read miss x miss time. The
			// rest is NOT "cache hits taking long" (a hit is a fraction of a ms):
			// it is the front end, port and queue every read passes. Misses first,
			// so the bar reads drives then front end, never a slow "cache".
			share := math.Min(1, math.Max(0, (100-*hit.Now)/100**miss.Now / *rd.Now))
			return []TimeSlice{
				{Part: "PowerMax: reads that miss the cache (drives)", Where: whereBack, Ms: round2(a * share),
					Source: fmt.Sprintf("%.0f%% of reads miss x %.1f ms each from the drives (Unisphere)", 100-*hit.Now, *miss.Now)},
				{Part: "PowerMax: front end and queue (every read, hit or miss)", Where: whereArray, Ms: round2(a * (1 - share)),
					Source: "read response minus the drive misses: front-end director, port and queue, not the cache (a hit takes a fraction of a ms)"},
			}
		}
		var parts []TimeSlice
		left := a
		add := func(label, src, where string, c *Check) {
			if c == nil || c.Now == nil || *c.Now <= 0 || left <= 0 {
				return
			}
			ms := math.Min(*c.Now, left)
			left -= ms
			parts = append(parts, TimeSlice{Part: label, Where: where, Ms: round2(ms), Source: src})
		}
		add("PowerMax: host I/O limit delay", "AvgQOSDelayPerIO (Unisphere)", whereLimit, findCheck(g, "Delay its host I/O limit"))
		add("PowerMax: SRDF/A write pacing", "AvgWritePacedDelay (Unisphere)", whereRepl, findCheck(g, "SRDF/A write pacing"))
		add("PowerMax: SRDF/S remote write", "RDF group response time (Unisphere)", whereRepl, findCheck(g, "SRDF/S write time"))
		if len(parts) == 0 || len(parts) == 1 && strings.Contains(parts[0].Part, "SRDF/S") {
			return nil // nothing beyond SRDF/S: arrayParts says it as before
		}
		return append([]TimeSlice{{Part: "PowerMax: local (front end, cache, back end)", Where: whereArray, Ms: round2(left), Source: "write response minus the parts below (Unisphere)"}}, parts...)
	}
	return nil
}
