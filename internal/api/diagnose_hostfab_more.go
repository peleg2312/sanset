package api

// What the host and fabric verdicts need to name the exact culprit
// (docs/diagnosis.md, "Host and fabric: the culprit"): read once per
// diagnosis, from series and inventory SANset already keeps, and only for a
// slow VM.
//
//   - Port-channel members: per member its errors (CRC, credit loss), TxWait,
//     receive light and state, so "bit errors on port-channel108" becomes
//     "mds-a-02 fc1/21: 24 credit-loss recoveries, Rx -10.8 dBm".
//   - The VMs on the VM's host: their IOPS, MB/s and worst 20 seconds now,
//     against their own last hours and the same hour yesterday, so a queue,
//     slow drain or QUEUE FULL names the VM that sets it off (and a nightly
//     backup that does the same every day is never named).
//   - Zone changes on the VM's path in the last hours (a dead path whose zone
//     lost its member), and the other hosts that see a LUN with reservation
//     conflicts.

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/events"
	"github.com/peleg2312/sanset/internal/topology"
)

// memberStat is one member port of an MDS port-channel.
type memberStat struct {
	port                          string
	util, txw, crc1h, crc, cl, rx *float64
	down                          bool
}

// vmLoad is one VM of the host: its load now, over its last hours and at
// this hour yesterday.
type vmLoad struct {
	vm                     string
	iops, iopsN, iopsU     float64
	mb, mbN, mbU           float64
	peak, peakN            float64 // worst 20 s IOPS (read + write peaks)
	since                  time.Time
	self                   bool
	hasIOPS, hasMB, hasPek bool
}

// zoneRow is a zone change on the VM's path.
type zoneRow struct {
	at             time.Time
	zone, detail   string
	action, object string
}

// Culprit limits: a VM is named when its load is this many times its own
// normal and its usual at this hour, and above a floor.
const (
	culpritX        = 3.0
	culpritMinIOPS  = 2000.0
	culpritMinMB    = 200.0
	culpritPeakX    = 5.0     // worst 20 s against its 15-minute average
	culpritMinPeak  = 10000.0 // IOPS in the worst 20 s
	culpritMaxVMs   = 80      // VMs of one host read
	zoneLookBack    = 3 * time.Hour
	resvHostsListed = 6
)

// hostFabMore reads what the verdicts name (called at the end of hostFabHops).
func (s *Server) hostFabMore(ctx context.Context, t *topology.Snapshot, d *topology.VMDetail, out *Diagnosis, all []DiagHop) {
	hf := out.hf
	if hf == nil || s.Metrics == nil || !out.VM.Slow {
		return
	}
	hop := func(k string) *DiagHop {
		for i := range all {
			if all[i].Key == k {
				return &all[i]
			}
		}
		return nil
	}
	var fns []func()
	if d.Host != "" && t != nil && hostLoadWanted(hop) {
		fns = append(fns, func() { hf.loads = s.hostVMLoads(ctx, t, d) })
	}
	if lh := hop("log"); lh != nil && t != nil {
		if hopHas(lh, "Paths dead", "bad", "warn") || hopHas(lh, "All paths down", "bad") {
			fns = append(fns, func() { hf.zones = zoneChanges(ctx, t, d, evalAt(ctx)) })
		}
		if hopHas(lh, "QUEUE FULL", "bad") {
			fns = append(fns, func() { hf.qf = s.queueFullTalker(ctx, t, d, lh) })
		}
		if hopHas(lh, "Reservation conflicts", "bad") {
			fns = append(fns, func() { hf.resv = s.reservationHosts(ctx, t, d, lh) })
		}
	}
	parallel(fns...)
}

// hostLoadWanted: a step whose cause is load on the host (its queues, slow
// drain toward it, QUEUE FULL, a busy port-channel member) is off.
func hostLoadWanted(hop func(string) *DiagHop) bool {
	for _, x := range []struct{ k, label string }{
		{"host-esx", "KAVG"}, {"host-esx", "QAVG"}, {"host-hba", "Queue latency"}, {"vm", "Other VMs on this host"},
		{"host-port", "TxWait"}, {"host-port", "Busiest member"}, {"fi", "Busiest member"}, {"fi", "Utilisation"},
		{"log", "QUEUE FULL"},
	} {
		if h := hop(x.k); h != nil && hopHas(h, x.label, "bad", "warn") {
			return true
		}
	}
	return false
}

