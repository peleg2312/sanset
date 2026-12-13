package api

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/topology"
)

// Dell culprits: the object behind a load-driven PowerMax or PowerFlex
// cause, each with its own number against its own normal (a device of the
// storage group, the VM on it, the storage group writing the most on the
// array, the volume of a PowerFlex pool), and when it began. The verdict
// names them (pmaxDeepAfter, pfVerdictAfter): "the group's workload grew"
// becomes "device 04E06 (VM vdi-b-3420) does x86 its normal IOPS since
// 19:55". Every number is a series SANset already stores; the reads run
// beside the other diagnosis reads (no new call to a source).

// dellDiag is what the reads found, kept on the diagnosis for the verdict.
type dellDiag struct {
	hogIO, hogMB   map[string]*dellCulprit // array/sg: the group's device that rose most by IOPS, by MB/s
	sgNorm, sgPeak map[string]float64      // array/sg: the group's IOPS, median and 99th percentile of 7 days
	limAt          map[string]limitStep    // array/sg: when the host I/O limit took its value (24 h)
	writer         map[string]*dellCulprit // array: the storage group (not the VM's) whose writes rose most
	srp            map[string]srpTrend     // array/srp: when it crossed 95 % and how fast it grows
	pfLoud         map[string]*dellCulprit // system/pool: the pool's volume that rose most
	pfSince        map[string]int64        // system/pool/rebuild|rebalance: when that traffic began
	lim, sgIOPS    map[string]float64      // array/sg: host I/O limit (IOPS) and the group's IOPS now (pmaxDeep's)
}

// limitStep is a host I/O limit's last change: at, the value before (0 = none).
type limitStep struct {
	At             int64
	Before, After  float64
	Appeared, Seen bool // Seen: the limit has history and did not change in the window
}

// srpTrend: when the SRP last went past 95 % used, and its growth a day.
type srpTrend struct {
	Crossed  int64   // 0: not in the window (it was past already, or is not)
	PerDay   float64 // bytes a day over the window (linear, first to last)
	Capacity float64
	Used     float64
	// A fast fill in the last hours (5-minute steps): from JumpFrom % used
	// at JumpSince to Used now. 0: none (it grew at its usual pace).
	JumpSince int64   // the last step before it
	JumpFrom  float64 // % used then
	JumpSecs  float64 // how long the fill took (at least one step)
	JumpHeld  bool    // it has not grown since the fill
}

// dellCulprit is one object that rose, with the VM on it that rose most.
type dellCulprit struct {
	Kind, Name, NAA string  // "device" / "storage group" / "volume", its name, its NAA (device, volume)
	Now, Norm       float64 // IOPS, or MB/s when Unit is "MB/s"; Norm: 7-day median
	Unit            string  // "IOPS" or "MB/s"
	Share           float64 // % of its parent's (group's, pool's) load now; 0 = unknown
	MB              float64 // its MB/s now (0 = unknown)
	Since           int64   // when the rise began (unix); 0 = unknown
	VM, VC          string  // the VM on it whose load rose most
	VMNow, VMNorm   float64 // that VM's IOPS now and normally (all its disks)
	VMMB            float64 // that VM's MB/s now
}

const (
	hogRatio   = 2.0   // a culprit does at least this many times its normal
	vmRiseIOPS = 200.0 // and its VM at least this many IOPS over its own normal
)

// riseRow is one candidate: now and normal of one member.
type riseRow struct {
	id, naa   string
	now, norm float64
}

// pickRise is the member that rose most over its own normal: at least
// hogRatio times it and minAbs over it. ok is false when none did.
func pickRise(rows []riseRow, minAbs float64) (riseRow, bool) {
	return pickRiseX(rows, minAbs, hogRatio)
}

// pickRiseX is pickRise with its own ratio.
func pickRiseX(rows []riseRow, minAbs, ratio float64) (riseRow, bool) {
	var best riseRow
	ok := false
	for _, r := range rows {
		if r.now-r.norm < minAbs || r.norm > 0 && r.now/r.norm < ratio {
			continue
		}
		if !ok || r.now-r.norm > best.now-best.norm || r.now-r.norm == best.now-best.norm && r.id < best.id {
			best, ok = r, true
		}
	}
	return best, ok
}

