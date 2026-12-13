package api

// What changed, beyond the VM and its host: the objects its LUNs share on
// the array, so a slow VM shows the change that started it, not only its own
// latency (docs/ui-objects.md "What changed"). Stored series only, one range
// query per kind, read over the same window and step as the rest of rises:
//   - NetApp: the LUN's misaligned writes; the other LUNs of its volume and
//     the other volumes of its aggregate whose IOPS or MB/s rose (the busiest
//     two); its aggregate's space crossing up.
//   - PowerMax: the storage group's IOPS jump and read cache hits falling;
//     the hottest device of the group; the pool's (SRP) space crossing up.
//   - PowerFlex: an SDS of the pool changing to a bad state; the pool's
//     rebuild or rebalance starting; the busiest volume of the pool rising.
// Rows are Kind "array" (Host: the system, What: the object and number), or
// "config" for an SDS state. A detective game drops the names of objects
// other than the VM's own (blindScopeRow).

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// scopeRise is one row with what reads the same hours on earlier days
// (usual: the sum of its exprs times scale), so a nightly job on a sibling
// reads "usual at this hour", not as the change.
type scopeRise struct {
	c     LoadChange
	usual []string
	scale float64
	floor float64
}

func (s *Server) scopeRises(ctx context.Context, t *topology.Snapshot, vm *topology.VMDetail, start, end time.Time, step time.Duration, began int64) []scopeRise {
	var out []scopeRise
	win := fmt.Sprintf("[%ds]", int(step.Seconds()))
	off := func(metric, sel string) string { return "max(avg_over_time(" + metric + sel + win + usualOff + "))" }
	row := func(c LoadChange, scale, floor float64, usual ...string) {
		out = append(out, scopeRise{c, usual, scale, floor})
	}
	rng := func(q string) []Series {
		ser, err := s.Metrics.QueryRange(ctx, q, start, end, step)
		if err != nil {
			return nil
		}
		return ser
	}
	// byKey folds series on a key (two pollers, extra labels): the larger value per time.
	byKey := func(ser []Series, key func(map[string]string) string, scale float64) map[string][][2]float64 {
		m := map[string]map[float64]float64{}
		for _, x := range ser {
			k := key(x.Labels)
			if m[k] == nil {
				m[k] = map[float64]float64{}
			}
			for _, p := range x.Points {
				if !math.IsNaN(p[1]) {
					m[k][p[0]] = math.Max(m[k][p[0]], p[1]*scale)
				}
			}
		}
		out := map[string][][2]float64{}
		for k, pts := range m {
			l := make([][2]float64, 0, len(pts))
			for t, v := range pts {
				l = append(l, [2]float64{t, v})
			}
			slices.SortFunc(l, func(a, b [2]float64) int { return int(a[0] - b[0]) })
			out[k] = l
		}
		return out
	}
	addSum := func(a, b [][2]float64) [][2]float64 {
		m := map[float64]float64{}
		for _, l := range [][][2]float64{a, b} {
			for _, p := range l {
				m[p[0]] += p[1]
			}
		}
		out := make([][2]float64, 0, len(m))
		for t, v := range m {
			out = append(out, [2]float64{t, v})
		}
		slices.SortFunc(out, func(a, b [2]float64) int { return int(a[0] - b[0]) })
		return out
	}
	// top2 adds the two biggest risers of a set of objects (ratio to normal).
	type riser struct {
		name               string
		since              int64
		normal, now, ratio float64
	}
	top := func(m map[string][][2]float64, floor float64, skip func(string) bool) []riser {
		var rs []riser
		for k, pts := range m {
			if skip(k) {
				continue
			}
			if since, normal, now, ok := riseOf(pts, floor); ok {
				rs = append(rs, riser{k, since, normal, now, now / math.Max(normal, 1)})
			}
		}
		slices.SortFunc(rs, func(a, b riser) int {
			if a.ratio != b.ratio {
				return map[bool]int{true: -1, false: 1}[a.ratio > b.ratio]
			}
			return strings.Compare(a.name, b.name)
		})
		return rs[:min(2, len(rs))]
	}
	seenVol, seenSG, seenPool := map[string]bool{}, map[string]bool{}, map[string]bool{}
	// The VM's datastores filling up (used % crossing up).
	for _, ds := range vm.Datastores {
		dsel := fmt.Sprintf("{vc=%s,datastore=%s}", pql(vm.VC), pql(ds.Name))
		free, capb := rng("max(avg_over_time(sanset_datastore_free_bytes"+dsel+win+"))"), rng("max(avg_over_time(sanset_datastore_capacity_bytes"+dsel+win+"))")
		if pct := ratioPts(free, capb); pct != nil {
			for i := range pct {
				pct[i][1] = 100 - pct[i][1]
			}
			if since, normal, now, ok := crossUp(pct, 3); ok {
				row(LoadChange{Kind: "array", Host: vm.VC, What: "datastore " + ds.Name + " space used %", Object: "datastore " + ds.Name, Now: math.Round(now), Normal: math.Round(normal), Since: since}, 1, 0)
			} else if now := pct[len(pct)-1][1]; startsLate(pct, start, step) && now >= 85 {
				// Full already when its history starts: no fill time to invent.
				row(LoadChange{Kind: "array", Host: vm.VC, What: "datastore " + ds.Name + " space used % (already this full when its history starts)", Object: "datastore " + ds.Name,
					Now: math.Round(now), Normal: math.Round(now), Since: start.Unix(), NoHistory: true}, 1, 0)
			}
		}
	}
	for _, dv := range vmDevices(vm, 4) {
		ld, err := t.LUN(ctx, dv[0])
		if err != nil || ld == nil {
			continue
		}
		switch {
		case ld.NetApp != nil && ld.NetApp.Volume != "":
			n := ld.NetApp
			k := n.Cluster + "/" + n.Volume
			if seenVol[k] {
				continue
			}
			seenVol[k] = true
			lsel := fmt.Sprintf("{cluster=%s,volume=%s,lun=%s}", pql(n.Cluster), pql(n.Volume), pql(n.LUN))
			if ser := rng("max(avg_over_time(lun_write_partial_blocks" + lsel + win + "))"); len(ser) > 0 {
				if since, normal, now, ok := riseOf(ser[0].Points, 10); ok {
					row(LoadChange{Kind: "array", Host: n.Cluster, What: "LUN " + n.LUN + " misaligned writes %", Object: "LUN " + n.LUN, Now: now, Normal: normal, Since: since}, 1, 10, off("lun_write_partial_blocks", lsel))
				}
			}
			// The LUNs of its volume, and the volumes of its aggregate.
			lk := func(l map[string]string) string { return l["volume"] + "/" + l["lun"] }
			vsel := fmt.Sprintf("{cluster=%s,volume=%s}", pql(n.Cluster), pql(n.Volume))
			ios := byKey(rng("max by ("+naLUNBy+") "+naOps(func(m string) string { return "avg_over_time(" + m + vsel + win + ")" })), lk, 1)
			mbs := byKey(rng("max by ("+naLUNBy+") (avg_over_time(lun_write_data"+vsel+win+"))"), lk, 1.0/(1<<20))
			rmb := byKey(rng("max by ("+naLUNBy+") (avg_over_time(lun_read_data"+vsel+win+"))"), lk, 1.0/(1<<20))
			for k, p := range mbs {
				mbs[k] = addSum(p, rmb[k])
			}
			own := n.Volume + "/" + n.LUN
			sib := func(k string) string { // "volume/lun" -> its selector
				v, l, _ := strings.Cut(k, "/")
				return fmt.Sprintf("{cluster=%s,volume=%s,lun=%s}", pql(n.Cluster), pql(v), pql(l))
			}
			notOwn := func(k string) bool { return k == own || strings.HasSuffix(k, "/") }
			for _, r := range top(ios, 1000, notOwn) {
				_, l, _ := strings.Cut(r.name, "/")
				row(LoadChange{Kind: "array", Host: n.Cluster, What: "LUN " + l + " (same volume) IOPS", Object: "LUN " + l, Now: round2(r.now), Normal: r.normal, Since: r.since}, 1, 1000, off("lun_read_ops", sib(r.name)), off("lun_write_ops", sib(r.name)))
			}
			for _, r := range top(mbs, 50, notOwn) {
				_, l, _ := strings.Cut(r.name, "/")
				row(LoadChange{Kind: "array", Host: n.Cluster, What: "LUN " + l + " (same volume) MB/s", Object: "LUN " + l, Now: round2(r.now), Normal: r.normal, Since: r.since}, 1.0/(1<<20), 50, off("lun_read_data", sib(r.name)), off("lun_write_data", sib(r.name)))
			}
			if n.Aggr != "" && !seenPool[n.Cluster+"/"+n.Aggr] {
				seenPool[n.Cluster+"/"+n.Aggr] = true
				asel := fmt.Sprintf("{cluster=%s,aggr=%s}", pql(n.Cluster), pql(n.Aggr))
				// space crossing up: used / total, percent
				used, total := rng("max(avg_over_time(aggr_space_used"+asel+win+"))"), rng("max(avg_over_time(aggr_space_total"+asel+win+"))")
				if pct := ratioPts(used, total); pct != nil {
					if since, normal, now, ok := crossUp(pct, 3); ok {
						row(LoadChange{Kind: "array", Host: n.Cluster, What: "aggregate " + n.Aggr + " space used %", Object: "aggregate " + n.Aggr, Now: math.Round(now), Normal: math.Round(normal), Since: since}, 1, 0)
					}
				}
				var vols []string
				if ser, err := s.Metrics.QueryRange(ctx, "max by (svm, volume, aggr) (last_over_time(volume_labels{cluster="+pql(n.Cluster)+"}[2h]))", end, end, time.Minute); err == nil {
					for _, x := range ser {
						if x.Labels["aggr"] == n.Aggr && x.Labels["volume"] != n.Volume {
							vols = append(vols, x.Labels["volume"])
						}
					}
				}
				if len(vols) > 0 && len(vols) <= 500 {
					slices.Sort(vols)
					vols = slices.Compact(vols)
					osel := fmt.Sprintf("{cluster=%s,volume=~%s}", pql(n.Cluster), metricRE(vols))
					vk := func(l map[string]string) string { return l["volume"] }
					vio := byKey(rng("sum by (volume) (max by ("+naLUNBy+") "+naOps(func(m string) string { return "avg_over_time(" + m + osel + win + ")" })+")"), vk, 1)
					for _, r := range top(vio, 1000, func(v string) bool { return v == n.Volume }) {
						row(LoadChange{Kind: "array", Host: n.Cluster, What: "volume " + r.name + " (same aggregate) IOPS", Object: "volume " + r.name, Now: round2(r.now), Normal: r.normal, Since: r.since}, 1, 1000, off("volume_total_ops", fmt.Sprintf("{cluster=%s,volume=%s}", pql(n.Cluster), pql(r.name))))
					}
				}
			}
		case ld.PowerMax != nil:
			pm := ld.PowerMax
			for _, sg := range pm.StorageGroups {
				k := pm.Array + "/" + sg
				if seenSG[k] {
					continue
				}
				seenSG[k] = true
				gsel := fmt.Sprintf("{array=%s,id=%s}", pql(pm.Array), pql(sg))
				if ser := rng("max(avg_over_time(sanset_powermax_storage_group_host_ios" + gsel + win + "))"); len(ser) > 0 {
					if since, normal, now, ok := riseOf(ser[0].Points, 2000); ok {
						row(LoadChange{Kind: "array", Host: arrayName(pm.Array), What: "storage group " + sg + " IOPS", Object: "storage group " + sg, Now: math.Round(now), Normal: normal, Since: since}, 1, 2000, off("sanset_powermax_storage_group_host_ios", gsel))
					}
				}
				if ser := rng("max(avg_over_time(sanset_powermax_storage_group_read_hit_percent" + gsel + win + "))"); len(ser) > 0 {
					if since, normal, now, ok := fallOf(ser[0].Points, 15); ok {
						row(LoadChange{Kind: "array", Host: arrayName(pm.Array), What: "storage group " + sg + " read cache hits %", Object: "storage group " + sg, Now: math.Round(now), Normal: normal, Since: since}, 1, 0)
					}
				}
				// The hottest device of the group, by IOPS and by MB/s.
				gk := topology.GroupKey{Array: pm.Array, Group: sg}
				gd, err := t.GroupDevices(ctx, []topology.GroupKey{gk}, 400)
				if err != nil || len(gd[gk]) == 0 || len(gd[gk]) > 400 {
					continue
				}
				var ids []string
				for _, d := range gd[gk] {
					ids = append(ids, d.DevID)
				}
				dsel := fmt.Sprintf("{array=%s,device=~%s}", pql(pm.Array), metricRE(ids))
				dk := func(l map[string]string) string { return l["device"] }
				dio := byKey(rng("max by (device) (avg_over_time(sanset_powermax_device_io_rate"+dsel+win+"))"), dk, 1)
				dmb := byKey(rng("max by (device) (avg_over_time(sanset_powermax_device_host_mbs"+dsel+win+"))"), dk, 1)
				none := func(string) bool { return false }
				if r := top(dio, 1000, none); len(r) > 0 {
					row(LoadChange{Kind: "array", Host: arrayName(pm.Array), What: "device " + r[0].name + " (group " + sg + ") IOPS", Object: "device " + r[0].name, Now: math.Round(r[0].now), Normal: r[0].normal, Since: r[0].since}, 1, 1000, off("sanset_powermax_device_io_rate", fmt.Sprintf("{array=%s,device=%s}", pql(pm.Array), pql(r[0].name))))
				}
				if r := top(dmb, 50, none); len(r) > 0 {
					row(LoadChange{Kind: "array", Host: arrayName(pm.Array), What: "device " + r[0].name + " (group " + sg + ") MB/s", Object: "device " + r[0].name, Now: round2(r[0].now), Normal: r[0].normal, Since: r[0].since}, 1, 50, off("sanset_powermax_device_host_mbs", fmt.Sprintf("{array=%s,device=%s}", pql(pm.Array), pql(r[0].name))))
				}
			}
			if !seenPool[pm.Array] {
				seenPool[pm.Array] = true
				asel := fmt.Sprintf("{array=%s}", pql(pm.Array))
				// The group of the array whose load rose most (a writer filling the cache, a scan on the front end).
				gk := func(l map[string]string) string { return l["id"] }
				notMine := func(id string) bool { return slices.Contains(pm.StorageGroups, id) }
				for _, x := range []struct {
					m, unit string
					floor   float64
				}{{"sanset_powermax_storage_group_host_mbs", "MB/s", 100}, {"sanset_powermax_storage_group_host_ios", "IOPS", 5000}} {
					if r := top(byKey(rng("max by (id) (avg_over_time("+x.m+asel+win+"))"), gk, 1), x.floor, notMine); len(r) > 0 {
						row(LoadChange{Kind: "array", Host: arrayName(pm.Array), What: "storage group " + r[0].name + " (same array) " + x.unit, Object: "storage group " + r[0].name, Now: math.Round(r[0].now), Normal: r[0].normal, Since: r[0].since}, 1, x.floor, off(x.m, fmt.Sprintf("{array=%s,id=%s}", pql(pm.Array), pql(r[0].name))))
					}
				}
				if pct := ratioPts(rng("max(avg_over_time(sanset_powermax_srp_used_bytes"+asel+win+"))"), rng("max(avg_over_time(sanset_powermax_srp_capacity_bytes"+asel+win+"))")); pct != nil {
					if since, normal, now, ok := crossUp(pct, 3); ok {
						row(LoadChange{Kind: "array", Host: arrayName(pm.Array), What: "pool (SRP) space used %", Object: "pool (SRP)", Now: math.Round(now), Normal: math.Round(normal), Since: since}, 1, 0)
					}
				}
			}
		case ld.PowerFlex != nil && ld.PowerFlex.Pool != "":
			pf := ld.PowerFlex
			k := pf.System + "/" + pf.Pool
			if seenPool[k] {
				continue
			}
			seenPool[k] = true
			psel := fmt.Sprintf("{system=%s,pool=%s}", pql(pf.System), pql(pf.Pool))
			for _, x := range []struct{ m, what string }{{"sanset_powerflex_pool_rebuild_bytes_per_second", "rebuild MB/s"}, {"sanset_powerflex_pool_rebalance_bytes_per_second", "rebalance MB/s"}} {
				if ser := rng("max(avg_over_time(" + x.m + psel + win + "))"); len(ser) > 0 {
					pts := make([][2]float64, len(ser[0].Points))
					for i, p := range ser[0].Points {
						pts[i] = [2]float64{p[0], p[1] / (1 << 20)}
					}
					if since, normal, now, ok := riseOf(pts, 20); ok {
						row(LoadChange{Kind: "array", Host: pf.System, What: "pool " + pf.Pool + " " + x.what, Object: "pool " + pf.Pool, Now: math.Round(now), Normal: math.Round(normal), Since: since}, 1.0/(1<<20), 20, off(x.m, psel))
					}
				}
			}
			vk := func(l map[string]string) string { return l["volume"] }
			vio := byKey(rng("max by (volume) (avg_over_time(sanset_powerflex_volume_write_iops"+psel+win+"))"), vk, 1)
			rio := byKey(rng("max by (volume) (avg_over_time(sanset_powerflex_volume_read_iops"+psel+win+"))"), vk, 1)
			for v, p := range vio {
				vio[v] = addSum(p, rio[v])
			}
			if r := top(vio, 1000, func(v string) bool { return v == pf.Name }); len(r) > 0 {
				row(LoadChange{Kind: "array", Host: pf.System, What: "volume " + r[0].name + " (same pool) IOPS", Object: "volume " + r[0].name, Now: math.Round(r[0].now), Normal: r[0].normal, Since: r[0].since}, 1, 1000, off("sanset_powerflex_volume_write_iops", fmt.Sprintf("{system=%s,volume=%s}", pql(pf.System), pql(r[0].name))), off("sanset_powerflex_volume_read_iops", fmt.Sprintf("{system=%s,volume=%s}", pql(pf.System), pql(r[0].name))))
			}
			// An SDS of the system changing to a bad state (it appears in a state).
			ser := rng("max by (system, sds, state) (last_over_time(sanset_powerflex_sds_state{system=" + pql(pf.System) + "}[15m]))")
			for _, x := range ser {
				st := x.Labels["state"]
				if !sdsBad(st) {
					continue
				}
				if at, _, _, appeared, _, ok := settingStep(x.Points, start, end, step, 0.01); ok && appeared {
					row(LoadChange{Kind: "config", What: "SDS state", Object: "SDS " + x.Labels["sds"] + " (PowerFlex " + pf.System + ")", Before: "connected", After: st, Since: at}, 1, 0)
				}
			}
		}
	}
	return append(out, s.moreScopeRises(ctx, t, vm, start, end, step, began)...)
}

