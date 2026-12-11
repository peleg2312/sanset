package api

// PowerMax service levels and the busiest devices behind a director or a
// front-end port.
//
// Service level: sanset_powermax_storage_group_slo_info{array,id,slo}, read
// hourly in the same Unisphere call as the host I/O limits
// (sources/unisphere/slo.go). The expected response times are Dell's
// published targets for PowerMaxOS service levels (H17108, arrays without
// SCM drives): an average the array aims for, not a hard limit.
//
// Busiest devices: the devices of the storage groups masked through the
// port groups that hold the director's (or port's) ports, ranked by their
// own IOPS from the per-device pull (unisphere.device_metrics). Unisphere
// does not count I/O per device per port, so this is "devices that can use
// it, busiest first", which the note on the table says.

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// pmaxSLOTargets: expected average response time per service level, ms.
var pmaxSLOTargets = map[string]float64{
	"diamond":  0.6,
	"platinum": 0.8,
	"gold":     1,
	"silver":   3.6,
	"bronze":   7.2,
}

// pmaxSLOTarget is the expected response time of a level; ok false for
// Optimized, None or a name SANset does not know (no target).
func pmaxSLOTarget(level string) (float64, bool) {
	v, ok := pmaxSLOTargets[strings.ToLower(strings.TrimSpace(level))]
	return v, ok
}

// pmaxSLOText is "Diamond (expects about 0.6 ms)" or "Optimized (no response time target)".
func pmaxSLOText(level string) string {
	if level == "" {
		return ""
	}
	if ms, ok := pmaxSLOTarget(level); ok {
		return fmt.Sprintf("%s (expects about %s ms)", level, trimMs(ms))
	}
	return level + " (no response time target)"
}

func trimMs(v float64) string {
	return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.1f", v), "0"), ".")
}

// pmaxSLOs is the service level of each storage group of an array (empty
// when Unisphere does not give it).
func (s *Server) pmaxSLOs(ctx context.Context, a string) map[string]string {
	out := map[string]string{}
	if s.Metrics == nil {
		return out
	}
	ser, err := s.Metrics.QueryRange(ctx, "last_over_time(sanset_powermax_storage_group_slo_info{array="+promQ(a)+"}[3h])", evalAt(ctx), evalAt(ctx), time.Minute)
	if err != nil {
		return out
	}
	for _, x := range ser {
		if id, lv := x.Labels["id"], x.Labels["slo"]; id != "" && lv != "" && len(x.Points) > 0 {
			out[id] = lv
		}
	}
	return out
}

// pmaxSLOLine is the problem line when a group runs well above its level's
// target: warn at twice the target and at least 1 ms over it, crit at four
// times and 3 ms over (a little over the target is normal on a busy array).
// rt is the group's average response time over the page's range.
func pmaxSLOLine(sg, level string, rt float64) *ObjLine {
	target, ok := pmaxSLOTarget(level)
	if !ok || rt <= 0 || math.IsNaN(rt) {
		return nil
	}
	if !sloOver(rt, target) {
		return nil
	}
	tone := "warn"
	if rt >= 4*target && rt-target >= 3 {
		tone = "crit"
	}
	return &ObjLine{Tone: tone, Text: fmt.Sprintf("%s is running %s ms on average; its %s service level expects about %s ms.", sg, trimMs(rt), level, trimMs(target))}
}

// pmaxGroupRT is the group's average response time over the range: reads and
// writes weighted by their rates when both are known, else the higher.
func pmaxGroupRT(ms []ObjMetric) (float64, bool) {
	avg := func(k string) (float64, bool) {
		for _, m := range ms {
			if m.Key == k && m.Avg != nil {
				return *m.Avg, true
			}
		}
		return 0, false
	}
	w, wok := avg("wrt")
	r, rok := avg("rrt")
	wr, wrok := avg("writes")
	rr, rrok := avg("reads")
	switch {
	case wok && rok && wrok && rrok && wr+rr > 0:
		return (w*wr + r*rr) / (wr + rr), true
	case wok && rok:
		return max(w, r), true
	case wok:
		return w, true
	case rok:
		return r, true
	}
	return 0, false
}