// pickVM: the VM whose IOPS rose most over its normal (hogRatio and
// vmRiseIOPS); with byMB and no such VM, the VM doing the most MB/s when it
// carries at least half of mbOf (the device's MB/s), so the name rests on
// its share of the load. stats is objVMStats's answer.
func pickVM(stats map[string]map[string]float64, byMB bool, mbOf float64) (key string, io, norm, mb float64, ok bool) {
	keys := make([]string, 0, len(stats))
	for k := range stats {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	best := 0.0
	for _, k := range keys {
		m := stats[k]
		i, n := m["wiops"]+m["riops"], m["wiops_n"]+m["riops_n"]
		if i-n < vmRiseIOPS || n > 0 && i/n < hogRatio {
			continue
		}
		if !ok || i-n > best {
			key, io, norm, mb, ok, best = k, i, n, (m["wkbps"]+m["rkbps"])/1024, true, i-n
		}
	}
	if ok || !byMB || mbOf <= 0 {
		return key, io, norm, mb, ok
	}
	for _, k := range keys {
		m := stats[k]
		v := (m["wkbps"] + m["rkbps"]) / 1024
		if v >= 0.5*mbOf && v > mb {
			key, io, norm, mb, ok = k, m["wiops"]+m["riops"], m["wiops_n"]+m["riops_n"], v, true
		}
	}
	return key, io, norm, mb, ok
}

// dq runs one instant query inside a reads goroutine, under the semaphore.
func (s *Server) dq(q *queries, query string, key func(map[string]string) string) map[string]float64 {
	q.sem <- struct{}{}
	m, err := s.instant(q.ctx, query, key)
	<-q.sem
	if err != nil {
		q.mu.Lock()
		q.errs = append(q.errs, err.Error())
		q.mu.Unlock()
	}
	return m
}

// dqRange is one range query, keyed like dq.
func (s *Server) dqRange(q *queries, query string, key func(map[string]string) string, span, step time.Duration) map[string][][2]float64 {
	end := evalAt(q.ctx)
	if step <= 15*time.Minute {
		end = portHistEnd(end, step) // on the step grid, as What changed reads it: the same "since"
	}
	q.sem <- struct{}{}
	ser, err := s.Metrics.QueryRange(q.ctx, query, end.Add(-span), end, step)
	<-q.sem
	out := map[string][][2]float64{}
	if err != nil {
		return out
	}
	for _, x := range ser {
		if k := key(x.Labels); k != "" {
			out[k] = x.Points
		}
	}
	return out
}

// riseSince is when the last rise of pts began: the first point of the run
// at the end that sits past halfway from its normal to its value now (at
// least floor over the normal). 0 when the end is not high or it was high
// over the whole window. Pure, for tests.
func riseSince(pts [][2]float64, norm, floor float64) int64 {
	if len(pts) < 3 {
		return 0
	}
	now := pts[len(pts)-1][1]
	if now-norm < floor {
		return 0
	}
	mark := norm + (now-norm)/2
	i := len(pts) - 1
	for i > 0 && pts[i-1][1] >= mark {
		i--
	}
	if i == 0 {
		return 0
	}
	return int64(pts[i][0])
}

// vmOn fills the culprit's VM: the VM on its NAA whose load rose most.
func (s *Server) vmOn(ctx context.Context, t *topology.Snapshot, c *dellCulprit) {
	if t == nil || c == nil || c.NAA == "" {
		return
	}
	vms, err := vmsOnDevices(ctx, t, []string{c.NAA})
	if err != nil || len(vms) == 0 || len(vms) > 600 {
		return
	}
	mbOf := c.MB
	if c.Unit == "MB/s" {
		mbOf = c.Now
	}
	if k, io, n, mb, ok := pickVM(s.objVMStats(ctx, vms), c.Unit == "MB/s", mbOf); ok {
		c.VC, c.VM, _ = strings.Cut(k, "/")
		c.VMNow, c.VMNorm, c.VMMB = io, n, mb
	}
}

// pmaxDellQueries reads, for the VM's storage groups: every device's IOPS
// and MB/s now and normally (this also fills p.devIO and p.devMB), the
// device that rose most and the VM on it, the group's usual IOPS and peak,
// when its host I/O limit was set; for the VM's arrays, the storage group
// writing the most when the cache fills, and the SRP's growth when it is
// nearly full.
func (s *Server) pmaxDellQueries(q *queries, t *topology.Snapshot, p *pmaxDeep, arr, sgs, ids []string) {
	dd := &dellDiag{hogIO: map[string]*dellCulprit{}, hogMB: map[string]*dellCulprit{}, limAt: map[string]limitStep{}, writer: map[string]*dellCulprit{}, srp: map[string]srpTrend{}}
	p.dell = dd
	q.wg.Add(1)
	go func() {
		defer logx.Recover("diagnose:dell-pmax")
		defer q.wg.Done()
		as := fmt.Sprintf("{array=~%s}", metricRE(arr))
		ik := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
		dk := func(l map[string]string) string { return l["array"] + "/" + l["device"] }
		var io, mb, ioN, mbN, gN, gPk map[string]float64
		var lims map[string][][2]float64
		fns := []func(){
			func() {
				gN = s.dq(q, "max by (array, id) (quantile_over_time(0.5, sanset_powermax_storage_group_host_ios"+sgSel(arr, sgs)+"[7d]))", ik)
			},
			func() {
				gPk = s.dq(q, "max by (array, id) (quantile_over_time(0.99, sanset_powermax_storage_group_host_ios"+sgSel(arr, sgs)+"[7d]))", ik)
			},
			func() {
				ss := fmt.Sprintf("{array=~%s,sg=~%s}", metricRE(arr), metricRE(uniq(slices.Clone(sgs))))
				lims = s.dqRange(q, "max by (array, sg) (last_over_time(sanset_powermax_sg_host_io_limit_iops"+ss+"[15m]))",
					func(l map[string]string) string { return l["array"] + "/" + l["sg"] }, 24*time.Hour, 15*time.Minute)
			},
		}
		if len(ids) > 0 {
			ds := fmt.Sprintf("{array=~%s,device=~%s}", metricRE(arr), metricRE(uniq(slices.Clone(ids))))
			fns = append(fns,
				func() {
					io = s.dq(q, "max by (array, device) (avg_over_time(sanset_powermax_device_io_rate"+ds+"[15m]))", dk)
				},
				func() {
					mb = s.dq(q, "max by (array, device) (avg_over_time(sanset_powermax_device_host_mbs"+ds+"[15m]))", dk)
				},
				func() {
					ioN = s.dq(q, "max by (array, device) (quantile_over_time(0.5, sanset_powermax_device_io_rate"+ds+"[7d]))", dk)
				},
				func() {
					mbN = s.dq(q, "max by (array, device) (quantile_over_time(0.5, sanset_powermax_device_host_mbs"+ds+"[7d]))", dk)
				})
		}
		fns = append(fns, func() { s.pmaxWriterQueries(q, dd, p, arr, as) }, func() { s.pmaxSRPTrend(q, dd, as) })
		parallel(fns...)
		q.mu.Lock()
		p.devIO, p.devMB = io, mb
		dd.sgNorm, dd.sgPeak = gN, gPk
		q.mu.Unlock()
		end := evalAt(q.ctx)
		for k, pts := range lims {
			at, before, after, appeared, _, ok := settingStep(pts, end.Add(-24*time.Hour), end, 15*time.Minute, 0.01)
			if ok {
				dd.limAt[k] = limitStep{At: at, Before: before, After: after, Appeared: appeared}
			} else if len(pts) > 0 {
				dd.limAt[k] = limitStep{Seen: true, After: pts[len(pts)-1][1]}
			}
		}
		// The device of each group that rose most, by IOPS and by MB/s.
		var fill []*dellCulprit
		for gk, devs := range p.devs {
			if len(devs) > maxGroupDevs {
				continue
			}
			var rIO, rMB []riseRow
			var sumIO, sumMB float64
			for _, x := range devs {
				k := gk.Array + "/" + x.DevID
				if v, ok := io[k]; ok {
					rIO = append(rIO, riseRow{x.DevID, x.NAA, v, ioN[k]})
					sumIO += v
				}
				if v, ok := mb[k]; ok {
					rMB = append(rMB, riseRow{x.DevID, x.NAA, v, mbN[k]})
					sumMB += v
				}
			}
			id := gk.Array + "/" + gk.Group
			if r, ok := pickRise(rIO, devRiseIOPS); ok {
				c := &dellCulprit{Kind: "device", Name: r.id, NAA: r.naa, Now: r.now, Norm: r.norm, Unit: "IOPS", MB: mb[gk.Array+"/"+r.id], Share: share(r.now, sumIO)}
				dd.hogIO[id], fill = c, append(fill, c)
			}
			if r, ok := pickRise(rMB, devRiseMBs); ok {
				c := &dellCulprit{Kind: "device", Name: r.id, NAA: r.naa, Now: r.now, Norm: r.norm, Unit: "MB/s", MB: r.now, Share: share(r.now, sumMB)}
				dd.hogMB[id], fill = c, append(fill, c)
			}
		}
		// When each began, and the VM on it (a few devices at most: the VM's groups).
		var more []func()
		for _, c := range fill {
			c := c
			a := ""
			for gk := range p.devs {
				for _, x := range p.devs[gk] {
					if x.DevID == c.Name && x.NAA == c.NAA {
						a = gk.Array
					}
				}
			}
			more = append(more, func() {
				m, floor := "sanset_powermax_device_io_rate", devRiseIOPS
				if c.Unit == "MB/s" {
					m, floor = "sanset_powermax_device_host_mbs", devRiseMBs
				}
				pts := s.dqRange(q, "max by (array, device) ("+m+fmt.Sprintf("{array=%s,device=%s}", promQ(a), promQ(c.Name))+")", dk, 6*time.Hour, 5*time.Minute)
				c.Since = riseSince(pts[a+"/"+c.Name], c.Norm, floor)
				s.vmOn(q.ctx, t, c)
			})
		}
		parallel(more...)
	}()
}

func share(v, total float64) float64 {
	if total <= 0 {
		return 0
	}
	return math.Min(100, 100*v/total)
}

func sgSel(arr, sgs []string) string {
	return fmt.Sprintf("{array=~%s,id=~%s}", metricRE(arr), metricRE(uniq(slices.Clone(sgs)))) // uniq sorts in place; callers run in parallel
}

// pmaxWriterQueries: when an array's cache is filling with writes (write
// pending at its warning line, or write-pending limit hits), the storage
// group whose writes rose most against its own normal, other than the VM's.
func (s *Server) pmaxWriterQueries(q *queries, dd *dellDiag, p *pmaxDeep, arr []string, as string) {
	ak := func(l map[string]string) string { return l["array"] }
	var wp, ev map[string]float64
	parallel(
		func() {
			wp = s.dq(q, "max by (array) (avg_over_time(sanset_powermax_array_percent_cache_wp"+as+"[15m]))", ak)
		},
		func() {
			ev = s.dq(q, "max by (array) (max_over_time(sanset_powermax_array_system_wp_events"+as+"[15m]))", ak)
		},
	)
	var full []string
	for _, a := range arr {
		if wp[a] >= wpLimWarn || ev[a] >= 1 {
			full = append(full, a)
		}
	}
	if len(full) == 0 {
		return
	}
	fs := fmt.Sprintf("{array=~%s}", metricRE(full))
	ik := func(l map[string]string) string { return l["array"] + "/" + l["id"] }
	g := "sanset_powermax_storage_group_"
	var w, wN, mbw, mbs, ios map[string]float64
	parallel(
		func() { w = s.dq(q, "max by (array, id) (avg_over_time("+g+"host_writes"+fs+"[15m]))", ik) },
		func() { wN = s.dq(q, "max by (array, id) (quantile_over_time(0.5, "+g+"host_writes"+fs+"[7d]))", ik) },
		func() { mbw = s.dq(q, "max by (array, id) (avg_over_time("+g+"mb_written"+fs+"[15m]))", ik) },
		func() { mbs = s.dq(q, "max by (array, id) (avg_over_time("+g+"host_mbs"+fs+"[15m]))", ik) },
		func() { ios = s.dq(q, "max by (array, id) (avg_over_time("+g+"host_ios"+fs+"[15m]))", ik) },
	)
	mine := map[string]bool{}
	for gk := range p.devs {
		mine[gk.Array+"/"+gk.Group] = true
	}
	for _, a := range full {
		var rows []riseRow
		var sum float64
		for k, v := range w {
			if x, _, _ := strings.Cut(k, "/"); x != a {
				continue
			}
			sum += v
			if !mine[k] {
				rows = append(rows, riseRow{id: k, now: v, norm: wN[k]})
			}
		}
		// A big group's job shows as a smaller ratio: the most writes added wins, from 1.3x.
		r, ok := pickRiseX(rows, max(devRiseIOPS, 0.05*sum), 1.3)
		if !ok {
			continue
		}
		_, sg, _ := strings.Cut(r.id, "/")
		c := &dellCulprit{Kind: "storage group", Name: sg, Now: r.now, Norm: r.norm, Unit: "writes/s", Share: share(r.now, sum), MB: writeMBs(r.id, mbw, mbs, w, ios)}
		pts := s.dqRange(q, "max by (array, id) ("+g+"host_writes"+fmt.Sprintf("{array=%s,id=%s}", promQ(a), promQ(sg))+")", ik, 6*time.Hour, 5*time.Minute)
		c.Since = riseSince(pts[r.id], r.norm, devRiseIOPS)
		q.mu.Lock()
		dd.writer[a] = c
		q.mu.Unlock()
	}
}

// writeMBs is a group's MB written a second: Unisphere's MBWritten where it
// sends it, else its MB/s times its share of writes (an estimate).
func writeMBs(k string, mbw, mbs, w, ios map[string]float64) float64 {
	if v, ok := mbw[k]; ok && v > 0 {
		return v
	}
	if ios[k] > 0 {
		return mbs[k] * math.Min(1, w[k]/ios[k])
	}
	return 0
}

// pmaxSRPTrend: for an SRP at its warning line or past it, when it last
// crossed 95 % used in the past 7 days and how fast it grew.
func (s *Server) pmaxSRPTrend(q *queries, dd *dellDiag, as string) {
	k := func(l map[string]string) string { return l["array"] + "/" + l["srp"] }
	var used, capa map[string][][2]float64
	parallel(
		func() {
			used = s.dqRange(q, "max by (array, srp) (last_over_time(sanset_powermax_srp_used_bytes"+as+"[1h]))", k, 7*24*time.Hour, time.Hour)
		},
		func() {
			capa = s.dqRange(q, "max by (array, srp) (last_over_time(sanset_powermax_srp_capacity_bytes"+as+"[1h]))", k, 7*24*time.Hour, time.Hour)
		},
	)
	var fresh []string
	for id, u := range used {
		c := capa[id]
		if tr, ok := srpTrendOf(u, c); ok {
			q.mu.Lock()
			dd.srp[id] = tr
			q.mu.Unlock()
			fresh = append(fresh, id)
		}
	}
	if len(fresh) == 0 {
		return
	}
	// The last 6 hours on 5-minute steps: when it went past 95 % and
	// whether it filled fast (a restore, a clone, a snapshot), as What
	// changed reads it, so the two times agree.
	var ru, rc map[string][][2]float64
	parallel(
		func() {
			ru = s.dqRange(q, "max by (array, srp) (last_over_time(sanset_powermax_srp_used_bytes"+as+"[15m]))", k, 6*time.Hour, 5*time.Minute)
		},
		func() {
			rc = s.dqRange(q, "max by (array, srp) (last_over_time(sanset_powermax_srp_capacity_bytes"+as+"[15m]))", k, 6*time.Hour, 5*time.Minute)
		},
	)
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, id := range fresh {
		tr := dd.srp[id]
		srpRecent(&tr, ru[id], rc[id])
		dd.srp[id] = tr
	}
}

// srpRecent fills the fast fill and the 95 % crossing from the last hours
// on 5-minute steps, in % of the capacity at each step. Pure, for tests.
func srpRecent(tr *srpTrend, used, capa [][2]float64) {
	cp := map[float64]float64{}
	for _, p := range capa {
		cp[p[0]] = p[1]
	}
	var pct [][2]float64
	for _, p := range used {
		c := cp[p[0]]
		if c <= 0 {
			c = tr.Capacity
		}
		if c > 0 {
			pct = append(pct, [2]float64{p[0], 100 * p[1] / c})
		}
	}
	if len(pct) < 3 {
		return
	}
	last := pct[len(pct)-1]
	if last[1] >= srpFullBad {
		for i := len(pct) - 1; i > 0; i-- {
			if pct[i-1][1] < srpFullBad && pct[i][1] >= srpFullBad {
				tr.Crossed = int64(pct[i][0])
				break
			}
		}
	}
	var before []float64
	for _, p := range pct[:len(pct)/2] {
		before = append(before, p[1])
	}
	from := median(before)
	at := riseSince(pct, from, 2) // at least 2 points of the pool
	if at == 0 || (last[1]-from)/100*tr.Capacity <= tr.PerDay {
		return // no step, or no more than a usual day's growth
	}
	// From the last step under it to the first at 90 % of the rise: how long the fill took.
	pre, done := pct[0], 0.0
	for _, p := range pct {
		if int64(p[0]) < at {
			pre = p
		} else if done == 0 && p[1] >= pre[1]+0.9*(last[1]-pre[1]) {
			done = p[0]
		}
	}
	tr.JumpSince, tr.JumpFrom = int64(pre[0]), pre[1]
	tr.JumpSecs = math.Max(pct[1][0]-pct[0][0], done-pre[0])
	tr.JumpHeld = done > 0 && last[1]-pctAt(pct, done) < 0.5
}

func pctAt(pts [][2]float64, ts float64) float64 {
	for _, p := range pts {
		if p[0] == ts {
			return p[1]
		}
	}
	return 0
}

// srpTrendOf: used and capacity series (same steps) to a trend; ok when the
// SRP is at its warning line now. Pure, for tests.
func srpTrendOf(used, capa [][2]float64) (srpTrend, bool) {
	if len(used) == 0 || len(capa) == 0 {
		return srpTrend{}, false
	}
	cp := map[float64]float64{}
	for _, p := range capa {
		cp[p[0]] = p[1]
	}
	last := used[len(used)-1]
	lc := capa[len(capa)-1][1]
	if lc <= 0 || 100*last[1]/lc < srpFullWarn {
		return srpTrend{}, false
	}
	tr := srpTrend{Capacity: lc, Used: last[1]}
	// Growth a day: the median of the day-to-day steps, so one sudden jump
	// (a restore, a big clone) does not read as the daily pace.
	var steps []float64
	for i := len(used) - 1; i > 0; {
		j := i - 1
		for j > 0 && used[i][0]-used[j][0] < 86400 {
			j--
		}
		if dt := used[i][0] - used[j][0]; dt >= 43200 {
			steps = append(steps, (used[i][1]-used[j][1])*86400/dt)
		}
		i = j
	}
	if len(steps) > 0 {
		tr.PerDay = median(steps)
	}
	if 100*last[1]/lc >= srpFullBad {
		for i := len(used) - 1; i > 0; i-- {
			c := cp[used[i-1][0]]
			if c <= 0 {
				c = lc
			}
			if 100*used[i-1][1]/c < srpFullBad {
				tr.Crossed = int64(used[i][0])
				break
			}
		}
	}
	return tr, true
}

// --- words ---

func clockAt(ts int64) string {
	return time.Unix(ts, 0).Local().Format("15:04")
}

// sinceText is " since 19:55", or "" when not known.
func sinceText(ts int64) string {
	if ts <= 0 {
		return ""
	}
	return " since " + clockAt(ts)
}

// amount is a culprit's number with its unit: "95.1k IOPS", "513 MB/s".
func amount(v float64, unit string) string {
	switch unit {
	case "MB/s":
		return fmt.Sprintf("%.0f MB/s", v)
	case "writes/s":
		return humanNum(v) + " writes/s"
	}
	return humanNum(v) + " IOPS"
}

// riseText: "95.1k IOPS (normally 8.8k IOPS, ×10.8)".
func (c *dellCulprit) riseText() string {
	t := amount(c.Now, c.Unit)
	if c.Norm > 0 {
		t += fmt.Sprintf(" (normally %s, %s)", amount(c.Norm, c.Unit), ratioText(c.Now/c.Norm))
	} else {
		t += " (normally next to none)"
	}
	return t
}

// vmText: "VM vdi-a-0455 on it does 92k IOPS (normally 1.3k, ×69)", or "".
func (c *dellCulprit) vmText() string {
	if c.VM == "" {
		return ""
	}
	t := fmt.Sprintf("VM %s (%s) on it does %s", c.VM, c.VC, amount(c.VMNow, "IOPS"))
	if c.VMNorm >= 1 {
		t += fmt.Sprintf(" (normally %s, %s)", amount(c.VMNorm, "IOPS"), ratioText(c.VMNow/c.VMNorm))
	}
	if c.VMMB >= 1 {
		t += fmt.Sprintf(", %.0f MB/s", c.VMMB)
	}
	return t
}

// who: "device 02248 (VM vdi-a-0455)" or "device 02248".
func (c *dellCulprit) who() string {
	t := c.Kind + " " + c.Name
	if c.VM != "" {
		t += " (VM " + c.VM + ")"
	}
	return t
}

// line: "Device 02248 does 95.1k IOPS (normally 8.8k IOPS, ×10.8), 42% of
// the group's, since 19:55; VM vdi-a-0455 (vcsa-prod-02) on it does ...".
func (c *dellCulprit) line(of string) string {
	t := strings.ToUpper(c.Kind[:1]) + c.Kind[1:] + " " + c.Name + " does " + c.riseText()
	if c.Share > 0 && of != "" {
		if strings.HasSuffix(of, "'s") { // "42% of the group's IOPS", not "of the group's in 16 KB I/Os"
			of += " " + c.Unit
		}
		t += fmt.Sprintf(", %.0f%% of %s", c.Share, of)
	}
	if c.Unit == "IOPS" && c.MB > 0 && c.Now > 0 {
		t += fmt.Sprintf(", in %s I/Os", ioSizeWords(c.MB*1024/c.Now))
	}
	t += sinceText(c.Since)
	if v := c.vmText(); v != "" {
		t += "; " + v
	}
	return t + "."
}

func ioSizeWords(kb float64) string {
	if kb >= 100 {
		return fmt.Sprintf("large (%.0f KB)", kb)
	}
	if kb < 8 {
		return fmt.Sprintf("small (%.0f KB)", kb)
	}
	return fmt.Sprintf("%.0f KB", kb)
}

// --- verdicts ---

// verdictGroup is the group item the verdict's title names, and its array.
func verdictGroup(d *Diagnosis, v *Verdict) (*DiagItem, string) {
	for i := range d.Hops {
		if d.Hops[i].Key != "group" {
			continue
		}
		for j := range d.Hops[i].Items {
			it := &d.Hops[i].Items[j]
			if strings.Contains(v.Title+" ", " "+it.Name+" ") || strings.Contains(v.Title, " "+it.Name+":") {
				a, _ := groupOf(it)
				return it, a
			}
		}
	}
	return nil, ""
}

// jobNext is the first step for a culprit device: the job on its VM.
func (c *dellCulprit) jobNext(what string) string {
	if c.VM != "" {
		return fmt.Sprintf("Find the %s on VM %s (%s, %s %s) and stop it, slow it or run it off-hours.", what, c.VM, c.VC, c.Kind, c.Name)
	}
	return fmt.Sprintf("Open the page of %s %s: which VMs use it, and which one runs the %s.", c.Kind, c.Name, what)
}

// pmaxCulpritAfter names the object behind a load-driven PowerMax verdict:
// the device (and its VM) that uses up a host I/O limit or grew the group's
// load or reads cold data, and the storage group that fills the cache.
func pmaxCulpritAfter(d *Diagnosis, v *Verdict) {
	dd := d.dell
	if dd == nil || v.State != "cause" {
		return
	}
	switch v.Case {
	case "pmax-io-limit":
		g, a := verdictGroup(d, v)
		if g == nil {
			return
		}
		pmaxLimitWords(v, dd, a, g.Name)
	case "pmax-group-load":
		g, a := verdictGroup(d, v)
		if g == nil {
			return
		}
		id := a + "/" + g.Name
		c := dd.hogIO[id]
		if c == nil {
			c = dd.hogMB[id]
		}
		if c == nil {
			return
		}
		v.Title += ": " + c.who() + " drives it"
		v.Detail += " " + c.line("the group's")
		next := []string{c.jobNext("job"),
			fmt.Sprintf("Or move device %s to a storage group of its own (with its own host I/O limit), so its load stops slowing the group's other devices.", c.Name)}
		if it, _ := hopBad(d, "fe"); it != nil {
			v.Detail += " The busy front-end directors follow from this load: more array ports would only move the queue."
		}
		v.Next = append(next, v.Next[min(1, len(v.Next)):]...)
	case "pmax-read-miss":
		g, a := verdictGroup(d, v)
		if g == nil {
			return
		}
		c := dd.hogMB[a+"/"+g.Name]
		if c == nil {
			return
		}
		v.Title += ": " + c.who() + " reads cold data"
		v.Detail += " " + c.line("the group's MB/s") + " Its big reads push the group's hot data out of the cache."
		v.Next = append([]string{c.jobNext("scan, backup or export"),
			fmt.Sprintf("If it must run now, move device %s to a storage group of its own so its reads stop evicting the others' data.", c.Name)}, dropFind(v.Next[min(1, len(v.Next)):])...)
	case "pmax-write-pending", "pmax-wp-limit", "pmax-sg-write-pending":
		a := ""
		if g, ga := verdictGroup(d, v); g != nil {
			a = ga
		} else {
			for k := range dd.writer {
				if a == "" || k < a {
					a = k
				}
			}
		}
		c := dd.writer[a]
		if c == nil {
			return
		}
		mb := ""
		if c.MB > 0 {
			mb = fmt.Sprintf(", about %.0f MB written a second", c.MB)
		}
		// "near its limit (86%)" read oddly beside "(limit 70%)": say it is past SANset's line.
		v.Title = strings.Replace(v.Title, "is near its write-pending limit (", "is filling with writes waiting for the drives (write pending ", 1)
		v.Title += ": storage group " + c.Name + " fills it with writes"
		v.Detail += fmt.Sprintf(" Storage group %s writes %s%s, %.0f%% of the array's writes%s: it fills the cache faster than the drives take it.", c.Name, c.riseText(), mb, c.Share, sinceText(c.Since))
		v.Next = append([]string{fmt.Sprintf("Slow, pause or move the job writing to storage group %s (a restore, backup or bulk load), or run it off-hours.", c.Name),
			"Then check the back end destages normally (back-end directors and drives in the pool step)."}, dropFind(v.Next)...)
	}
}

// dropFind leaves out the generic "Find which ..." steps once the culprit is named.
func dropFind(next []string) []string {
	var out []string
	for _, n := range next {
		if !strings.HasPrefix(n, "Find ") {
			out = append(out, n)
		}
	}
	return out
}

// pmaxLimitWords rewrites the host I/O limit verdict with what is behind it:
// a limit set below the group's usual load (raise it), or a device that
// uses up a limit set long ago (isolate the device, do not raise the limit).
func pmaxLimitWords(v *Verdict, dd *dellDiag, a, sg string) {
	id := a + "/" + sg
	lim, norm, peak := dd.lim[id], dd.sgNorm[id], dd.sgPeak[id]
	ls, hasLS := dd.limAt[id]
	recent := hasLS && !ls.Seen && ls.At > 0
	over, _, _ := strings.Cut(v.Detail, " A setting, not a fault.")
	when := ""
	switch {
	case recent && (ls.Appeared || ls.Before <= 0):
		when = fmt.Sprintf(" It was set at %s (before: none).", clockAt(ls.At))
	case recent:
		when = fmt.Sprintf(" It was changed at %s from %s IOPS.", clockAt(ls.At), humanNum(ls.Before))
	case hasLS && ls.Seen:
		when = " It has not changed in the last 24 hours."
	}
	limText := "Its host I/O limit"
	if lim > 0 {
		limText = fmt.Sprintf("Its host I/O limit is %s IOPS.", humanNum(lim))
	}
	usual := ""
	if norm > 0 {
		usual = fmt.Sprintf(" The group usually does %s IOPS", humanNum(norm))
		if peak > norm {
			usual += fmt.Sprintf(" (busiest hours about %s)", humanNum(peak))
		}
		usual += "."
	}
	c := dd.hogIO[id]
	if c != nil && (lim <= 0 || norm <= 0 || lim >= norm) {
		v.Title = fmt.Sprintf("Storage group %s is held back by its host I/O limit: %s uses it up", sg, c.who())
		v.Detail = over + " " + limText + when + usual + " " + c.line("the group's") +
			" The limit is shared by every device in the group, so that one device's load takes the group to the limit and PowerMax holds back every device's I/O, this VM's too. Raising the limit would only hide the runaway load."
		v.Next = []string{c.jobNext("job"),
			fmt.Sprintf("Move device %s to a storage group of its own with a host I/O limit of its own (Unisphere > Storage Groups), so it cannot use up %s's budget.", c.Name, sg)}
		return
	}
	if lim > 0 && norm > 0 && lim < norm || recent {
		target := math.Max(peak, norm)
		v.Detail = over + " " + limText + when + usual
		if lim > 0 && norm > 0 && lim < norm {
			v.Detail += " The limit is under what the group's devices usually need, so PowerMax holds every I/O over it back on purpose."
		}
		raise := fmt.Sprintf("Raise %s's host I/O limit above what its devices need at their busiest", sg)
		if target > 0 {
			raise += fmt.Sprintf(" (about %s IOPS, plus a margin)", humanNum(target))
		}
		raise += ", or remove it: Unisphere > Storage Groups > " + sg + " > Set Host I/O Limits."
		v.Next = []string{raise}
		if recent {
			v.Next = append(v.Next, fmt.Sprintf("Ask who set it at %s and why (What changed on this page shows the change).", clockAt(ls.At)))
		}
		return
	}
	v.Detail = over + " " + limText + when + usual + " A setting, not a fault."
}

// dellAfterExplain runs once Where and Evidence are set: the culprit's own
// numbers as an evidence line, and the PowerFlex SDS network's place.
func dellAfterExplain(d *Diagnosis, v *Verdict) {
	if v.State != "cause" {
		return
	}
	if v.Case == "pf-sds-network" {
		v.Where = "ip-network"
		v.WhereText = "In the IP network between the PowerFlex SDS nodes, which carries the mirror copy of every write"
	}
	if v.Case == "pf-sdc-disconnected" { // the host's own client, not the fabric or the array
		v.Where = whereHost
		v.WhereText = "In the ESXi host: its PowerFlex client (SDC) is cut off from the MDM and sends I/O on a stale map"
	}
	dellAlsoTags(d, v)
	dd := d.dell
	if dd == nil {
		return
	}
	var c *dellCulprit
	of := ""
	switch v.Case {
	case "pmax-io-limit", "pmax-group-load":
		if g, a := verdictGroup(d, v); g != nil {
			c, of = dd.hogIO[a+"/"+g.Name], "the group's"
			if c == nil && v.Case == "pmax-group-load" {
				c = dd.hogMB[a+"/"+g.Name]
			}
		}
	case "pmax-read-miss":
		if g, a := verdictGroup(d, v); g != nil {
			c, of = dd.hogMB[a+"/"+g.Name], "the group's MB/s"
		}
	case "pmax-write-pending", "pmax-wp-limit", "pmax-sg-write-pending":
		for _, x := range dd.writer {
			if c == nil || x.Now-x.Norm > c.Now-c.Norm {
				c, of = x, "the array's writes"
			}
		}
	case "pf-pool-load":
		for _, x := range dd.pfLoud {
			if c == nil || x.Now-x.Norm > c.Now-c.Norm {
				c, of = x, "the pool's"
			}
		}
	}
	if c == nil {
		return
	}
	if v.Culprit == nil { // one number set: diagCulprit keeps it and only adds the timing
		setCulprit(v, c.culprit())
	}
	e := fmt.Sprintf("%s %s: %s", c.Kind, c.Name, c.riseText())
	if c.Share > 0 {
		e += fmt.Sprintf(", %.0f%% of %s", c.Share, of)
	}
	e += sinceText(c.Since)
	if c.VM != "" {
		e += "; VM " + c.VM + " " + amount(c.VMNow, "IOPS")
		if c.VMNorm >= 1 {
			e += " (" + ratioText(c.VMNow/c.VMNorm) + " its normal)"
		}
	}
	v.Evidence = append(v.Evidence, e)
}

// culprit is the verdict's Culprit for a Dell culprit: the same numbers the
// detail and evidence give (a PowerFlex volume's IOPS are reads + writes).
func (c *dellCulprit) culprit() Culprit {
	kind := map[string]string{"device": "pmax-device", "storage group": "sg", "volume": "pf-volume"}[c.Kind]
	if kind == "" {
		kind = c.Kind
	}
	cu := Culprit{Kind: kind, Name: c.Name, VM: c.VM, VMLink: vmHrefIf(c.VC, c.VM), Metric: c.Unit, Now: c.Now, Normal: c.Norm, Since: c.Since}
	// Its words as the detail writes the numbers ("38k IOPS", not "38.0k").
	cu.Text = c.who() + ": " + amount(c.Now, c.Unit)
	if c.Norm > 0 {
		cu.Text += fmt.Sprintf(", %s its normal %s", ratioText(c.Now/c.Norm), amount(c.Norm, c.Unit))
	}
	cu.Text += sinceText(c.Since)
	return cu
}

func vmHrefIf(vc, vm string) string {
	if vm == "" {
		return ""
	}
	return vmHref(vc, vm)
}

// clockDay is "20:05", or "Dec 10 20:05" when not today.
func clockDay(ts int64) string {
	t := time.Unix(ts, 0).Local()
	if time.Since(t) < 20*time.Hour {
		return t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}

// --- PowerFlex ---

// pflexDellQueries reads the VM's pools' IOPS (reads + writes, and writes),
// when their rebuild or rebalance traffic began, and, when a pool's load
// grew, the volume of the pool that rose most and the VM on it.
func (s *Server) pflexDellQueries(q *queries, t *topology.Snapshot, p *platformData, systems []string, ps string) {
	dd := &dellDiag{pfLoud: map[string]*dellCulprit{}, pfSince: map[string]int64{}}
	p.dell = dd
	pk := func(l map[string]string) string { return l["system"] + "/" + l["pool"] }
	q.wg.Add(1)
	go func() {
		defer logx.Recover("diagnose:dell-pflex")
		defer q.wg.Done()
		pby := "max by (system, pool) "
		var rd, rdN, w, wN map[string]float64
		var reb, bal map[string][][2]float64
		parallel(
			func() { rd = s.dq(q, pby+"(avg_over_time(sanset_powerflex_pool_read_iops"+ps+"[15m]))", pk) },
			func() {
				rdN = s.dq(q, norm28(pby+"(quantile_over_time(0.5, sanset_powerflex_pool_read_iops"+ps+"[28d]))"), pk)
			},
			func() { w = s.dq(q, pby+"(avg_over_time(sanset_powerflex_pool_write_iops"+ps+"[15m]))", pk) },
			func() {
				wN = s.dq(q, norm28(pby+"(quantile_over_time(0.5, sanset_powerflex_pool_write_iops"+ps+"[28d]))"), pk)
			},
			func() {
				reb = s.dqRange(q, pby+"(sanset_powerflex_pool_rebuild_bytes_per_second"+ps+")", pk, 6*time.Hour, 5*time.Minute)
			},
			func() {
				bal = s.dqRange(q, pby+"(sanset_powerflex_pool_rebalance_bytes_per_second"+ps+")", pk, 6*time.Hour, 5*time.Minute)
			},
		)
		tot, totN := addMaps(rd, w), addMaps(rdN, wN)
		q.mu.Lock()
		p.poolIO, p.poolIOn, p.poolWIO, p.poolWIOn = tot, totN, w, wN
		q.mu.Unlock()
		for k, pts := range reb {
			if since, _, _, ok := riseOf(pts, 10<<20); ok {
				dd.pfSince[k+"/rebuild"] = since
			}
		}
		for k, pts := range bal {
			if since, _, _, ok := riseOf(pts, 10<<20); ok {
				dd.pfSince[k+"/rebalance"] = since
			}
		}
		if t == nil {
			return
		}
		var grew []string
		for k := range tot {
			if pfPoolGrew(ptr(tot, k), ptr(totN, k), ptr(w, k), ptr(wN, k)) {
				grew = append(grew, k)
			}
		}
		sort.Strings(grew)
		for _, k := range grew {
			sys, pool, _ := strings.Cut(k, "/")
			rows, err := t.Rows(q.ctx, `SELECT v.name AS vol, COALESCE(l.naa,'') AS naa FROM pflex_volumes v LEFT JOIN luns l ON l.id = v.lun_id
 WHERE v.system = ? AND v.pool = ? AND v.snapshot = 0`, sys, pool)
			if err != nil || len(rows) == 0 || len(rows) > 2000 {
				continue
			}
			naa := map[string]string{}
			var names []string
			for _, r := range rows {
				naa[rowStr(r, "vol")] = rowStr(r, "naa")
				names = append(names, rowStr(r, "vol"))
			}
			vk := func(l map[string]string) string { return l["volume"] }
			vs := `{system=` + promQ(sys) + `,volume=~` + metricRE(names) + "}"
			m := "sanset_powerflex_volume_"
			var r1, w1, r1N, w1N, rb, wb map[string]float64
			parallel(
				func() { r1 = s.dq(q, "max by (volume) (avg_over_time("+m+"read_iops"+vs+"[15m]))", vk) },
				func() { w1 = s.dq(q, "max by (volume) (avg_over_time("+m+"write_iops"+vs+"[15m]))", vk) },
				func() { r1N = s.dq(q, "max by (volume) (quantile_over_time(0.5, "+m+"read_iops"+vs+"[7d]))", vk) },
				func() { w1N = s.dq(q, "max by (volume) (quantile_over_time(0.5, "+m+"write_iops"+vs+"[7d]))", vk) },
				func() { rb = s.dq(q, "max by (volume) (avg_over_time("+m+"read_bytes_per_second"+vs+"[15m]))", vk) },
				func() { wb = s.dq(q, "max by (volume) (avg_over_time("+m+"write_bytes_per_second"+vs+"[15m]))", vk) },
			)
			now, norm, mb := addMaps(r1, w1), addMaps(r1N, w1N), addMaps(rb, wb)
			var rs []riseRow
			for v, x := range now {
				rs = append(rs, riseRow{id: v, naa: naa[v], now: x, norm: norm[v]})
			}
			r, ok := pickRise(rs, 300)
			if !ok {
				continue
			}
			c := &dellCulprit{Kind: "volume", Name: r.id, NAA: r.naa, Now: r.now, Norm: r.norm, Unit: "IOPS", Share: share(r.now, tot[k]), MB: mb[r.id] / (1 << 20)}
			one := `{system=` + promQ(sys) + `,volume=` + promQ(r.id) + "}"
			var pr, pw map[string][][2]float64
			parallel(
				func() { pr = s.dqRange(q, "max by (volume) ("+m+"read_iops"+one+")", vk, 6*time.Hour, 5*time.Minute) },
				func() { pw = s.dqRange(q, "max by (volume) ("+m+"write_iops"+one+")", vk, 6*time.Hour, 5*time.Minute) },
			)
			c.Since = riseSince(addPts(pr[r.id], pw[r.id]), r.norm, 300)
			s.vmOn(q.ctx, t, c)
			q.mu.Lock()
			dd.pfLoud[k] = c
			q.mu.Unlock()
		}
	}()
}

// pfPoolGrew: the pool's IOPS (reads + writes) or its writes alone at the
// workload-grew ratio over their normal, and at least 300 IOPS more.
func pfPoolGrew(tot, totN, w, wN *float64) bool {
	j := lim().IOPSJump
	up := func(n, m *float64) bool { return n != nil && m != nil && *m > 0 && *n / *m >= j && *n-*m >= 300 }
	return up(tot, totN) || up(w, wN)
}

// pfPoolIOPSCheck is the pool's IOPS, reads + writes as its page shows
// them, warn when they or the writes alone grew; the note names both.
func pfPoolIOPSCheck(tot, totN, w, wN *float64) Check {
	c := iopsCheck(tot, totN)
	if !pfPoolGrew(tot, totN, w, wN) {
		c.State, c.Note = stateOf(tot), ""
		if w != nil {
			c.Note = "reads + writes; writes " + kNum(*w)
		}
		return c
	}
	c.State = "warn"
	c.Note = "reads + writes"
	if tot != nil && totN != nil && *totN > 0 {
		c.Note = ratioText(*tot / *totN) + " its normal (reads + writes)"
	}
	if w != nil && wN != nil && *wN > 0 {
		c.Note += fmt.Sprintf("; writes %s IOPS, normally %s (%s)", kNum(*w), kNum(*wN), ratioText(*w / *wN))
	}
	c.Note += ": the workload grew"
	return c
}

// pfFailedSDS is the PowerFlex disks step's SDS in a bad state, or nil.
func pfFailedSDS(d *Diagnosis) *DiagItem {
	for i := range d.Hops {
		if d.Hops[i].Key != "pf-disk" {
			continue
		}
		for j := range d.Hops[i].Items {
			it := &d.Hops[i].Items[j]
			if c := findCheck(it, "SDS state"); c != nil && c.State == "bad" {
				return it
			}
		}
	}
	return nil
}

func sdsStateOf(it *DiagItem) string {
	if c := findCheck(it, "SDS state"); c != nil && c.Note != "" {
		return c.Note
	}
	return "down"
}

// pfSinceOf is when the pool's rebuild or rebalance began (" since 19:50"), or "".
func pfSinceOf(d *Diagnosis, pool *DiagItem, what string) string {
	if d.dell == nil {
		return ""
	}
	sys := strings.TrimPrefix(pool.Sub, "pool on ")
	return sinceText(d.dell.pfSince[sys+"/"+pool.Name+"/"+what])
}

func pfRebuildWords(d *Diagnosis, p *DiagItem, r *Check, vol *DiagItem, c *Check, failed *DiagItem) (string, string, []string) {
	title := fmt.Sprintf("PowerFlex is rebuilding data in pool %s", p.Name)
	why := "after a disk or node failure"
	first := "In PowerFlex Manager, find which SDS or disk failed and when it will be back."
	if failed != nil {
		st := sdsStateOf(failed)
		title += fmt.Sprintf(": SDS %s is %s", failed.Name, strings.ToLower(st))
		why = fmt.Sprintf("because SDS %s is %s: the copies it held are rebuilt on the other SDSs", failed.Name, strings.ToLower(st))
		first = fmt.Sprintf("Bring SDS %s back (PowerFlex Manager > SDSs: its network, power or SDS service) or replace it; the rebuild then has less to do.", failed.Name)
	}
	detail := fmt.Sprintf("The pool is rebuilding at %s%s %s. Rebuild uses the same disks and network as the VMs, so volume %s answers in %s%s.",
		valText(r.Now, "MB/s"), pfSinceOf(d, p, "rebuild"), why, vol.Name, msText(c.Now), againstNorm(c.Normal))
	return title, detail, []string{first, "If users suffer until it ends, set the pool's rebuild I/O priority to favour application I/O (Dell KB 000059280)."}
}

// pfNewSDS is the SDS taking most of a rebalance (its own traffic check warns).
func pfNewSDS(d *Diagnosis) (*DiagItem, *Check) {
	for i := range d.Hops {
		if d.Hops[i].Key != "pf-disk" {
			continue
		}
		for j := range d.Hops[i].Items {
			it := &d.Hops[i].Items[j]
			if c := findCheck(it, "Rebalance traffic on this SDS"); c != nil && c.State == "warn" {
				return it, c
			}
		}
	}
	return nil, nil
}

func pfRebalanceWords(d *Diagnosis, p *DiagItem, r *Check) (string, string, []string) {
	title := fmt.Sprintf("PowerFlex is rebalancing pool %s", p.Name)
	detail := fmt.Sprintf("The pool is moving data at %s%s, usually after a node or disk was added or removed. Rebalance competes with the VMs' I/O.", valText(r.Now, "MB/s"), pfSinceOf(d, p, "rebalance"))
	if it, c := pfNewSDS(d); it != nil {
		title += fmt.Sprintf(" onto SDS %s", it.Name)
		detail += fmt.Sprintf(" SDS %s takes %s of it (%s): the SDS just added, or the one whose disks changed.", it.Name, valText(c.Now, "MB/s"), strings.SplitN(c.Note, " moves", 2)[0])
	}
	return title, detail, []string{"Let it finish, or lower the pool's rebalance I/O priority until a quiet hour (PowerFlex Manager > storage pool > Rebalance settings)."}
}

func pfPoolLoadWords(d *Diagnosis, p *DiagItem, r *Check) (string, string, []string) {
	title := fmt.Sprintf("PowerFlex pool %s is busier than usual", p.Name)
	detail := fmt.Sprintf("The pool's IOPS is %s. No rebuild or slow disk, so the pool is serving more than usual.", r.Note)
	next := []string{"Find which volumes drive the extra IOPS (LUN list, PowerFlex, sorted by IOPS)."}
	if d.dell == nil {
		return title, detail, next
	}
	c := d.dell.pfLoud[strings.TrimPrefix(p.Sub, "pool on ")+"/"+p.Name]
	if c == nil {
		return title, detail, next
	}
	title += ": " + c.who() + " drives it"
	detail += " " + c.line("the pool's") + " Every volume of the pool shares its disks and SDSs, so they all wait behind it."
	next = []string{c.jobNext("job"),
		fmt.Sprintf("Or give volume %s an IOPS or bandwidth limit on its SDC mapping, or move it to another pool.", c.Name)}
	return title, detail, next
}

// addMaps is a + b key by key (a key in one only keeps its value).
func addMaps(a, b map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(a)+len(b))
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] += v
	}
	return out
}

