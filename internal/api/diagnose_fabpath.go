package api

// Fabric causes read from numbers the MDS collector already stores
// (docs/diagnosis.md; research: Cisco SAN Analytics flow metrics and the
// MDS congestion counters). Nothing new is asked of a switch.
//
//   - fab-timeout-drops: frames the switch threw away on a port of the VM's
//     path after waiting past the congestion-drop or no-credit-drop timeout
//     (sanset_mds_port_timeout_discards_total, last hour). Each one is a SCSI
//     timeout and a retry on the host.
//   - fab-path-aborts: I/Os on one of the VM's host-to-array paths ending in
//     an abort (ABTS) or a failed exchange (SAN Analytics ITL, summed per path:
//     sanset_mds_path_errors_total).
//   - fab-write-host-delay: after the array asks for write data (XFER_RDY),
//     the host side takes long to send it (sanset_mds_path_write_host_delay_us_total
//     against the write completion time; NX-OS 9.2(2)+).
//
// The path series are labelled by FCID; the VM's own flows (the cached flow
// set) give the FCIDs, so every query is filtered to the VM's switches,
// initiators and targets.

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// Limits of the fabric path checks (research: Cisco edge sample thresholds).
const (
	discWarn, discBad    = 1.0, 50.0 // timeout discards in the last hour
	abortsBad            = 5.0       // aborted or failed I/Os per 15 minutes on one path
	whdMinMs, whdShare   = 1.0, 0.5  // write host delay: at least this, and this share of the write completion time
	pathRateWindow       = "30m"     // the ITL read is every 15 minutes: two reads per window
	pathRateWindowPer15m = 900.0     // rate per second -> per 15 minutes
)

// fiOfPort: for each "switch port" of the VM's host side, the FI that lands
// on it ("FI-A ucs-03"); for the array side, the array port.
func fiOfPort(paths []topology.PathRow) map[string]string {
	out := map[string]string{}
	for _, p := range paths {
		if p.Switch != "" && p.UCSDomain != "" {
			out[p.Switch+" "+p.SwitchPort] = "FI-" + p.FISide + " " + p.UCSDomain
		}
		for _, t := range p.Targets {
			if t.Switch != "" && t.FEPort != "" {
				out[t.Switch+" "+t.SwitchPort] = "array port " + t.FEPort
			}
		}
	}
	return out
}

// timeoutDropChecks adds the last hour's timeout discards to the host-side
// and array-side switch ports.
func (s *Server) timeoutDropChecks(ctx context.Context, d *topology.VMDetail, hops ...*DiagHop) {
	var sws, pts []string
	for _, h := range hops {
		if h == nil {
			continue
		}
		for _, it := range h.Items {
			sw, pt, _ := strings.Cut(it.Name, " ")
			sws, pts = append(sws, sw), append(pts, pt)
		}
	}
	if len(sws) == 0 {
		return
	}
	sel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(pts)))
	m, _ := s.instant(ctx, "max by (instance, port) ("+counterInc("sanset_mds_port_timeout_discards_total", sel, "1h")+")", func(l map[string]string) string { return l["instance"] + " " + l["port"] })
	what := fiOfPort(d.Paths)
	for _, h := range hops {
		if h == nil {
			continue
		}
		for i := range h.Items {
			it := &h.Items[i]
			v, ok := m[it.Name]
			if !ok {
				continue
			}
			it.Checks = append(it.Checks, timeoutDropCheck(v, h.Key == "host-port", what[it.Name]))
			it.Status = worst(it.Checks)
		}
	}
}

// timeoutDropCheck: frames dropped in the last hour after a timeout. Pure, for tests.
func timeoutDropCheck(v float64, hostSide bool, what string) Check {
	c := limitCheck("Timeout discards, last hour", "count", &v, nil, discWarn, discBad)
	if c.State != "warn" && c.State != "bad" {
		return c
	}
	if hostSide {
		c.Note = "frames toward the host waited past the drop timeout: the FI uplink or the hosts behind it take them too slowly"
		if what != "" {
			c.Note = fmt.Sprintf("frames toward %s waited past the drop timeout: the FI or the hosts behind it take them too slowly", what)
		}
	} else {
		c.Note = "frames toward the array port waited past the drop timeout: the array port takes them too slowly"
		if what != "" {
			c.Note = fmt.Sprintf("frames toward %s waited past the drop timeout: it takes them too slowly", what)
		}
	}
	return c
}