// crossUp: a level (space used %) that stepped up by at least delta points
// against the first half of the window: since is the first point of the run
// at the end that stays above the middle of the step. riseOf asks for 1.5x,
// which a space percent (76 to 96) never makes.
func crossUp(pts [][2]float64, delta float64) (since int64, normal, now float64, ok bool) {
	if len(pts) < 6 {
		return 0, 0, 0, false
	}
	vals := make([]float64, 0, len(pts)/2)
	for _, p := range pts[:len(pts)/2] {
		vals = append(vals, p[1])
	}
	base := median(vals)
	now = pts[len(pts)-1][1]
	if now < base+delta {
		return 0, 0, 0, false
	}
	mid := (base + now) / 2
	i := len(pts) - 1
	for i > 0 && pts[i-1][1] >= mid {
		i--
	}
	if i == 0 {
		return 0, 0, 0, false
	}
	return int64(pts[i][0]), round2(base), now, true
}

// ratioPts: a/b in percent at each time both have.
func ratioPts(a, b []Series) [][2]float64 {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	tot := map[float64]float64{}
	for _, p := range b[0].Points {
		tot[p[0]] = p[1]
	}
	var out [][2]float64
	for _, p := range a[0].Points {
		if t := tot[p[0]]; t > 0 {
			out = append(out, [2]float64{p[0], 100 * p[1] / t})
		}
	}
	return out
}