// addPts adds two series point by point on their shared timestamps (one
// missing: the other alone).
func addPts(a, b [][2]float64) [][2]float64 {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	bv := map[float64]float64{}
	for _, p := range b {
		bv[p[0]] = p[1]
	}
	out := make([][2]float64, 0, len(a))
	for _, p := range a {
		out = append(out, [2]float64{p[0], p[1] + bv[p[0]]})
	}
	return out
}

// --- after the culprit and the timing (diagCulprit) ---

// dellAlsoTags marks the Also lines of a Dell verdict that are not a second
// cause: the steps that follow from it (a busy front end under a group's own
// load, the drives behind cold reads, write pending behind a remote copy),
// and the steps only at their warning line (usual, under their limit).
// Per cause: the hop keys that follow from it.
var dellFollows = map[string][]string{
	"pmax-group-load": {"fe", "tport"}, "pmax-hot-device": {"fe", "tport"}, "pmax-io-limit": {"fe", "tport"}, "pmax-xcopy": {"fe", "tport"},
	"pmax-read-miss":    {"pool"},
	"pmax-rdf-director": {"pool", "group"}, "pmax-srdf-sync": {"pool", "group"},
	"pmax-write-pending": {"group"}, "pmax-wp-limit": {"group"}, "pmax-sg-write-pending": {"group"}, "pmax-srp-full": {"group"},
	"pf-pool-load": {"pf-volume", "pf-disk"}, "pf-rebalance": {"pf-volume"}, "pf-rebuild": {"pf-volume"},
	"pf-sdc-disconnected": {"host-esx", "pf-pool"},
}