// pathNums is one host-to-array path's numbers over the window (per second,
// except the per-sequence delays).
type pathNums struct {
	errs                      float64 // aborts + failures per second
	timedW, ectW              float64 // timed write I/Os and their completion time (µs) per second
	hostDelay, arrDelay, seqs float64 // write delay µs per second, write sequences per second
	hasDelay                  bool
}

// pathErrorChecks adds, to each of the VM's flows, the aborted or failed
// I/Os on that path and the write data delay split (host side, array side).
func (s *Server) pathErrorChecks(ctx context.Context, t *topology.Snapshot, d *topology.VMDetail, fh *DiagHop) {
	rows := s.allFlows(t)
	if len(rows) == 0 {
		return
	}
	mine := map[string]bool{}
	fiOf := map[string]string{}
	for _, p := range d.Paths {
		if p.WWPN != "" {
			mine[strings.ToLower(p.WWPN)] = true
			if p.UCSDomain != "" {
				fiOf[strings.ToLower(p.WWPN)] = "FI-" + p.FISide + " " + p.UCSDomain
			}
		}
	}
	type at struct {
		item int
		row  *FlowRow
	}
	var ats []at
	var sws, inits, tgts []string
	for i := range fh.Items {
		it := &fh.Items[i]
		for j := range rows {
			r := &rows[j]
			if mine[strings.ToLower(r.Initiator.WWPN)] && it.Link == flowLink(r.Switch, r.Initiator.WWPN) && strings.HasSuffix(it.Name, flowTargetName(r)) {
				if r.Initiator.FCID != "" && r.Target.FCID != "" {
					ats = append(ats, at{i, r})
					sws, inits, tgts = append(sws, r.Switch), append(inits, r.Initiator.FCID), append(tgts, r.Target.FCID)
				}
				break
			}
		}
	}
	if len(ats) == 0 {
		return
	}
	sel := fmt.Sprintf("{instance=~%s,initiator=~%s,target=~%s}", metricRE(uniq(sws)), metricRE(uniq(inits)), metricRE(uniq(tgts)))
	key := func(l map[string]string) string {
		return l["instance"] + "|" + l["initiator"] + "|" + l["target"] + "|" + l["side"] + "|" + l["op"]
	}
	q := func(metric, by string) map[string]float64 {
		m, _ := s.instant(ctx, fmt.Sprintf("sum by (instance, initiator, target, side%s) (rate(sanset_mds_path_%s%s[%s]))", by, metric, sel, pathRateWindow), key)
		return m
	}
	var errs, timed, ect, hd, ad, seqs map[string]float64
	parallel(
		func() { errs = q("errors_total", "") },
		func() { timed = q("timed_ios_total", ", op") },
		func() { ect = q("ect_us_total", ", op") },
		func() { hd = q("write_host_delay_us_total", "") },
		func() { ad = q("write_array_delay_us_total", "") },
		func() { seqs = q("write_seqs_total", "") },
	)
	// One path per switch, initiator and target: the initiator side when the
	// switch reports both ends.
	nums := map[string]*pathNums{}
	add := func(m map[string]float64, f func(p *pathNums, op string, v float64)) {
		for k, v := range m {
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			p := strings.Split(k, "|")
			id := strings.Join(p[:4], "|")
			if nums[id] == nil {
				nums[id] = &pathNums{}
			}
			f(nums[id], p[4], v)
		}
	}
	add(timed, func(p *pathNums, op string, v float64) {
		if op == "write" {
			p.timedW += v
		}
	})
	add(ect, func(p *pathNums, op string, v float64) {
		if op == "write" {
			p.ectW += v
		}
	})
	add(errs, func(p *pathNums, _ string, v float64) { p.errs += v })
	add(hd, func(p *pathNums, _ string, v float64) { p.hostDelay += v; p.hasDelay = true })
	add(ad, func(p *pathNums, _ string, v float64) { p.arrDelay += v })
	add(seqs, func(p *pathNums, _ string, v float64) { p.seqs += v })

	var per []*pathNums
	for _, a := range ats {
		id := a.row.Switch + "|" + a.row.Initiator.FCID + "|" + a.row.Target.FCID + "|"
		p := nums[id+"initiator"]
		if p == nil {
			p = nums[id+"target"]
		}
		per = append(per, p)
	}
	for i, a := range ats {
		it := &fh.Items[a.item]
		if per[i] == nil {
			continue
		}
		var others []*pathNums
		for j, o := range per {
			if j != i && o != nil {
				others = append(others, o)
			}
		}
		it.Checks = append(it.Checks, pathAbortCheck(*per[i], others))
		if c, ok := writeHostDelayCheck(*per[i], fiOf[strings.ToLower(a.row.Initiator.WWPN)]); ok {
			it.Checks = append(it.Checks, c...)
		}
		it.Status = worst(it.Checks)
	}
}

