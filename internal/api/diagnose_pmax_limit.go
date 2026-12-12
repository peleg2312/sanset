package api

import (
	"fmt"
	"sort"

	"github.com/peleg2312/sanset/internal/topology"
)

// The PowerMax storage group step's "IOPS of its host I/O limit" (the
// group's IOPS and MB/s now against the limit values the collector reads,
// sanset_powermax_sg_host_io_limit_iops / _mbs) and "Busiest device" (the
// device of the group doing the most IOPS and MB/s, and its share of the
// group): which limit caps the group, and which device fills it.

const (
	sgLimitWarn, sgLimitBad = 85.0, 98.0 // group IOPS or MB/s, % of its host I/O limit
	busyDevShare            = 50.0       // one device doing at least this % of the group's MB/s is named too
)

// limitQueries reads the limits and the group's own IOPS and MB/s.
func (p *pmaxDeep) limitQueries(q *queries, arr, sgs []string) {
	ss := fmt.Sprintf("{array=~%s,sg=~%s}", metricRE(arr), metricRE(uniq(sgs)))
	sk := func(l map[string]string) string { return l["array"] + "/" + l["sg"] }
	q.run("max by (array, sg) (last_over_time(sanset_powermax_sg_host_io_limit_iops"+ss+"[3h]))", sk, &p.limIOPS)
	q.run("max by (array, sg) (last_over_time(sanset_powermax_sg_host_io_limit_mbs"+ss+"[3h]))", sk, &p.limMBs)
	gs := fmt.Sprintf("{array=~%s,id=~%s}", metricRE(arr), metricRE(uniq(sgs)))
	ik := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
	q.run("max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_ios"+gs+"[15m]))", ik, &p.sgIOPS)
	q.run("max by (array, id) (avg_over_time(sanset_powermax_storage_group_host_mbs"+gs+"[15m]))", ik, &p.sgMBs)
}

// limitCheck: the group's IOPS (or MB/s) as a share of its host I/O limit.
// The text names both numbers: "7,480 of 2,000 IOPS".
func (p *pmaxDeep) limitCheck(a, g string) (Check, bool) {
	id := a + "/" + g
	type side struct {
		now, lim *float64
		unit     string
	}
	var best *Check
	for _, x := range []side{{ptr(p.sgIOPS, id), ptr(p.limIOPS, id), "IOPS"}, {ptr(p.sgMBs, id), ptr(p.limMBs, id), "MB/s"}} {
		if x.now == nil || x.lim == nil || *x.lim <= 0 {
			continue
		}
		pct := *x.now / *x.lim * 100
		c := limitCheck("Load against its host I/O limit", "%", &pct, nil, sgLimitWarn, sgLimitBad)
		c.Note = fmt.Sprintf("%s of %s %s", kNum(*x.now), kNum(*x.lim), x.unit)
		if best == nil || pct > *best.Now {
			cc := c
			best = &cc
		}
	}
	if best == nil {
		return Check{}, false
	}
	return *best, true
}

// busiestDevice: the group's device with the most IOPS (and its MB/s), with
// its share of the group's IOPS. Needs per-device numbers.
func (p *pmaxDeep) busiestDevice(a, g string) (Check, bool) {
	return busiestDeviceOf(p.devs[topology.GroupKey{Array: a, Group: g}], a, p.devIO, p.devMB, ptr(p.sgIOPS, a+"/"+g), ptr(p.sgMBs, a+"/"+g), p.own)
}

// busiestDeviceOf is busiestDevice on plain maps. Pure, for tests.
func busiestDeviceOf(devs []topology.DevSG, a string, io, mb map[string]float64, gIO, gMB *float64, own map[string]bool) (Check, bool) {
	if len(devs) < 2 || len(devs) > maxGroupDevs {
		return Check{}, false
	}
	type dv struct {
		id     string
		io, mb float64
		own    bool
	}
	var all []dv
	for _, x := range devs {
		v, ok1 := io[a+"/"+x.DevID]
		m, ok2 := mb[a+"/"+x.DevID]
		if ok1 || ok2 {
			all = append(all, dv{x.DevID, v, m, own[x.NAA]})
		}
	}
	if len(all) < 2 {
		return Check{}, false
	}
	// By IOPS, then MB/s: a streaming device with few large I/Os still shows by its MB/s share below.
	sort.Slice(all, func(i, j int) bool {
		if all[i].io != all[j].io {
			return all[i].io > all[j].io
		}
		return all[i].mb > all[j].mb
	})
	top := all[0]
	if top.io <= 0 && top.mb <= 0 {
		return Check{}, false // an idle group has no busiest device
	}
	var sumIO, sumMB float64
	topMB := all[0]
	for _, x := range all {
		sumIO += x.io
		sumMB += x.mb
		if x.mb > topMB.mb {
			topMB = x
		}
	}
	if gIO != nil && *gIO > sumIO {
		sumIO = *gIO
	}
	if gMB != nil && *gMB > sumMB {
		sumMB = *gMB
	}
	v := top.io
	c := Check{Label: "Busiest device (IOPS)", Unit: "iops", Now: &v, State: "ok"}
	whose := "not this VM's"
	if top.own {
		whose = "this VM's"
	}
	share := 0.0
	if sumIO > 0 {
		share = top.io / sumIO * 100
	}
	c.Note = fmt.Sprintf("device %s (%s): %.0f%% of the group's IOPS, %.0f MB/s", top.id, whose, share, top.mb)
	if topMB.id != top.id && sumMB > 0 && topMB.mb/sumMB*100 >= busyDevShare {
		c.Note += fmt.Sprintf("; most MB/s: device %s, %.0f MB/s (%.0f%% of the group's)", topMB.id, topMB.mb, topMB.mb/sumMB*100)
	}
	// Information, not a finding: a group of two devices always has a busiest one.
	return c, true
}