func dellAlsoTags(d *Diagnosis, v *Verdict) {
	if v.State != "cause" || !strings.HasPrefix(v.Case, "pmax-") && !strings.HasPrefix(v.Case, "pf-") {
		return
	}
	for i, a := range v.Also {
		for _, h := range d.Hops {
			if h.Status != "suspect" || a != h.Layer+": "+h.Why {
				continue
			}
			switch {
			case v.Case == "pf-sdc-disconnected" && h.Key == "pf-pool":
				v.Also[i] = a + " (shared by every host of the pool, and only this host stalls: the change its stale map cannot follow, not the cause)"
			case slices.Contains(dellFollows[v.Case], h.Key) || h.Key == "host-esx": // DAVG holds the array's time too
				v.Also[i] = a + " (follows from the cause above, not a second cause)"
			case !hopHasBad(h):
				v.Also[i] = a + " (" + usualWords(h) + "not the cause)"
			}
		}
	}
}

// hopHasBad: any check of the step past its limit.
func hopHasBad(h DiagHop) bool {
	for _, it := range h.Items {
		for _, c := range it.Checks {
			if c.State == "bad" {
				return true
			}
		}
	}
	return false
}

// usualWords: "usual for it (normally 66%), under its limit: " when the
// step's warning check is near its normal, else "under its limit: ".
func usualWords(h DiagHop) string {
	for _, it := range h.Items {
		for _, c := range it.Checks {
			if c.State == "warn" && c.Now != nil && c.Normal != nil && *c.Normal > 0 && *c.Now <= 1.3**c.Normal {
				return "usual for it (normally " + valText(c.Normal, c.Unit) + "), under its limit: "
			}
		}
	}
	return "under its limit: "
}