// pathAbortCheck: aborted or failed I/Os per 15 minutes on one path, and
// how the VM's other paths stand. Pure, for tests.
func pathAbortCheck(p pathNums, others []*pathNums) Check {
	v := p.errs * pathRateWindowPer15m
	c := Check{Label: "Aborted or failed I/Os (per 15 min)", Unit: "count", Now: &v, Warn: 1, Bad: abortsBad, State: "ok"}
	switch {
	case v >= abortsBad:
		c.State = "bad"
	case v >= 1:
		c.State = "warn"
	}
	if c.State == "ok" {
		return c
	}
	clean := 0
	for _, o := range others {
		if o.errs*pathRateWindowPer15m < 1 {
			clean++
		}
	}
	switch {
	case len(others) == 0:
		c.Note = "the switch sees I/Os on this path end in an abort or a failed exchange"
	case clean == len(others):
		c.Note = fmt.Sprintf("the VM's other %d %s clean: the trouble is on this path", len(others), plural2(len(others), "path is", "paths are"))
	default:
		c.Note = fmt.Sprintf("%d of the VM's other %d paths have them too", len(others)-clean, len(others))
	}
	return c
}

// writeHostDelayCheck: after the array asks for write data (XFER_RDY), how
// long the host side takes to send it, against the write completion time,
// and the array's own wait to ask. Pure, for tests.
func writeHostDelayCheck(p pathNums, fi string) ([]Check, bool) {
	if !p.hasDelay || p.seqs <= 0 {
		return nil, false
	}
	host := p.hostDelay / p.seqs / 1000
	arr := p.arrDelay / p.seqs / 1000
	c := Check{Label: "Write data wait on the host side (after XFER_RDY)", Unit: "ms", Now: &host, Warn: whdMinMs, Bad: whdMinMs, State: "ok"}
	a := Check{Label: "Write data wait on the array side (asking for data)", Unit: "ms", Now: &arr, State: "ok"}
	if p.timedW > 0 {
		ectW := p.ectW / p.timedW / 1000
		share := host / math.Max(ectW, 0.001)
		if host >= whdMinMs && share >= whdShare && host > arr {
			c.State = "bad"
			c.Note = fmt.Sprintf("the host takes %s to send each write's data, %.0f%% of the write completion time (%s); the array asks for it in %s", msText(&host), math.Min(share, 1)*100, msText(&ectW), msText(&arr))
			if fi != "" {
				c.Note += "; via " + fi
			}
		}
	}
	return []Check{c, a}, true
}