// hostVMLoads reads the load of every VM on the host (the VM itself too).
func (s *Server) hostVMLoads(ctx context.Context, t *topology.Snapshot, d *topology.VMDetail) []vmLoad {
	names := []string{d.Name}
	if h, err := t.Host(ctx, d.VC, d.Host); err == nil && h != nil {
		names = append(names, h.VMNames...)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) > culpritMaxVMs {
		return nil // too many to read per diagnosis; the "Who is hurting it" card does that
	}
	sel := "{vc=" + pql(d.VC) + ",vm=~" + metricRE(names) + "}"
	key := func(l map[string]string) string { return l["vm"] }
	type q struct {
		m   *map[string]float64
		exp string
	}
	var r, w, rN, wN, rU, wU, rk, wk, rkN, wkN, rkU, wkU, rp, wp, rpN, wpN map[string]float64
	now := func(m string) string { return "max by (vm) (avg_over_time(" + m + sel + "[15m]))" }
	norm := func(m string) string { return "max by (vm) (avg_over_time(" + m + sel + "[6h] offset 3600s))" }
	usual := func(m string) string { return "max by (vm) (avg_over_time(" + m + sel + "[15m] offset 86400s))" }
	peak := func(m string) string { return "max by (vm) (max_over_time(" + m + sel + "[15m]))" }
	peakN := func(m string) string { return "max by (vm) (max_over_time(" + m + sel + "[6h] offset 3600s))" }
	qs := []q{
		{&r, now("sanset_vm_read_iops")}, {&w, now("sanset_vm_write_iops")},
		{&rN, norm("sanset_vm_read_iops")}, {&wN, norm("sanset_vm_write_iops")},
		{&rU, usual("sanset_vm_read_iops")}, {&wU, usual("sanset_vm_write_iops")},
		{&rk, now("sanset_vm_read_kbps")}, {&wk, now("sanset_vm_write_kbps")},
		{&rkN, norm("sanset_vm_read_kbps")}, {&wkN, norm("sanset_vm_write_kbps")},
		{&rkU, usual("sanset_vm_read_kbps")}, {&wkU, usual("sanset_vm_write_kbps")},
		{&rp, peak("sanset_vm_read_iops_peak")}, {&wp, peak("sanset_vm_write_iops_peak")},
		{&rpN, peakN("sanset_vm_read_iops_peak")}, {&wpN, peakN("sanset_vm_write_iops_peak")},
	}
	fns := make([]func(), len(qs))
	for i, x := range qs {
		fns[i] = func() { *x.m, _ = s.instant(ctx, x.exp, key) }
	}
	parallel(fns...)
	sum := func(a, b map[string]float64, n string) (float64, bool) {
		x, ok1 := a[n]
		y, ok2 := b[n]
		return x + y, ok1 || ok2
	}
	var out []vmLoad
	for _, n := range names {
		l := vmLoad{vm: n, self: n == d.Name}
		l.iops, l.hasIOPS = sum(r, w, n)
		l.iopsN, _ = sum(rN, wN, n)
		l.iopsU, _ = sum(rU, wU, n)
		var mb, mbN, mbU float64
		mb, l.hasMB = sum(rk, wk, n)
		mbN, _ = sum(rkN, wkN, n)
		mbU, _ = sum(rkU, wkU, n)
		l.mb, l.mbN, l.mbU = mb/1024, mbN/1024, mbU/1024
		l.peak, l.hasPek = sum(rp, wp, n)
		l.peakN, _ = sum(rpN, wpN, n)
		if l.hasIOPS || l.hasMB || l.hasPek {
			out = append(out, l)
		}
	}
	return out
}

// culprit picks the VM of the host whose load explains a host or fabric
// cause: by "iops" (the host's queues), "mb" (slow drain, a full link) or
// "peak" (bursts: QUEUE FULL). A VM doing what it does at this hour every
// day is never the culprit. ok false when none stands out.
func (hf *hostFabDiag) culprit(by string) (vmLoad, bool) {
	if hf == nil {
		return vmLoad{}, false
	}
	var best vmLoad
	bestRise := 0.0
	for _, l := range hf.loads {
		var now, base, floor float64
		switch by {
		case "iops":
			now, base, floor = l.iops, math.Max(l.iopsN, l.iopsU), culpritMinIOPS
		case "mb":
			now, base, floor = l.mb, math.Max(l.mbN, l.mbU), culpritMinMB
		case "peak":
			// bursts: its worst 20 s far above its own average and its usual worst
			if l.peak < culpritMinPeak || l.peak < culpritPeakX*math.Max(l.iops, 1) || l.peak < culpritX*math.Max(l.peakN, 1) {
				continue
			}
			if r := l.peak - l.peakN; r > bestRise {
				best, bestRise = l, r
			}
			continue
		}
		if now < floor || now < culpritX*math.Max(base, 1) {
			continue
		}
		if r := now - base; r > bestRise {
			best, bestRise = l, r
		}
	}
	return best, bestRise > 0
}