// pmaxGroupsOfPGs is the storage groups masked through these port groups,
// with the child groups of masked parents (they hold the devices).
func pmaxGroupsOfPGs(ctx context.Context, t *topology.Snapshot, a string, pgs []string) map[string]bool {
	only := map[string]bool{}
	if len(pgs) == 0 {
		return only
	}
	ph, args := sqlIn(pgs)
	rows, _ := t.Rows(ctx, `SELECT DISTINCT sg FROM pmax_mviews WHERE array = ? AND pg IN (`+ph+`)`, append([]any{a}, args...)...)
	for _, r := range rows {
		only[rowStr(r, "sg")] = true
	}
	if len(only) > 0 {
		ph2, args2 := sqlIn(keysOf(only))
		kids, _ := t.Rows(ctx, `SELECT DISTINCT g2.sg FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume JOIN pmax_vol_sgs g2 ON g2.volume = g.volume
 WHERE v.array = ? AND g.sg IN (`+ph2+`)`, append([]any{a}, args2...)...)
		for _, r := range kids {
			only[rowStr(r, "sg")] = true
		}
	}
	return only
}

// pmaxBusiestDevices is the "Busiest devices through it" table: the devices
// of these groups, ranked by their own IOPS over the last 15 minutes, the
// first 15. ok false (and a note) when the per-device pull sends nothing.
func (s *Server) pmaxBusiestDevices(ctx context.Context, t *topology.Snapshot, a string, groups map[string]bool, what string) (ObjTable, bool) {
	tb := ObjTable{Key: "topdevs", Title: "Busiest devices behind it", Open: true, Cols: []ObjCol{{Key: "dev", Label: "Device"},
		{Key: "io", Label: "Device IOPS (all ports)", Unit: "iops", Agg: "none", Title: "The device's whole load over every port it is masked through: not its share of this one"},
		{Key: "mbs", Label: "Device MB/s (all ports)", Unit: "MB/s", Agg: "none", Title: "The device's whole load over every port it is masked through"}, {Key: "wrt", Label: "Write ms", Unit: "ms"}, {Key: "rrt", Label: "Read ms", Unit: "ms"},
		{Key: "sg", Label: "Storage group"}, {Key: "vms", Label: "VMs on it", Unit: "count"}, {Key: "vm", Label: "A VM on it"}}}
	if len(groups) == 0 || s.Metrics == nil {
		return tb, false
	}
	ph, args := sqlIn(keysOf(groups))
	devs, _ := t.Rows(ctx, `SELECT v.dev_id, COALESCE(l.naa, v.naa, '') AS naa, min(g.sg) AS sg FROM pmax_volumes v JOIN pmax_vol_sgs g ON g.volume = v.id
 LEFT JOIN luns l ON l.id = v.lun_id WHERE v.array = ? AND g.sg IN (`+ph+`) GROUP BY v.dev_id`, append([]any{a}, args...)...)
	if len(devs) == 0 {
		return tb, false
	}
	asel := "{array=" + promQ(a) + "}"
	io := s.instantBy(ctx, "max by (device) (avg_over_time(sanset_powermax_device_io_rate"+asel+"[15m]))", "device")
	if len(io) == 0 {
		tb.Note = "Per-device numbers are off (Settings > Sources > Per-device numbers), so the busiest storage groups are shown instead."
		return tb, false
	}
	type dv struct {
		id, naa, sg string
		io          float64
	}
	var list []dv
	for _, d := range devs {
		id := rowStr(d, "dev_id")
		if v, ok := io[id]; ok {
			list = append(list, dv{id, rowStr(d, "naa"), rowStr(d, "sg"), v})
		}
	}
	if len(list) == 0 {
		tb.Note = "No per-device numbers for the devices behind it in the last 15 minutes."
		return tb, false
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].io != list[j].io {
			return list[i].io > list[j].io
		}
		return list[i].id < list[j].id
	})
	total := len(list)
	if len(list) > 15 {
		list = list[:15]
	}
	ids, naas := make([]string, 0, len(list)), []string{}
	for _, d := range list {
		ids = append(ids, d.id)
		if d.naa != "" {
			naas = append(naas, d.naa)
		}
	}
	dsel := "{array=" + promQ(a) + ",device=~" + metricRE(ids) + "}"
	mb := s.instantBy(ctx, "max by (device) (avg_over_time(sanset_powermax_device_host_mbs"+dsel+"[15m]))", "device")
	wr := s.instantBy(ctx, "max by (device) (avg_over_time(sanset_powermax_device_write_response_time"+dsel+"[15m]))", "device")
	rr := s.instantBy(ctx, "max by (device) (avg_over_time(sanset_powermax_device_read_response_time"+dsel+"[15m]))", "device")
	vmCount, vmOne := pmaxVMsPerNAA(ctx, t, naas)
	th := lim()
	for _, d := range list {
		dev := cText(d.id)
		if d.naa != "" {
			dev.Href = lunHref(d.naa)
		}
		m, mok := mb[d.id]
		w, wok := wr[d.id]
		r, rok := rr[d.id]
		vm := ObjCell{}
		if x, ok := vmOne[d.naa]; ok {
			vm = cLink(x[1], vmHref(x[0], x[1]))
		}
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{dev, cNum(d.io), optNum(m, mok, ""), optNum(w, wok, toneOver(w, th.SlowMs, 4*th.SlowMs)),
			optNum(r, rok, toneOver(r, th.SlowMs, 4*th.SlowMs)), cLink(d.sg, objHref("pmax-sg", "array", a, "sg", d.sg)), cNum(float64(vmCount[d.naa])), vm}})
	}
	tb.Total = total
	tb.Note = fmt.Sprintf("Last 15 minutes. Devices of the storage groups masked through %s; Unisphere does not count a device's I/O per port, so each number is the device's total over all its ports (they do not add up to the port's own IOPS), busiest first.", what)
	return tb, true
}

