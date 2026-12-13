package api

// Settings that changed around a VM in the "What changed" window: the
// things someone sets, not the load. Each is read from the numbers that
// carry the setting (a series appears, goes or steps), so the time is when
// SANset first saw it:
//   - NetApp QoS policy group on the VM's LUN or its volume (Harvest
//     qos_workload_labels; the limit from qos_policy_fixed_*), and ONTAP's
//     QoS throttle delay rising with it;
//   - PowerMax host I/O limit on the VM's storage groups
//     (sanset_powermax_sg_host_io_limit_iops / _mbs);
//   - the ESXi device queue depth of the VM's LUNs on its host;
//   - inventory changes on its path (zones, paths, mappings: /api/changes).
// Shown first in the VM page's What changed (Kind config, Before -> After).

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// settingStep finds when a setting's series changed in the window: it appeared
// (before: none), went away (after: none), or stepped from one value to
// another. at is unix seconds; ok false when it held all along.
func settingStep(pts [][2]float64, start, end time.Time, step time.Duration, tol float64) (at int64, before, after float64, appeared, gone, ok bool) {
	if len(pts) == 0 {
		return 0, 0, 0, false, false, false
	}
	first, last := pts[0], pts[len(pts)-1]
	if int64(first[0]) > start.Add(2*step).Unix() {
		return int64(first[0]), 0, last[1], true, false, true
	}
	if int64(last[0]) < end.Add(-2*step).Unix() {
		return int64(last[0]) + int64(step.Seconds()), last[1], 0, false, true, true // gone after the last point it was seen
	}
	same := func(a, b float64) bool { return math.Abs(a-b) <= tol*math.Max(math.Abs(a), math.Abs(b)) }
	i := len(pts) - 1
	for i > 0 && same(pts[i-1][1], last[1]) {
		i--
	}
	if i == 0 {
		return 0, 0, 0, false, false, false
	}
	return int64(pts[i][0]), pts[i-1][1], last[1], false, false, true
}