// culpritText: "na-sql-98 on the same host: 35.5k IOPS (normally 657)".
func (l vmLoad) text(by, host string) string {
	who := l.vm + " on the same host"
	if l.self {
		who = "the VM itself"
	}
	if host != "" && !l.self {
		who = l.vm + " on " + host
	}
	switch by {
	case "mb":
		return fmt.Sprintf("%s: %s MB/s (normally %s MB/s)", who, kNum(l.mb), kNum(math.Max(l.mbN, l.mbU)))
	case "peak":
		return fmt.Sprintf("%s: worst 20 s at %s IOPS against %s IOPS on average (its usual worst %s)", who, kNum(l.peak), kNum(l.iops), kNum(l.peakN))
	}
	return fmt.Sprintf("%s: %s IOPS (normally %s)", who, kNum(l.iops), kNum(math.Max(l.iopsN, l.iopsU)))
}

// pcMemberStats reads, per port-channel member, its errors, TxWait, light and state.
func (s *Server) pcMemberStats(ctx context.Context, members map[[2]string][]string, util map[string]float64) map[[2]string][]memberStat {
	var sws, pts []string
	for k, ms := range members {
		for _, m := range ms {
			sws, pts = append(sws, k[0]), append(pts, m)
		}
	}
	if len(pts) == 0 {
		return nil
	}
	sel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(pts)))
	key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
	by := "max by (instance, port) "
	var txw, crc1h, crc, cl, rx, up map[string]float64
	parallel(
		func() {
			txw, _ = s.instant(ctx, by+"("+counterInc("sanset_mds_port_txwait_total", sel, "15m")+")", key)
		},
		func() {
			crc1h, _ = s.instant(ctx, by+"("+counterInc("sanset_mds_port_crc_errors_total", sel, "1h")+")", key)
		},
		func() {
			crc, _ = s.instant(ctx, by+"("+counterInc("sanset_mds_port_crc_errors_total", sel, "24h")+")", key)
		},
		func() {
			cl, _ = s.instant(ctx, by+"("+counterInc("sanset_mds_port_credit_loss_total", sel, "24h")+")", key)
		},
		func() { rx, _ = s.instant(ctx, by+"(last_over_time(sanset_mds_sfp_rx_power_dbm"+sel+"[1h]))", key) },
		func() {
			up, _ = s.instant(ctx, "min by (instance, port) (last_over_time(sanset_mds_port_up"+sel+"[15m]))", key)
		},
	)
	get := func(m map[string]float64, k string, scale float64) *float64 {
		if v, ok := m[k]; ok {
			v *= scale
			return &v
		}
		return nil
	}
	out := map[[2]string][]memberStat{}
	for pc, ms := range members {
		for _, m := range ms {
			k := pc[0] + "/" + m
			st := memberStat{port: m, util: get(util, k, 100), txw: get(txw, k, txwaitTick/window*100), crc1h: get(crc1h, k, 1),
				crc: get(crc, k, 1), cl: get(cl, k, 1), rx: get(rx, k, 1)}
			if st.txw != nil {
				*st.txw = min(*st.txw, 100)
			}
			if v, ok := up[k]; ok && v == 0 {
				st.down = true
			}
			out[pc] = append(out[pc], st)
		}
	}
	return out
}