// pmaxVMsPerNAA counts the VMs on each device (datastore extent or RDM) and
// names one of them ([vc, vm]).
func pmaxVMsPerNAA(ctx context.Context, t *topology.Snapshot, naas []string) (map[string]int, map[string][2]string) {
	cnt, one := map[string]int{}, map[string][2]string{}
	if len(naas) == 0 {
		return cnt, one
	}
	ph, args := sqlIn(naas)
	rows, _ := t.Rows(ctx, `
SELECT dd.naa AS naa, c.name AS vc, v.name AS vm
  FROM ds_devices dd JOIN vm_datastores vd ON vd.ds_id = dd.ds_id JOIN vms v ON v.id = vd.vm_id JOIN vcenters c ON c.id = v.vc_id
 WHERE dd.naa IN (`+ph+`)
UNION
SELECT l.naa, c.name, v.name
  FROM luns l JOIN vm_rdms r ON r.lun_id = l.id JOIN vms v ON v.id = r.vm_id JOIN vcenters c ON c.id = v.vc_id
 WHERE l.naa IN (`+ph+`)
 ORDER BY 1, 2, 3`, append(args, args...)...)
	for _, r := range rows {
		n := rowStr(r, "naa")
		cnt[n]++
		if _, ok := one[n]; !ok {
			one[n] = [2]string{rowStr(r, "vc"), rowStr(r, "vm")}
		}
	}
	return cnt, one
}

// sloCell is a write ms cell, toned warn when it runs well over the group's
// service level target even below the general slow line.
func sloCell(w float64, ok bool, level, tone string) ObjCell {
	c := optNum(w, ok, tone)
	if ok && tone == "" {
		if t, has := pmaxSLOTarget(level); has && sloOver(w, t) {
			c.Tone = "warn"
			c.Hint = fmt.Sprintf("Over its %s target of about %s ms", level, trimMs(t))
		}
	}
	return c
}

// sloOver: well over a service level's target (twice it and 1 ms over).
func sloOver(rt, target float64) bool { return rt >= 2*target && rt-target >= 1 }