// vmConfigChanges reads the settings above for the VM's devices.
func (s *Server) vmConfigChanges(ctx context.Context, t *topology.Snapshot, vm *topology.VMDetail, start, end time.Time, step time.Duration) []LoadChange {
	var out []LoadChange
	rng := func(q string) [][2]float64 {
		ser, err := s.Metrics.QueryRange(ctx, q, start, end, step)
		if err != nil || len(ser) == 0 {
			return nil
		}
		return ser[0].Points
	}
	seenVol, seenSG := map[string]bool{}, map[string]bool{}
	var naas []string
	for _, dv := range vmDevices(vm, 8) {
		naas = append(naas, dv[0])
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
			out = append(out, s.naQoSChanges(ctx, n, start, end, step)...)
		case ld.PowerMax != nil:
			for _, sg := range ld.PowerMax.StorageGroups {
				k := ld.PowerMax.Array + "/" + sg
				if seenSG[k] {
					continue
				}
				seenSG[k] = true
				sel := fmt.Sprintf("{array=%s,sg=%s}", pql(ld.PowerMax.Array), pql(sg))
				for _, m := range []struct{ metric, unit string }{{"sanset_powermax_sg_host_io_limit_iops", "IOPS"}, {"sanset_powermax_sg_host_io_limit_mbs", "MB/s"}} {
					at, before, after, appeared, gone, ok := settingStep(rng("max(last_over_time("+m.metric+sel+"[15m]))"), start, end, step, 0.01)
					if !ok {
						continue
					}
					c := LoadChange{Kind: "config", Object: "Storage group " + sg + " (PowerMax " + ld.PowerMax.Array + ")", Since: at, Now: after, Normal: before,
						What: "Host I/O limit", Before: limitText(before, m.unit, appeared), After: limitText(after, m.unit, gone)}
					out = append(out, c)
				}
			}
		}
	}
	// The device queue depth on the VM's host.
	if vm.Host != "" && len(naas) > 0 {
		ser, err := s.Metrics.QueryRange(ctx, "max by (naa) (sanset_esx_lun_queue_depth{vc="+pql(vm.VC)+",host="+pql(vm.Host)+",naa=~"+metricRE(naas)+"})", start, end, step)
		if err == nil {
			for _, x := range ser {
				if at, before, after, appeared, _, ok := settingStep(x.Points, start, end, step, 0.2); ok && !appeared {
					out = append(out, LoadChange{Kind: "config", What: "Device queue depth (DQLEN)", Object: "LUN " + x.Labels["naa"] + " on " + vm.Host,
						Since: at, Now: after, Normal: before, Before: fmt.Sprint(math.Round(before)), After: fmt.Sprint(math.Round(after))})
				}
			}
		}
	}
	// The VM's own settings in vCenter: a CPU limit set or changed, a snapshot
	// taken or grown (delta disks deep). The series appear when set.
	vsel := "{vc=" + pql(vm.VC) + ",vm=" + pql(vm.Name) + "}"
	var vmConfFrom int64 // when the vcenter source's settings read starts in the window (0: not read yet)
	for _, m := range []struct{ metric, what, unit string }{
		{"sanset_vm_cpu_limit_mhz", "CPU limit", "MHz"},
		{"sanset_vm_snapshot_depth", "Snapshot depth (delta disks)", ""},
	} {
		at, before, after, appeared, gone, ok := settingStep(rng("max(last_over_time("+m.metric+vsel+"[15m]))"), start, end, step, 0.01)
		if !ok {
			continue
		}
		b, a := cfgNum(before), cfgNum(after)
		if m.unit != "" {
			b, a = limitText(before, m.unit, appeared), limitText(after, m.unit, gone)
			if appeared {
				b = "unlimited"
			}
			if gone {
				a = "unlimited"
			}
		} else if appeared {
			b = "0"
		}
		c := LoadChange{Kind: "config", What: m.what, Object: "VM " + vm.Name, Since: at, Now: after, Normal: before, Before: b, After: a}
		if appeared && vmConfFrom == 0 {
			vmConfFrom = -1
			if mk := rng("max(last_over_time(sanset_vcenter_vmconf_vms{vc=" + pql(vm.VC) + "}[30m]))"); len(mk) > 0 {
				vmConfFrom = int64(mk[0][0])
			}
		}
		if appeared && vmConfFrom > 0 && at <= vmConfFrom+int64(step.Seconds()) {
			// SANset began reading the VM's settings then: it was already
			// set, since an unknown time (a snapshot "for days").
			c.Before, c.After, c.Since, c.NoHistory = "", a+" (already so when SANset's history of it starts)", start.Unix(), true
		}
		out = append(out, c)
	}
	// Inventory changes on its path (zones, paths, mappings).
	if refs, err := t.RelatedRefs(ctx, "vm", vm.VC+"/"+vm.Name); err == nil && len(refs) > 0 {
		if p, err := t.Changes(ctx, topology.ChangeQuery{Refs: refs, From: start.UTC().Format(time.RFC3339), PathOnly: true}, topology.Page{Limit: 10}); err == nil {
			for _, r := range p.Rows {
				at, _ := time.Parse(time.RFC3339, r.At)
				out = append(out, LoadChange{Kind: "config", What: changeWords(r.Kind, r.Action), Object: r.Object, After: r.Detail, Since: at.Unix()})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b LoadChange) int { return int(a.Since - b.Since) })
	return out
}

func limitText(v float64, unit string, none bool) string {
	if none || v <= 0 {
		return "none"
	}
	return fmt.Sprintf("%s %s", cfgNum(v), unit)
}

func cfgNum(v float64) string {
	if v >= 100 {
		return fmt.Sprintf("%.0f", v)
	}
	return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.1f", v), "0"), ".")
}