// worstMember: the member of pc with the most credit loss, then CRC errors
// (by "errors"), or the busiest (by "util"), or the first one down ("down").
// The second value is the member's numbers in words; ok false when no
// member stands out.
func (hf *hostFabDiag) worstMember(sw, pc, by string) (memberStat, string, bool) {
	if hf == nil {
		return memberStat{}, "", false
	}
	ms := hf.members[[2]string{sw, pc}]
	var best *memberStat
	for i := range ms {
		m := &ms[i]
		switch by {
		case "down":
			if m.down && best == nil {
				best = m
			}
		case "util":
			if !m.down && m.util != nil && (best == nil || *m.util > *best.util) {
				best = m
			}
		default:
			if deref(m.cl)+deref(m.crc) <= 0 {
				continue
			}
			if best == nil || deref(m.cl) > deref(best.cl) || deref(m.cl) == deref(best.cl) && deref(m.crc) > deref(best.crc) {
				best = m
			}
		}
	}
	if best == nil {
		return memberStat{}, "", false
	}
	return *best, memberWords(*best, ms), true
}

// memberWords: "24 credit-loss recoveries and 140 CRC errors in 24 hours,
// Rx -10.8 dBm (the others about -3.1 dBm); the other 7 members: none".
func memberWords(m memberStat, all []memberStat) string {
	var parts []string
	if v := deref(m.cl); v > 0 {
		parts = append(parts, fmt.Sprintf("%s credit-loss recover%s", num(&v), map[bool]string{true: "y", false: "ies"}[v == 1]))
	}
	if v := deref(m.crc); v > 0 {
		parts = append(parts, fmt.Sprintf("%s CRC errors", num(&v)))
	}
	s := strings.Join(parts, " and ")
	if s != "" {
		s += " in 24 hours"
	}
	if m.txw != nil && *m.txw >= 1 {
		s = strings.TrimPrefix(s+fmt.Sprintf(", TxWait %s", pctText(m.txw)), ", ")
	}
	var otherRx []float64
	clean := 0
	for _, o := range all {
		if o.port == m.port {
			continue
		}
		if o.rx != nil {
			otherRx = append(otherRx, *o.rx)
		}
		if deref(o.cl)+deref(o.crc) == 0 {
			clean++
		}
	}
	if m.rx != nil {
		s = strings.TrimPrefix(s+fmt.Sprintf(", receive light %.1f dBm", *m.rx), ", ")
		if len(otherRx) > 0 {
			s += fmt.Sprintf(" (the others about %.1f dBm)", median(otherRx))
		}
	}
	if n := len(all) - 1; n > 0 && s != "" && deref(m.cl)+deref(m.crc) > 0 {
		if clean == n {
			s += fmt.Sprintf("; the other %d members have none", n)
		} else {
			s += fmt.Sprintf("; %d of the other %d have none", clean, n)
		}
	}
	return s
}

// pcErrMemberChecks: the member of pc with credit loss or CRC errors, as
// checks next to the port-channel's own (whose counters sum the members).
// The note starts with the member, so a detective game keeps no name.
func pcErrMemberChecks(pc [2]string, ms []memberStat) []Check {
	hf := &hostFabDiag{members: map[[2]string][]memberStat{pc: ms}}
	m, words, ok := hf.worstMember(pc[0], pc[1], "errors")
	if !ok {
		return nil
	}
	var out []Check
	if v := deref(m.cl); v > 0 {
		c := limitCheck("Worst member: credit loss recoveries, 24 h (MDS)", "count", &v, nil, 1, 1)
		c.Note = m.port + ": " + words
		out = append(out, c)
	}
	if v := deref(m.crc); v > 0 {
		c := limitCheck("Worst member: CRC errors, 24 h (MDS)", "count", &v, nil, 1, 100)
		c.Note = m.port + ": " + words
		out = append(out, c)
	}
	return out
}

// zoneChanges: the zone changes on the VM's path since zoneLookBack.
func zoneChanges(ctx context.Context, t *topology.Snapshot, d *topology.VMDetail, now time.Time) []zoneRow {
	refs, err := t.RelatedRefs(ctx, "vm", d.VC+"/"+d.Name)
	if err != nil || len(refs) == 0 {
		return nil
	}
	p, err := t.Changes(ctx, topology.ChangeQuery{Refs: refs, From: now.Add(-zoneLookBack).UTC().Format(time.RFC3339), PathOnly: true}, topology.Page{Limit: 20})
	if err != nil {
		return nil
	}
	var out []zoneRow
	for _, r := range p.Rows {
		if !strings.HasPrefix(r.Kind, "zone") {
			continue
		}
		at, _ := time.Parse(time.RFC3339, r.At)
		out = append(out, zoneRow{at: at, zone: r.Object, detail: r.Detail, action: r.Action, object: r.Object})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].at.After(out[j].at) })
	return out
}