// fabPathVerdict rules in the fabric path causes. Called after the switch
// port causes (credit loss, slow drain, CRC: a port at fault is named first,
// and caseDeps makes these its side effects) and before fab-between, which
// these explain more precisely.
func fabPathVerdict(d *Diagnosis, slow bool, find func(k, label string, states ...string) (*DiagItem, *Check), set func(key, code, title, detail string, next ...string)) {
	if !slow {
		return
	}
	// Timeout discards: the worse side first.
	type hit struct {
		side string
		it   *DiagItem
		c    *Check
	}
	var hits []hit
	for _, side := range []string{"host-port", "array-port"} {
		if it, c := find(side, "Timeout discards, last hour", "bad", "warn"); it != nil {
			hits = append(hits, hit{side, it, c})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return deref(hits[i].c.Now) > deref(hits[j].c.Now) })
	if len(hits) > 0 {
		h := hits[0]
		where := strings.TrimPrefix(h.it.Sub, "to the ") // "host (FI uplink)", "array port"
		if _, x, ok := strings.Cut(h.c.Note, "frames toward "); ok {
			where, _, _ = strings.Cut(x, " waited")
		}
		where = "toward " + where
		fix := "Find what that port waits on: its TxWait in the switch-port step of this page and in the port's history (Fabric page), then the hosts and VMs behind it that read more than the link drains (Hosts and VMs list, sort by MB/s)."
		if h.side == "array-port" {
			fix = "Check the array port on that link (Congestion page, the array's port busy % and errors): it takes frames too slowly."
		}
		set(h.side, "fab-timeout-drops", fmt.Sprintf("%s (%s) dropped %s frames in the last hour after waiting too long", h.it.Name, where, num(h.c.Now)),
			fmt.Sprintf("The switch throws away frames it could not send within the drop timeout (500 ms congestion-drop by default, or the no-credit-drop timeout): %s. Every dropped frame turns into a SCSI timeout and a retry on the host, so some of this VM's I/Os take seconds while the averages look only a little higher.", h.c.Note),
			fix,
			"On the switch: show interface "+strings.TrimPrefix(h.it.Name, strings.SplitN(h.it.Name, " ", 2)[0]+" ")+" counters detailed (timeout discards, TxWait); consider a lower edge congestion-drop timeout, no-credit-drop, DIRL or FPIN.")
	}
	if it, c := find("flows", "Aborted or failed I/Os", "bad"); it != nil {
		seen := strings.TrimPrefix(it.Sub, "seen on ")
		hba, tgt, _ := strings.Cut(it.Name, " to ")
		set("flows", "fab-path-aborts", fmt.Sprintf("I/Os are being aborted on the path %s → %s → %s (%s in 15 min)", hba, seen, tgt, num(c.Now)),
			fmt.Sprintf("SAN Analytics on %s sees I/Os on this path end in an abort (ABTS) or a failed exchange: %s. The host waits out the SCSI timeout and retries, so the VM stalls for seconds while its 5-minute average rises only a little.", seen, c.Note),
			"Read CRC, FEC and the optics at both ends of that path (Fabric page, Optics page): the switch port, the FI uplink and the array port.",
			"Check the array port's logs for that path's aborts; if only this host has them, check its HBA driver and firmware (fnic/nfnic).")
	}
	if it, c := find("flows", "Write data wait on the host side", "bad"); it != nil && !d.VM.SlowRead {
		hba, _, _ := strings.Cut(it.Name, " to ")
		via := hba
		if _, fi, ok := strings.Cut(c.Note, "; via "); ok {
			via += ", " + fi
		}
		set("flows", "fab-write-host-delay", fmt.Sprintf("Writes wait on the host side: after the array asks for data, the host takes %s to send it (path %s)", msText(c.Now), via),
			fmt.Sprintf("SAN Analytics (%s) splits each write: %s. The array is ready early and waits for the data, so the time is lost between the host and the switch: the HBA, the FI or its uplink, not the array.", strings.TrimPrefix(it.Sub, "seen on "), strings.SplitN(c.Note, "; via ", 2)[0]),
			"Check RxWait and TxWait on the FI uplink and the host's HBA (Fabric page), and the HBA's driver and firmware.",
			"Look for large-block writers on the same HBA or FI (Hosts and VMs list by MB/s), and the host's CPU.")
	}
}