// naQoSChanges: a QoS policy group put on, taken off or swapped on the LUN
// or its volume in the window, with its limit, and the throttle delay.
func (s *Server) naQoSChanges(ctx context.Context, n *topology.NALUN, start, end time.Time, step time.Duration) []LoadChange {
	var out []LoadChange
	ser, err := s.Metrics.QueryRange(ctx, "max by (policy_group, lun, path, qtree, file, svm, vserver) (qos_workload_labels{cluster="+pql(n.Cluster)+",volume="+pql(n.Volume)+"})", start, end, step)
	if err != nil {
		return nil
	}
	type held struct {
		pg    string
		pts   [][2]float64
		onLUN bool
	}
	var hs []held
	for _, x := range ser {
		l := x.Labels
		if sv := orStr(l["svm"], l["vserver"]); sv != "" && sv != n.SVM {
			continue
		}
		pg := l["policy_group"]
		if pg == "" || strings.HasPrefix(pg, "_") || len(x.Points) == 0 {
			continue
		}
		lun := l["lun"]
		if lun == "" && l["path"] != "" {
			lun = l["path"][strings.LastIndex(l["path"], "/")+1:]
		}
		switch {
		case lun != "" && lun == n.LUN:
			hs = append(hs, held{pg, x.Points, true})
		case lun == "" && l["qtree"] == "" && l["file"] == "":
			hs = append(hs, held{pg, x.Points, false})
		}
	}
	q := s.readQoS(ctx, n.Cluster, n.SVM, n.Volume)
	limit := func(pg string) string {
		p, ok := q.Policies[pg]
		if !ok {
			return pg
		}
		var lim []string
		if p.MaxIOPS > 0 {
			lim = append(lim, "max "+cfgNum(p.MaxIOPS)+" IOPS")
		}
		if p.MaxMBs > 0 {
			lim = append(lim, "max "+cfgNum(p.MaxMBs)+" MB/s")
		}
		if len(lim) == 0 && p.MaxText != "" {
			lim = append(lim, "max "+p.MaxText)
		}
		if len(lim) == 0 {
			return pg
		}
		return pg + " (" + strings.Join(lim, ", ") + ")"
	}
	for _, h := range hs {
		at, _, _, appeared, gone, ok := settingStep(h.pts, start, end, step, 0.01)
		if !ok || !appeared && !gone {
			continue
		}
		obj := "Volume " + n.Volume
		if h.onLUN {
			obj = "LUN " + n.Volume + "/" + n.LUN
		}
		c := LoadChange{Kind: "config", What: "QoS policy", Object: obj + " (NetApp " + n.Cluster + ")", Since: at}
		if appeared {
			c.Before, c.After = "none", limit(h.pg)
			for _, o := range hs { // swapped: another policy left the same object
				if o.onLUN == h.onLUN && o.pg != h.pg {
					if _, _, _, _, g, ok := settingStep(o.pts, start, end, step, 0.01); ok && g {
						c.Before = limit(o.pg)
					}
				}
			}
		} else {
			c.Before, c.After = limit(h.pg), "none"
		}
		out = append(out, c)
	}
	// ONTAP's QoS throttle delay: the policy holding I/O back.
	sel := `cluster=` + pql(n.Cluster) + `,volume=` + pql(n.Volume) + `,resource=~"(?i)throttle"`
	pts := func() [][2]float64 {
		// By resource, and checked here too: a series of another delay center
		// (disk, CPU) must never count as throttle time.
		ser, err := s.Metrics.QueryRange(ctx, `max by (resource) (avg_over_time({__name__=~"qos_detail_resource_latency|qos_detail_volume_resource_latency",`+sel+`}[5m])) / 1000`, start, end, step)
		if err != nil {
			return nil
		}
		ser = slices.DeleteFunc(ser, func(x Series) bool {
			return !strings.Contains(strings.ToLower(x.Labels["resource"]), "throttle")
		})
		if len(ser) == 0 {
			return nil
		}
		// No sample = no time in the throttle: count it as 0, so a policy
		// that just began holding I/O shows as a rise from nothing.
		have := map[float64]float64{}
		for _, p := range ser[0].Points {
			have[p[0]] = p[1]
		}
		var full [][2]float64
		for t := start; !t.After(end); t = t.Add(step) {
			full = append(full, [2]float64{float64(t.Unix()), have[float64(t.Unix())]})
		}
		return full
	}()
	if since, normal, now, ok := riseOf(pts, 1); ok {
		out = append(out, LoadChange{Kind: "array", What: "QoS throttle delay ms", Host: n.Cluster, Object: "Volume " + n.Volume, Now: now, Normal: normal, Since: since})
	}
	return out
}