// resvInfo: the other hosts that see a LUN with reservation conflicts, and
// those of them that logged conflicts too (the holder logs none).
type resvInfo struct {
	naa            string
	hosts, logging []string
	// added: hosts among them that joined their cluster lately (the change
	// feed's host rows, newest first), with when.
	added   []string
	addedAt map[string]time.Time
}

// resvAddedLookBack: how far back a host joining counts as "lately".
const resvAddedLookBack = 7 * 24 * time.Hour

func (s *Server) reservationHosts(ctx context.Context, t *topology.Snapshot, d *topology.VMDetail, lh *DiagHop) *resvInfo {
	var naa string
	for _, it := range lh.Items {
		if c := findCheck(&it, "Reservation conflicts"); c != nil && c.State == "bad" {
			naa = naaOfLink(it.Link)
			break
		}
	}
	if naa == "" {
		return nil
	}
	ri := &resvInfo{naa: naa}
	var refs []string
	if ld, err := t.LUN(ctx, naa); err == nil && ld != nil {
		for _, ref := range ld.HostRefs {
			h := ref[strings.LastIndex(ref, "/")+1:]
			if h != d.Host {
				ri.hosts = append(ri.hosts, h)
				refs = append(refs, "host:"+ref)
			}
		}
	}
	ri.added, ri.addedAt = hostsAdded(ctx, t, refs, evalAt(ctx))
	if s.Events != nil {
		if set, err := s.eventSet(24 * time.Hour); err == nil {
			seen := map[string]bool{}
			for _, e := range set.Pick(events.Filter{Src: events.SrcESXi}) {
				if e.Kind == events.KResvConflict && strings.EqualFold(e.NAA, naa) && e.Host != d.Host && !seen[e.Host] {
					seen[e.Host] = true
					ri.logging = append(ri.logging, e.Host)
				}
			}
		}
	}
	sort.Strings(ri.hosts)
	sort.Strings(ri.logging)
	return ri
}

// naaOfLink: the naa of a log item's Events link ("/events?host=..&naa=..").
func naaOfLink(link string) string {
	_, q, ok := strings.Cut(link, "naa=")
	if !ok {
		return ""
	}
	q, _, _ = strings.Cut(q, "&")
	return strings.ToLower(q)
}

// naaWhat names a device of the VM fully: "naa.6000…4C33 (datastore DS_A,
// PowerMax 000197900486 device 0ABCD, SRP_1)".
func naaWhat(d *topology.VMDetail, naa string) string {
	if d == nil || naa == "" {
		return naa
	}
	var parts []string
	for _, ds := range d.Datastores {
		if slices.ContainsFunc(ds.NAAs, func(n string) bool { return strings.EqualFold(n, naa) }) {
			parts = append(parts, "datastore "+ds.Name)
			break
		}
	}
	if len(parts) == 0 && strings.EqualFold(d.DatastoreNAA, naa) && d.Datastore != "" {
		parts = append(parts, "datastore "+d.Datastore)
	}
	if slices.ContainsFunc(d.RDMs, func(n string) bool { return strings.EqualFold(n, naa) }) {
		parts = append(parts, "RDM")
	}
	if a := naaArray(d, naa); a != "" {
		parts = append(parts, a)
	}
	if len(parts) == 0 {
		return naa
	}
	return naa + " (" + strings.Join(parts, ", ") + ")"
}

// naaArray: "PowerMax 000197900486 device 0ABCD in SRP_1", "NetApp clu1
// svm1 volume vol1 LUN lun1", "PowerFlex pflex-01 volume v1 (pool P)".
func naaArray(d *topology.VMDetail, naa string) string {
	for _, p := range d.Paths {
		if !strings.EqualFold(p.NAA, naa) {
			continue
		}
		switch {
		case p.Array != "" && p.Device != "":
			s := "PowerMax " + p.Array + " device " + p.Device
			if p.SRP != "" {
				s += " in " + p.SRP
			}
			return s
		case p.NetApp != nil:
			return fmt.Sprintf("NetApp %s volume %s LUN %s", p.NetApp.Cluster, p.NetApp.Volume, p.NetApp.LUN)
		case p.PFVolume != "":
			return fmt.Sprintf("PowerFlex %s volume %s (pool %s)", p.PFSystem, p.PFVolume, p.PFPool)
		}
	}
	return ""
}