// blindScopeRow: in a detective game a row naming another LUN, volume,
// device or SDS (the case's root) keeps its number, not the name.
func blindScopeRow(c LoadChange, own []string) LoadChange {
	for _, o := range own {
		if c.Object == o {
			return c
		}
	}
	switch {
	case strings.Contains(c.What, "(same volume)"):
		c.What, c.Object = "a LUN in the same volume "+lastWord(c.What), ""
	case strings.Contains(c.What, "(same aggregate)"):
		c.What, c.Object = "a volume on the same aggregate "+lastWord(c.What), ""
	case strings.Contains(c.What, "(same pool)"):
		c.What, c.Object = "a volume in the same pool "+lastWord(c.What), ""
	case strings.Contains(c.What, "(same array)"):
		c.What, c.Object = "a storage group on the same array "+lastWord(c.What), ""
	case strings.Contains(c.What, " CPU domain "): // the domain names the kind of work
		c.What = strings.SplitN(c.What, " CPU domain ", 2)[0] + " a CPU domain %"
	case strings.Contains(c.What, " XCOPY "):
		c.What = strings.SplitN(c.What, " XCOPY ", 2)[0] + " a background counter MB/s"
	case strings.HasPrefix(c.What, "FC port ") && strings.Contains(c.What, " link errors"):
		c.What = strings.SplitN(c.What, " link errors", 2)[0] + " a port counter"
	case strings.Contains(c.What, "(already this full"):
		c.What = strings.SplitN(c.What, " (already", 2)[0]
	case strings.HasPrefix(c.What, "device "):
		c.What, c.Object = "a device of the same group "+lastWord(c.What), ""
	}
	return c
}

func lastWord(s string) string { return s[strings.LastIndex(s, " ")+1:] }