// dellAfterCulprit runs after diagCulprit (diagnose.go): it says one thing
// once where the SDS culprit repeats the PowerFlex rebuild verdict, and puts
// a PowerFlex client cut off from the MDM on its host with the change its
// stale map trips on (not the cause) and what SANset does not know (when it
// lost the MDM: its state comes from the inventory, with no history).
func dellAfterCulprit(d *Diagnosis) {
	v := &d.Verdict
	if v.State != "cause" {
		return
	}
	switch v.Case {
	case "pf-rebuild", "pf-degraded":
		c := v.Culprit
		if c == nil || c.Kind != "sds" {
			return
		}
		tail := "; SDS " + c.Name + " is " + strings.ToLower(c.Detail)
		if strings.Count(v.Title, "SDS "+c.Name+" is") > 1 {
			v.Title = strings.Replace(v.Title, tail, "", 1)
		}
		seen := false
		v.Next = slices.DeleteFunc(v.Next, func(n string) bool {
			dup := strings.HasPrefix(n, "Bring SDS "+c.Name+" back")
			defer func() { seen = seen || dup }()
			return dup && seen
		})
		// The rebuild follows the SDS: never "rebuilding since" before it left.
		if c.Since > 0 {
			v.Detail = rebuildNotBefore(v.Detail, c.Since)
		}
	case "pf-sdc-disconnected":
		if v.When == "" {
			return
		}
		began, change, ok := strings.Cut(v.When, "; what changed: ")
		w := strings.TrimSuffix(began, ".") + "."
		if ok {
			what, at, _ := strings.Cut(strings.TrimSuffix(change, "."), " at ")
			at, _, _ = strings.Cut(at, " (")
			w += fmt.Sprintf(" At %s: %s. Every host of the pool shares that change; only this host stalls, because its client cannot learn where the data moved: it is the trigger, not the cause.", at, what)
		}
		w += " When this client lost the MDM is not recorded (SANset reads its state from the inventory); the latency began at " + clockAt(v.Began) + "."
		v.Detail = strings.Replace(v.Detail, v.When, w, 1)
		v.When = w
	}
}

// rebuildNotBefore: "rebuilding at 401 MB/s since 22:26" becomes "since
// 22:30" when the SDS left at 22:30 (the two reads sit on different steps).
func rebuildNotBefore(detail string, sds int64) string {
	i := strings.Index(detail, " since ")
	if i < 0 || !strings.Contains(detail[:i], "rebuilding at") {
		return detail
	}
	j := i + len(" since ")
	if len(detail) < j+5 {
		return detail
	}
	t, err := time.ParseInLocation("15:04", detail[j:j+5], time.Local)
	if err != nil {
		return detail
	}
	s := time.Unix(sds, 0).Local()
	at := time.Date(s.Year(), s.Month(), s.Day(), t.Hour(), t.Minute(), 0, 0, time.Local)
	if at.Before(s) && s.Sub(at) <= 15*time.Minute {
		return detail[:j] + clockAt(sds) + detail[j+5:]
	}
	return detail
}