// naaPlatform: powermax | netapp | powerflex | "" for a device of the VM.
func naaPlatform(d *topology.VMDetail, naa string) string {
	for _, p := range d.Paths {
		if strings.EqualFold(p.NAA, naa) {
			switch {
			case p.Array != "" || p.Platform == "powermax":
				return "powermax"
			case p.NetApp != nil || p.Platform == "netapp":
				return "netapp"
			case p.PFVolume != "" || p.Platform == "powerflex":
				return "powerflex"
			}
			return p.Platform
		}
	}
	return ""
}

// hostsAdded: the hosts of refs ("host:vc/name") that the change feed saw
// join a cluster in the last resvAddedLookBack, newest first.
func hostsAdded(ctx context.Context, t *topology.Snapshot, refs []string, now time.Time) ([]string, map[string]time.Time) {
	if t == nil || len(refs) == 0 {
		return nil, nil
	}
	p, err := t.Changes(ctx, topology.ChangeQuery{Refs: refs, Kinds: []string{topology.ChangeHost}, From: now.Add(-resvAddedLookBack).UTC().Format(time.RFC3339)}, topology.Page{Limit: 20})
	if err != nil {
		return nil, nil
	}
	var out []string
	at := map[string]time.Time{}
	for _, r := range p.Rows { // newest first
		if r.Action != "added" || slices.Contains(out, r.Object) {
			continue
		}
		out = append(out, r.Object)
		at[r.Object], _ = time.Parse(time.RFC3339, r.At)
	}
	return out, at
}

// qfTalker is the VM with the highest IOPS peak of the last hour on the
// devices masked through the array ports a QUEUE FULL log names.
type qfTalker struct {
	vc, vm, host string
	peak, avg    float64
	ports, array string
}

// queueFullTalker reads the array port page's "Who drives the load through
// it, by peak" (portTopTalkers) for the PowerMax ports of the logged path:
// the same VM the page ranks first.
func (s *Server) queueFullTalker(ctx context.Context, t *topology.Snapshot, d *topology.VMDetail, lh *DiagHop) *qfTalker {
	var it *DiagItem
	for i := range lh.Items {
		if c := findCheck(&lh.Items[i], "QUEUE FULL"); c != nil && c.State == "bad" {
			it = &lh.Items[i]
			break
		}
	}
	if it == nil {
		return nil
	}
	naa := naaOfLink(it.Link)
	ports := ""
	if m := reArrayPortOfSub.FindStringSubmatch(it.Sub); m != nil {
		ports = m[1]
	} else if naa != "" {
		ports = arrayPortOfPath(d, naa, it.Sub)
	}
	arr := ""
	for _, p := range d.Paths {
		if strings.EqualFold(p.NAA, naa) && p.Array != "" {
			arr = p.Array
		}
	}
	if ports == "" || arr == "" {
		return nil
	}
	list := strings.Split(ports, " or ")
	ph, args := sqlIn(list)
	rows, err := t.Rows(ctx, `SELECT DISTINCT pg FROM pmax_pg_ports WHERE array = ? AND port IN (`+ph+`)`, append([]any{arr}, args...)...)
	if err != nil || len(rows) == 0 {
		return nil
	}
	var pgs []string
	for _, r := range rows {
		pgs = append(pgs, rowStr(r, "pg"))
	}
	tt, ok := s.portTopTalkers(ctx, t, arr, pmaxGroupsOfPGs(ctx, t, arr, pgs))
	if !ok {
		return nil
	}
	return qfTalkerOf(tt, ports, arr)
}

// qfTalkerOf: the first row of a "who drives the load" table, when its
// peak stands out (at least 5x its 15-minute average and 1,000 IOPS).
// Pure, for tests.
func qfTalkerOf(tt ObjTable, ports, arr string) *qfTalker {
	if len(tt.Rows) == 0 || len(tt.Rows[0].Cells) < 4 {
		return nil
	}
	c := tt.Rows[0].Cells
	vc, vm := "", c[0].Text
	if rest, ok := strings.CutPrefix(c[0].Href, "/vms/"); ok {
		if a, _, ok := strings.Cut(rest, "/"); ok {
			vc, _ = url.PathUnescape(a)
		}
	}
	q := &qfTalker{vc: vc, vm: vm, host: c[1].Text, peak: deref(c[2].Num), avg: deref(c[3].Num), ports: ports, array: arr}
	if q.vm == "" || q.peak < 1000 || q.peak < 5*q.avg {
		return nil
	}
	return q
}
