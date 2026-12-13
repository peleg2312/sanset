package api

// Host and fabric depth for the "Why is it slow" diagnosis (docs/diagnosis.md,
// "Host and fabric: where the time goes"). Everything here reads numbers the
// collectors already store; nothing new is asked of a source per request.
//
//   - Per HBA (Aria storageAdapter:<vmhba>, sanset_esx_hba_*): one HBA much
//     slower than the others names that HBA's path (its FI and MDS port);
//     every HBA slow alike puts the delay beyond the HBAs.
//   - Per LUN on the host (Aria disk:<naa>, sanset_esx_lun_*): one of the VM's
//     LUNs far slower than its others names that LUN (datastore or RDM); a
//     small device queue depth (DQLEN, read hourly) with time in QAVG says the
//     I/O waits in ESXi's queue before the HBA.
//   - MDS: RxWait on the port toward the FI (congestion spreading back to the
//     host), one member of a port-channel carrying most of its load, and the
//     host that drives most of the I/O on an array port this VM uses (SAN
//     Analytics flows, already cached for the flows page).
//   - Whether the path crosses an ISL at all: his fabric has none (every
//     port-channel goes to a fabric interconnect), so "time between host and
//     array that no port shows" is on the FI uplinks or inside the FI.

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Limits of the host and fabric checks.
const (
	hbaSlowMs, hbaSlowX   = 5.0, 3.0  // one HBA bad: this slow and this many times the fastest other HBA
	hbaWarnMs, hbaWarnX   = 3.0, 2.0  // warn
	hbaMinIOPS            = 20.0      // an HBA with less carries too little to compare
	lunSlowMs, lunSlowX   = 10.0, 4.0 // one LUN bad: this slow and this many times the median of the VM's other LUNs
	qdepthSmall           = 32.0      // DQLEN at or under this is small (qlnativefc default 64, lpfc 30)
	pcMemberX, pcMemberLo = 3.0, 50.0 // a port-channel member at this many times the others' median, and at least this % busy
	nnShare               = 50.0      // a neighbour host with this % of an array port's IOPS
	nnX                   = 5.0       // and this many times this host's IOPS there
)

// hostFabDiag is what this file adds to one diagnosis.
type hostFabDiag struct {
	isl bool // a path of the VM crosses from one switch to another (ISL)
	// neighbour: the host that drives most of the I/O on an array port of this VM, per flow item name.
	neighbour map[string]string
	// What the verdicts name (diagnose_hostfab_more.go): port-channel members,
	// the load of the host's VMs, zone changes, hosts sharing a reserved LUN.
	vm      *topology.VMDetail
	members map[[2]string][]memberStat
	loads   []vmLoad
	zones   []zoneRow
	resv    *resvInfo
	fiPort  map[string]string // "switch port" of an MDS member -> "FI-A dom uplink 1/30"
	// drain: the port-load page's slow-drainer answer (fidrain.go) for a
	// host-side FI port that drops frames or is rate-limited, by item name.
	drain map[string]*FIDrain
	// qf: the VM whose bursts fill the array ports a QUEUE FULL log names
	// (the port page's "Who drives the load through it, by peak").
	qf *qfTalker
}

// esxMemo keeps the host's Aria numbers for one request: the ESXi latency
// step and the HBA step read them once.
type esxMemoKey struct{}

type esxMemo struct {
	mu sync.Mutex
	m  map[string]*ESXPaths
}

func withESXMemo(ctx context.Context) context.Context {
	return context.WithValue(ctx, esxMemoKey{}, &esxMemo{m: map[string]*ESXPaths{}})
}

func (s *Server) esxPathsMemo(ctx context.Context, vc, host string) *ESXPaths {
	m, _ := ctx.Value(esxMemoKey{}).(*esxMemo)
	if m == nil {
		return s.loadESXPaths(ctx, vc, host, nil)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.m[vc+"/"+host]; p != nil {
		return p
	}
	p := s.loadESXPaths(ctx, vc, host, nil)
	m.m[vc+"/"+host] = p
	return p
}

// pathISL: a path whose HBA logs in on one switch and its array port on another.
func pathISL(paths []topology.PathRow) bool {
	for _, p := range paths {
		for _, t := range p.Targets {
			if p.Switch != "" && t.Switch != "" && t.Switch != p.Switch {
				return true
			}
		}
	}
	return false
}

// hostFabHops adds the HBA step, and checks on the ESXi latency, FI,
// switch-port and flows steps, to all. Called after every other step is built.
func (s *Server) hostFabHops(ctx context.Context, t *topology.Snapshot, d *topology.VMDetail, out *Diagnosis, all *[]DiagHop) {
	hf := &hostFabDiag{isl: pathISL(d.Paths), neighbour: map[string]string{}, vm: d}
	if out.fi != nil {
		hf.fiPort = out.fi.mdsFI
	}
	out.hf = hf
	out.ipOnly = ipOnlyPaths(d.Paths)
	if s.Metrics == nil {
		return
	}
	hop := func(k string) *DiagHop {
		for i := range *all {
			if (*all)[i].Key == k {
				return &(*all)[i]
			}
		}
		return nil
	}
	if d.Host != "" {
		p := s.esxPathsMemo(ctx, d.VC, d.Host)
		if h := hbaHopOf(d.Host, p.HBAs, d.Paths); h != nil {
			*all = append(*all, *h)
		}
		if mh := hop("host-mp"); mh != nil {
			if it, ok := hbaSplitItem(d.Host, p.HBAs); ok {
				mh.Items = append(mh.Items, it)
			}
		}
		if eh := hop("host-esx"); eh != nil {
			naas := make([]string, 0, len(eh.Items))
			for _, it := range eh.Items {
				naas = append(naas, it.Name)
			}
			dq := s.lunQueueDepth(ctx, d.VC, d.Host, naas)
			lunChecks(eh, d, dq)
			dqPeerChecks(eh, s.lunQueueDepthPeers(ctx, d.VC, naas)) // DQLEN against the other hosts that see the LUN
		}
	}
	naTportChecks(hop("tport"), out.tports, out.naPorts, out.naLIFState) // NetApp LIFs: their home port's queue full and link errors
	logPathChecks(ctx, t, d, hop("log"))                                 // ESXi log: C:T:L to array port and zone, status in words (diagnose_logpaths.go)
	// MDS: RxWait on the host-side ports, port-channel members.
	hp := hop("host-port")
	if hp != nil {
		s.rxWaitChecks(ctx, hp)
	}
	s.fpinChecks(ctx, d, hp) // FPIN notices the arrays logged about the host's HBAs (fpin.go)
	members := s.pcMembersOf(ctx, t, d, out)
	if len(members) > 0 {
		util := s.portUtil(ctx, members)
		if out.VM.Slow {
			hf.members = s.pcMemberStats(ctx, members, util)
		}
		// place adds checks to the FI item the port-channel lands on, else
		// to its own host-side port item (hostSide: the port item first).
		place := func(pc [2]string, hostSide bool, cs ...Check) {
			if len(cs) == 0 {
				return
			}
			add := func(it *DiagItem) {
				it.Checks = append(it.Checks, cs...)
				it.Status = worst(it.Checks)
			}
			onPort := func() bool {
				if hp == nil {
					return false
				}
				for i := range hp.Items {
					if hp.Items[i].Name == pc[0]+" "+pc[1] {
						add(&hp.Items[i])
						return true
					}
				}
				return false
			}
			if hostSide && onPort() {
				return
			}
			if fh := hop("fi"); fh != nil && out.fi != nil {
				for i := range fh.Items {
					it := &fh.Items[i]
					for _, k := range out.fi.land[fiID(it)] {
						if k == pc {
							add(it)
							return
						}
					}
				}
			}
			if !hostSide {
				onPort()
			}
		}
		for pc, ms := range members {
			// a member that is down carries nothing: it is no "other member at 0%"
			up := util
			if st := hf.members[pc]; len(st) > 0 {
				up = map[string]float64{}
				for k, v := range util {
					up[k] = v
				}
				for _, m := range st {
					if m.down {
						delete(up, pc[0]+"/"+m.port)
					}
				}
			}
			if c, ok := pcMemberCheck(pc, ms, up); ok {
				place(pc, false, c)
			}
			place(pc, true, pcErrMemberChecks(pc, hf.members[pc])...)
		}
	}
	if fh := hop("flows"); fh != nil {
		s.neighbourChecks(t, d, fh, hop("array-port"), hf)
	}
	s.timeoutDropChecks(ctx, d, hop("host-port"), hop("array-port")) // last hour's timeout discards (diagnose_fabpath.go)
	// Link resets, FEC, DIRL on the same ports and their members (diagnose_linkfab.go).
	s.linkChecks(ctx, d, members, hop("host-port"), hop("array-port"))
	hf.drain = s.portDrains(ctx, t, hop("host-port"))
	if fh := hop("flows"); fh != nil {
		s.pathErrorChecks(ctx, t, d, fh) // aborts per path, write data delay split (diagnose_fabpath.go)
	}
	s.hostFabMore(ctx, t, d, out, *all) // the host's VMs' load, zone changes, hosts sharing a reserved LUN
}

// fiID is the domain/side of an FI item ("FI-A ucs-dc3").
func fiID(it *DiagItem) string {
	side, dom, _ := strings.Cut(strings.TrimPrefix(it.Name, "FI-"), " ")
	return dom + "/" + side
}

// ipOnlyPaths says whether every disk of a VM goes over IP (PowerFlex SDC:
// rows with no HBA). No rows is not "IP only": nothing is known.
func ipOnlyPaths(paths []topology.PathRow) bool {
	return len(paths) > 0 && !slices.ContainsFunc(paths, func(p topology.PathRow) bool { return p.WWPN != "" })
}

// hbaHopOf builds "ESXi HBAs" from the host's per-HBA latency: each HBA
// against the fastest other one that carries I/O. Pure, for tests.
func hbaHopOf(host string, hbas []ESXHBA, paths []topology.PathRow) *DiagHop {
	type row struct {
		h      ESXHBA
		lat    *float64 // the worse of read and write
		iops   float64
		where  string
		fabric string
	}
	// A VM whose disks all go over IP (PowerFlex SDC) uses no HBA: the host's
	// FC HBAs carry other VMs' I/O, not its own, so they are no step of its path.
	if ipOnlyPaths(paths) {
		return nil
	}
	var rows []row
	for _, h := range hbas {
		r := row{h: h, iops: val0(h.ReadIOPS) + val0(h.WriteIOPS)}
		for _, v := range []*float64{h.ReadMs, h.WriteMs} {
			if v != nil && (r.lat == nil || *v > *r.lat) {
				x := *v
				r.lat = &x
			}
		}
		if r.lat == nil {
			continue
		}
		r.where, r.fabric = hbaWhere(h.WWPN, paths)
		rows = append(rows, r)
	}
	if len(rows) < 2 {
		return nil
	}
	h := &DiagHop{Key: "host-hba", Layer: "ESXi HBAs on " + host + " (Aria)"}
	allSlow := true
	for _, r := range rows {
		allSlow = allSlow && *r.lat >= hbaSlowMs && r.iops >= hbaMinIOPS
	}
	for i, r := range rows {
		fastest := math.Inf(1)
		for j, o := range rows {
			if j != i && o.iops >= hbaMinIOPS && *o.lat < fastest {
				fastest = *o.lat
			}
		}
		c := Check{Label: "Latency through this HBA (worse of read and write)", Unit: "ms", Now: r.lat, Warn: hbaWarnMs, Bad: hbaSlowMs, State: "ok"}
		switch {
		case allSlow:
			c.State, c.Note = "warn", "every HBA is slow alike: the delay is beyond the HBAs (fabric or array)"
		case r.iops < hbaMinIOPS || math.IsInf(fastest, 1):
		case *r.lat >= hbaSlowMs && *r.lat >= hbaSlowX*math.Max(fastest, 0.1):
			c.State, c.Note = "bad", fmt.Sprintf("%s the other HBA (%s): I/O on this HBA's path waits", ratioText(*r.lat/math.Max(fastest, 0.1)), msText(&fastest))
		case *r.lat >= hbaWarnMs && *r.lat >= hbaWarnX*math.Max(fastest, 0.1):
			c.State, c.Note = "warn", fmt.Sprintf("%s the other HBA (%s)", ratioText(*r.lat/math.Max(fastest, 0.1)), msText(&fastest))
		}
		io := r.iops
		ic := Check{Label: "IOPS through this HBA", Unit: "iops", Now: &io, State: "ok"}
		q := Check{Label: "Queue latency in the HBA driver", Unit: "ms", Now: r.h.QueueMs, Warn: kavgWarn, Bad: kavgBad, State: stateOf(r.h.QueueMs)}
		if r.h.QueueMs != nil {
			switch {
			case *r.h.QueueMs >= kavgBad:
				q.State, q.Note = "bad", "I/O waits for a slot in the HBA driver's queue"
			case *r.h.QueueMs >= kavgWarn:
				q.State = "warn"
			}
		}
		name := r.h.HBA
		if r.h.WWPN != "" {
			name += " …" + tail(r.h.WWPN, 5)
		}
		cs := []Check{c, ic}
		if mb := hbaMBps(r.h); mb != nil {
			cs = append(cs, Check{Label: "MB/s through this HBA", Unit: "MB/s", Now: mb, State: "ok"})
		}
		it := DiagItem{Name: name, Sub: r.where, Fabric: r.fabric, Checks: append(cs, q)}
		it.Status = worst(it.Checks)
		h.Items = append(h.Items, it)
	}
	return h
}

// hbaWhere says where an HBA's path goes: its FI, its switch port and the
// array ports it is zoned to.
func hbaWhere(wwpn string, paths []topology.PathRow) (where, fabric string) {
	w := strings.ToLower(wwpn)
	for _, p := range paths {
		if strings.ToLower(p.WWPN) != w || w == "" {
			continue
		}
		var parts []string
		if p.UCSDomain != "" {
			fi := "FI-" + p.FISide + " " + p.UCSDomain
			if p.FIPortChannel != "" {
				fi += " (port-channel " + p.FIPortChannel + ")"
			}
			parts = append(parts, fi)
		}
		if p.Switch != "" {
			parts = append(parts, p.Switch+" "+p.SwitchPort)
		}
		var tg []string
		for _, t := range p.Targets {
			n := t.FEPort
			if n == "" {
				n = "…" + tail(t.WWPN, 5)
			}
			tg = append(tg, n)
		}
		if len(tg) > 0 {
			parts = append(parts, "array port "+strings.Join(uniq(tg), ", "))
		}
		if len(parts) == 0 {
			return "not logged in on a polled switch", p.Fabric
		}
		return "path: " + strings.Join(parts, " → "), p.Fabric
	}
	return "", ""
}

// lunQueueDepth reads each LUN's device queue depth (DQLEN) on the host
// (sanset_esx_lun_queue_depth, read hourly from Aria and re-sent every cycle).
func (s *Server) lunQueueDepth(ctx context.Context, vc, host string, naas []string) map[string]float64 {
	if len(naas) == 0 {
		return nil
	}
	m, _ := s.instant(ctx, "max by (naa) (last_over_time(sanset_esx_lun_queue_depth"+esxSel(vc, host)+"[2h]))", func(l map[string]string) string { return l["naa"] })
	return m
}

// lunChecks adds to each LUN of the ESXi latency step what it is (datastore
// or RDM), its queue depth, and how it stands against the VM's other LUNs.
func lunChecks(h *DiagHop, d *topology.VMDetail, dq map[string]float64) {
	what := map[string]string{}
	for _, n := range d.RDMs {
		what[n] = "RDM"
	}
	for _, ds := range d.Datastores {
		for _, n := range ds.NAAs {
			what[n] = "datastore " + ds.Name
		}
	}
	if d.DatastoreNAA != "" && what[d.DatastoreNAA] == "" {
		what[d.DatastoreNAA] = "datastore " + d.Datastore
	}
	lat := func(it *DiagItem) *float64 {
		var best *float64
		if c := findCheck(it, "DAVG"); c != nil && c.Now != nil {
			v := *c.Now
			if k := findCheck(it, "KAVG"); k != nil && k.Now != nil {
				v += *k.Now
			}
			best = &v
		}
		return best
	}
	for i := range h.Items {
		it := &h.Items[i]
		if w := what[it.Name]; w != "" {
			it.Sub = w + ", on this host"
		}
		// Queue depth: small, with time waiting in ESXi's queue.
		if v, ok := dq[it.Name]; ok {
			v := v
			c := Check{Label: "Device queue depth (DQLEN)", Unit: "count", Now: &v, State: "ok"}
			qa := findCheck(it, "QAVG")
			if v <= qdepthSmall && qa != nil && qa.Now != nil {
				switch {
				case *qa.Now >= kavgBad:
					c.State = "bad"
				case *qa.Now >= kavgWarn:
					c.State = "warn"
				}
				if c.State != "ok" {
					c.Note = fmt.Sprintf("only %.0f commands at once: the rest wait in ESXi's queue before the HBA (QAVG %s)", v, msText(qa.Now))
				}
			}
			it.Checks = append(it.Checks, c)
		}
	}
	// One LUN against the VM's others (at least two with numbers).
	type lv struct {
		i int
		v float64
	}
	var ls []lv
	for i := range h.Items {
		if v := lat(&h.Items[i]); v != nil {
			ls = append(ls, lv{i, *v})
		}
	}
	if len(ls) >= 2 {
		for _, x := range ls {
			var others []float64
			for _, o := range ls {
				if o.i != x.i {
					others = append(others, o.v)
				}
			}
			med := median(others)
			r := x.v / math.Max(med, 0.1)
			c := Check{Label: "Against the VM's other LUNs (DAVG + KAVG)", Unit: "x", Now: &r, Warn: lunSlowX, Bad: lunSlowX, State: "ok",
				Note: fmt.Sprintf("%s; the VM's other %d %s: %s", msText(&x.v), len(others), plural2(len(others), "LUN", "LUNs"), msText(&med))}
			if x.v >= lunSlowMs && r >= lunSlowX {
				c.State = "bad"
			}
			it := &h.Items[x.i]
			it.Checks = append(it.Checks, c)
		}
	}
	for i := range h.Items {
		h.Items[i].Status = worst(h.Items[i].Checks)
	}
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	if n := len(s); n%2 == 1 {
		return s[n/2]
	}
	n := len(s)
	return (s[n/2-1] + s[n/2]) / 2
}

// rxWaitChecks adds RxWait (2.5 µs ticks the switch held receive credits
// back) to the host-side ports, where the switch reports it (NX-OS 9.3(2)+
// on 64G ports, 9.4(5) in plain show interface; absent on 8.x).
func (s *Server) rxWaitChecks(ctx context.Context, hp *DiagHop) {
	var sws, pts []string
	for _, it := range hp.Items {
		sw, pt, _ := strings.Cut(it.Name, " ")
		sws, pts = append(sws, sw), append(pts, pt)
	}
	if len(sws) == 0 {
		return
	}
	sel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(pts)))
	m, _ := s.instant(ctx, "max by (instance, port) ("+counterInc("sanset_mds_port_rxwait_total", sel, "15m")+")", func(l map[string]string) string { return l["instance"] + " " + l["port"] })
	for i := range hp.Items {
		it := &hp.Items[i]
		v, ok := m[it.Name]
		if !ok {
			continue // not reported by this release: no row
		}
		pct := min(v*txwaitTick/window*100, 100)
		c := limitCheck("RxWait (switch holding credits back from the FI)", "%", &pct, nil, lim().TxWaitWarn, lim().TxWaitBad)
		if c.State == "warn" || c.State == "bad" {
			c.Note = "the switch cannot pass the FI's frames on: congestion elsewhere backs up toward the host"
		}
		it.Checks = append(it.Checks, c)
		it.Status = worst(it.Checks)
	}
}

// pcMembersOf: for every MDS port-channel on the VM's paths (the F
// port-channel an FI lands on, or the host-side port when it is one), its
// member ports.
func (s *Server) pcMembersOf(ctx context.Context, t *topology.Snapshot, d *topology.VMDetail, out *Diagnosis) map[[2]string][]string {
	res := map[[2]string][]string{}
	want := map[[2]string]bool{}
	for _, p := range d.Paths {
		if p.Switch != "" && topology.IsPortChannel(p.SwitchPort) {
			if len(p.SwitchPCMembers) > 0 {
				res[[2]string{p.Switch, p.SwitchPort}] = p.SwitchPCMembers
			} else {
				want[[2]string{p.Switch, p.SwitchPort}] = true
			}
		}
	}
	if out.fi != nil {
		for _, ks := range out.fi.land {
			for _, k := range ks {
				if topology.IsPortChannel(k[1]) && res[k] == nil {
					want[k] = true
				}
			}
		}
	}
	if len(want) == 0 || t == nil {
		return res
	}
	pcs, err := t.PortChannels(ctx)
	if err != nil || !pcs.Known {
		return res
	}
	for _, pc := range pcs.List {
		k := [2]string{pc.Switch, pc.Name}
		if !want[k] {
			continue
		}
		for _, m := range pc.Members {
			res[k] = append(res[k], m.Port)
		}
	}
	return res
}

// portUtil reads the 15-minute utilisation of the member ports, by "switch/port".
func (s *Server) portUtil(ctx context.Context, members map[[2]string][]string) map[string]float64 {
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
	m, _ := s.instant(ctx, "max by (instance, port) (avg_over_time(sanset_mds_port_utilization_ratio"+sel+"[15m]))", func(l map[string]string) string { return l["instance"] + "/" + l["port"] })
	return m
}

// pcMemberCheck: the busiest member of a port-channel against the median of
// the others. Pure, for tests.
func pcMemberCheck(pc [2]string, members []string, util map[string]float64) (Check, bool) {
	type mv struct {
		port string
		v    float64
	}
	var ms []mv
	for _, m := range members {
		if v, ok := util[pc[0]+"/"+m]; ok {
			ms = append(ms, mv{m, v * 100})
		}
	}
	if len(ms) < 2 {
		return Check{}, false
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].v > ms[j].v })
	var rest []float64
	for _, m := range ms[1:] {
		rest = append(rest, m.v)
	}
	med := median(rest)
	top := ms[0].v
	c := Check{Label: "Busiest member of " + pc[1] + " (MDS)", Unit: "%", Now: &top, Warn: pcMemberLo, Bad: lim().PortWarn, State: "ok",
		Note: fmt.Sprintf("%s at %s, the other %d at %s", ms[0].port, pctText(&top), len(rest), pctText(&med))}
	if top >= pcMemberLo && top >= pcMemberX*math.Max(med, 1) {
		c.State = "warn"
		c.Note += ": the port-channel is uneven"
		if top >= lim().PortWarn {
			c.State = "bad"
		}
	}
	return c, true
}

// allFlows is every flow of the cached flow set (the flows page's).
func (s *Server) allFlows(t *topology.Snapshot) []FlowRow {
	if t == nil {
		return nil
	}
	sha, _ := s.Snaps.Info()
	set, err := s.flowCache.get(sha, held(s.Snaps, t, func() (*flowSet, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadFlows(ctx, t)
	}))
	if err != nil || set == nil {
		return nil
	}
	return set.rows
}

// neighbourChecks adds, to each of the VM's flows, the host that drives the
// most I/O to the same array port, and its share (SAN Analytics).
func (s *Server) neighbourChecks(t *topology.Snapshot, d *topology.VMDetail, fh, ap *DiagHop, hf *hostFabDiag) {
	rows := s.allFlows(t)
	if len(rows) == 0 {
		return
	}
	mine := map[string]bool{}
	for _, p := range d.Paths {
		if p.WWPN != "" {
			mine[strings.ToLower(p.WWPN)] = true
		}
	}
	type tot struct {
		all, me float64
		by      map[string]float64
	}
	byT := map[string]*tot{}
	for _, r := range rows {
		k := r.Target.WWPN
		if k == "" {
			continue
		}
		x := byT[k]
		if x == nil {
			x = &tot{by: map[string]float64{}}
			byT[k] = x
		}
		x.all += r.IOPS
		if mine[strings.ToLower(r.Initiator.WWPN)] {
			x.me += r.IOPS
			continue
		}
		who := r.Initiator.Host
		if who == "" {
			who = "HBA …" + tail(r.Initiator.WWPN, 5)
		}
		x.by[who] += r.IOPS
	}
	portBusy := ap != nil && hopHas(ap, "Utilisation", "warn", "bad")
	for i := range fh.Items {
		it := &fh.Items[i]
		var f *FlowRow
		for j := range rows {
			r := &rows[j]
			if mine[strings.ToLower(r.Initiator.WWPN)] && it.Link == flowLink(r.Switch, r.Initiator.WWPN) && strings.HasSuffix(it.Name, flowTargetName(r)) {
				f = r
				break
			}
		}
		if f == nil {
			continue
		}
		x := byT[f.Target.WWPN]
		if x == nil || x.all <= 0 {
			continue
		}
		top, topV := "", 0.0
		for h, v := range x.by {
			if v > topV || v == topV && h < top {
				top, topV = h, v
			}
		}
		if top == "" {
			continue
		}
		share := topV / x.all * 100
		c := Check{Label: "Busiest other host on this array port", Unit: "%", Now: &share, Warn: nnShare, Bad: nnShare, State: "ok",
			Note: fmt.Sprintf("%s: %s IOPS of %s on the port (this host %s)", top, kNum(topV), kNum(x.all), kNum(x.me))}
		gap := findCheck(it, "Between host and array")
		slowHere := gap != nil && gap.State == "bad" || portBusy
		if share >= nnShare && topV >= nnX*math.Max(x.me, 1) && slowHere {
			c.State = "bad"
			hf.neighbour[it.Name] = top
		}
		it.Checks = append(it.Checks, c)
		it.Status = worst(it.Checks)
	}
}

// flowTargetName is how the flow items name a target (FE port or WWPN tail), for matching.
func flowTargetName(r *FlowRow) string {
	if r.Target.FEPort != "" {
		return r.Target.FEPort
	}
	if r.Target.WWPN != "" {
		return "…" + tail(r.Target.WWPN, 5)
	}
	return r.Target.FCID
}

func hopHas(h *DiagHop, label string, states ...string) bool {
	for _, it := range h.Items {
		for _, c := range it.Checks {
			if strings.HasPrefix(c.Label, label) && in(c.State, states...) {
				return true
			}
		}
	}
	return false
}

// hostFabFabricVerdict rules in the new fabric causes. Called after the
// switch-port causes (credit loss, FI, slow drain, over-utilisation, CRC: a
// port that is itself at fault is named first) and before fab-between (the
// generic "time lost between host and array"), which these explain more
// precisely: a congested switch holding the FI back, an uneven port-channel,
// or a neighbour host filling the array port.
func hostFabFabricVerdict(d *Diagnosis, slow bool, find func(k, label string, states ...string) (*DiagItem, *Check), set func(key, code, title, detail string, next ...string)) {
	if !slow {
		return
	}
	for _, k := range []string{"fi", "host-port"} {
		if it, c := find(k, "Busiest member of", "bad"); it != nil {
			pc := strings.TrimSuffix(strings.TrimPrefix(c.Label, "Busiest member of "), " (MDS)")
			member, _, _ := strings.Cut(c.Note, " at ")
			set(k, "fi-pc-imbalance", fmt.Sprintf("One member of %s carries the load: %s at %s", pc, member, pctText(c.Now)),
				fmt.Sprintf("On the MDS end of %s's uplinks, %s. Frames of the vHBAs whose exchanges hash to that member wait in the FI for room on it, while the other members idle; the port-channel as a whole looks fine. Where: the FI uplink port-channel, between the FI and the switch.", it.Name, c.Note),
				"On the MDS: show port-channel database and show interface for each member: a member at a lower speed, or flapping, gets an uneven share.",
				"Check the VSAN's load balancing (show vsan): src-dst-ox-id spreads exchanges; src-dst-id pins every host-to-array pair to one member.",
				"In UCS, check every uplink of the SAN port-channel is up at the same speed.")
		}
	}
	if it, c := find("host-port", "RxWait", "bad", "warn"); it != nil {
		set("host-port", "fab-rxwait-host", fmt.Sprintf("Frames from the FI wait at %s: the switch holds back credits (RxWait %s)", it.Name, pctText(c.Now)),
			"The switch port toward the FI has no buffer to take more frames, because the switch cannot send them on fast enough: congestion elsewhere in the switch (a slow or busy port toward the array, or another slow device) backs up toward the host. This VM's commands and writes wait in the FI and the HBA. The array answers normally.",
			"Find the port with TxWait on the same switch (Fabric page, congestion): that is where the congestion starts.",
			"On the switch: show interface "+strings.TrimPrefix(it.Name, strings.SplitN(it.Name, " ", 2)[0]+" ")+" counters detailed (RxWait) and show tech-support slowdrain.")
	}
	if it, c := find("flows", "Busiest other host on this array port", "bad"); it != nil {
		who, _, _ := strings.Cut(c.Note, ":")
		set("flows", "fab-noisy-neighbour", fmt.Sprintf("Host %s drives %s of the I/O on the array port this VM uses", who, pctText(c.Now)),
			fmt.Sprintf("SAN Analytics (%s) sees %s, and this VM's exchanges on %s take longer than the array's share: its frames queue behind the neighbour's on the way to the array port. Where: the switch port toward the array and the array port.", strings.TrimPrefix(it.Sub, "seen on "), c.Note, it.Name),
			"Open the SAN flows page for that array port: see what the neighbour host runs (backup, batch) and when.",
			"Spread the busy host over other array ports (zoning, port group) or move this VM's LUN to ports it does not use.")
	}
}

// hostFabHostVerdict rules in the new host causes, before the ESXi KAVG and
// DAVG causes (esxVerdict) they make more precise: a queue that is too
// small (the time in QAVG and why), one LUN of several slow (DAVG on that
// LUN only), one HBA of several slow (that HBA's path).
func hostFabHostVerdict(vmNow *float64, find func(k, label string, states ...string) (*DiagItem, *Check), set func(key, code, title, detail string, next ...string)) {
	if it, c := find("host-esx", "Device queue depth", "bad"); it != nil {
		qa := findCheck(it, "QAVG")
		dv := findCheck(it, "DAVG")
		set("host-esx", "host-lun-qdepth", fmt.Sprintf("I/O waits in ESXi's queue for LUN %s: queue depth %s, QAVG %s", tail(it.Name, 10), num(c.Now), msText(qa.Now)),
			fmt.Sprintf("The time waits in ESXi's device queue, before the HBA: the host lets only %s commands at once go to this LUN (%s), the VMs on it send more, so the rest queue in the host. The device itself answers in %s (DAVG). The VM sees %s.", num(c.Now), strings.TrimSuffix(it.Sub, ", on this host"), msText(dv.Now), msText(vmNow)),
			qdepthFix(c, ""),
			"Check the host profile so the setting stays, and that no other host of the cluster drifted (ESXi latency step, DQLEN against its peers).")
	}
	if it, c := find("host-esx", "Against the VM's other LUNs", "bad"); it != nil {
		set("host-esx", "host-lun-one", fmt.Sprintf("One of the VM's LUNs is slow: %s …%s at %s", strings.TrimSuffix(it.Sub, ", on this host"), tail(it.Name, 8), c.Note),
			fmt.Sprintf("ESXi measures each device (Aria): this LUN %s. The host's queues and the VM's other disks are fine, so the time goes below the host, for this LUN only: in its array object or on its paths. The VM sees %s.", c.Note, msText(vmNow)),
			"Open the LUN page for "+it.Name+": its latency on the array, its paths and the other VMs on it.",
			"If the array answers it fast, compare its paths with the other LUNs' (one array port or port group of its own).")
	}
	if it, c := find("host-hba", "Latency through this HBA", "bad"); it != nil {
		set("host-hba", "host-hba-one", fmt.Sprintf("One HBA is slow: %s at %s", it.Name, msText(c.Now)),
			fmt.Sprintf("Aria measures each HBA of the host: %s is %s. Every I/O ESXi sends down this HBA waits on its %s; the other HBA's path answers normally. With Round Robin, about half the VM's I/O takes the slow path.", it.Name, c.Note, strings.TrimPrefix(it.Sub, "path: ")),
			"Check that HBA's link and its switch port (Fabric page): errors, TxWait, speed; and the HBA's driver and firmware.",
			"In vCenter (host > Configure > Storage Adapters > "+strings.SplitN(it.Name, " ", 2)[0]+" > Paths) see which paths use it; while fixing it, set them to standby if the other HBA has room.")
	}
}

// betweenText is the fab-between verdict for this VM's fabric: with ISLs on
// the path the time is on them; without (every port-channel goes to an FI)
// it is on the FI uplinks or inside the FI.
func betweenText(d *Diagnosis) (detail string, next []string) {
	if d.hf != nil && d.hf.isl {
		return "and no port on the path shows it. Look at the links in between: the ISLs between the host's switch and the array's switch.",
			[]string{"Check the ISLs and port-channels between the host's switch and the array's switch: TxWait, utilisation, errors.",
				"Open the SAN flows page and compare this host's other flows."}
	}
	return "and no switch port on the path shows it. The host and the array log in on the same switch, so the time is spent between the HBA and the switch: on the FI's uplinks or port-channel, or inside the FI.",
		[]string{"Check the FI's SAN port-channel: each member's load and errors on the MDS (show interface), uplinks down, pinning (FI page).",
			"Open the SAN flows page and compare this host's other flows, and other hosts behind the same FI."}
}

// hbaMBps is an HBA's read + write MB/s; nil when neither was read.
func hbaMBps(h ESXHBA) *float64 {
	if h.ReadMBps == nil && h.WriteMBps == nil {
		return nil
	}
	v := val0(h.ReadMBps) + val0(h.WriteMBps)
	return &v
}

// hbaImbalanceX: one HBA carrying this many times the other's MB/s (with
// both up and the host busy enough to tell) says the I/O is not spread over
// the paths: a path policy other than Round Robin, dead paths on one side,
// or one fabric's zoning missing.
const (
	hbaImbalanceX     = 3.0
	hbaImbalanceMinMB = 20.0
)

// hbaSplit returns the busiest and the quietest HBA by MB/s (both with
// numbers) and whether the split is out of balance.
func hbaSplit(hbas []ESXHBA) (busy, quiet ESXHBA, bmb, qmb float64, off bool, ok bool) {
	n := 0
	qmb = math.Inf(1)
	for _, h := range hbas {
		mb := hbaMBps(h)
		if mb == nil {
			continue
		}
		n++
		if *mb > bmb || n == 1 {
			busy, bmb = h, *mb
		}
		if *mb < qmb {
			quiet, qmb = h, *mb
		}
	}
	if n < 2 {
		return busy, quiet, 0, 0, false, false
	}
	off = bmb >= hbaImbalanceMinMB && bmb >= hbaImbalanceX*math.Max(qmb, 0.1)
	return busy, quiet, bmb, qmb, off, true
}

// hbaSplitItem is the multipathing step's row for how the host's I/O spreads
// over its HBAs: MB/s through each HBA (Aria), and the busiest one's share.
func hbaSplitItem(host string, hbas []ESXHBA) (DiagItem, bool) {
	busy, quiet, bmb, qmb, off, ok := hbaSplit(hbas)
	if !ok {
		return DiagItem{}, false
	}
	it := DiagItem{Name: "HBAs on " + host, Sub: "MB/s through each HBA (all VMs on the host)"}
	var total float64
	for _, h := range hbas {
		mb := hbaMBps(h)
		if mb == nil {
			continue
		}
		total += *mb
		it.Checks = append(it.Checks, Check{Label: h.HBA + " MB/s", Unit: "MB/s", Now: mb, State: "ok"})
	}
	share := 0.0
	if total > 0 {
		share = bmb / total * 100
	}
	c := Check{Label: "Busiest HBA's share of the host's MB/s", Unit: "%", Now: &share, State: "ok"}
	if off {
		c.State = "warn"
		c.Note = fmt.Sprintf("%s %.0f MB/s, %s %.0f MB/s: the I/O is not spread over both fabrics", busy.HBA, bmb, quiet.HBA, qmb)
	}
	it.Checks = append(it.Checks, c)
	it.Status = worst(it.Checks)
	return it, true
}

// lunQueueDepthPeers is each LUN's median DQLEN over every host of the
// vCenter that sees it (in practice its cluster): the value a host that
// drifted from its peers (a driver parameter, a host profile not applied)
// is held against.
func (s *Server) lunQueueDepthPeers(ctx context.Context, vc string, naas []string) map[string]float64 {
	if len(naas) == 0 {
		return nil
	}
	m, _ := s.instant(ctx, "quantile by (naa) (0.5, max by (host, naa) (last_over_time(sanset_esx_lun_queue_depth{vc="+pql(vc)+",naa=~"+metricRE(naas)+"}[2h])))",
		func(l map[string]string) string { return l["naa"] })
	return m
}

// dqPeerChecks sets each DQLEN check's Normal to its peers' median and
// warns when this host's queue depth is under half of it: the host was set
// up unlike the others.
func dqPeerChecks(h *DiagHop, peers map[string]float64) {
	for i := range h.Items {
		it := &h.Items[i]
		c := findCheck(it, "Device queue depth (DQLEN)")
		v, ok := peers[it.Name]
		if c == nil || c.Now == nil || !ok || v <= 0 {
			continue
		}
		c.Normal = &v
		if *c.Now <= v/2 {
			if c.State == "ok" {
				c.State = "warn"
			}
			note := fmt.Sprintf("%.0f on this host, %.0f on the other hosts that see this LUN: this host is set up unlike its peers (driver parameter or host profile)", *c.Now, v)
			if c.Note != "" {
				note = c.Note + "; " + note
			}
			c.Note = note
		}
		it.Status = worst(it.Checks)
	}
}

// qdepthFix: set the driver's LUN queue depth back to what the cluster's
// other hosts run, through vCenter (PowerCLI), then reboot in a window.
// driver names the HBA driver when known (nfnic on a UCS VIC).
func qdepthFix(c *Check, driver string) string {
	want, n := "the array vendor's value (64 for most)", 64.0
	if c != nil && c.Normal != nil && c.Now != nil && *c.Normal > *c.Now {
		want, n = fmt.Sprintf("%.0f, the value the cluster's other hosts run", *c.Normal), *c.Normal
	}
	param := "nfnic lun_queue_depth_per_path on a UCS VIC, qlnativefc ql2xmaxqdepth, lpfc lpfc_lun_queue_depth"
	opt := fmt.Sprintf("'<parameter>=%.0f' (lun_queue_depth_per_path for nfnic, ql2xmaxqdepth for qlnativefc, lpfc_lun_queue_depth for lpfc)", n)
	switch driver {
	case "nfnic":
		param = "nfnic lun_queue_depth_per_path (UCS VIC)"
		opt = fmt.Sprintf("'lun_queue_depth_per_path=%.0f'", n)
	case "qlnativefc":
		param, opt = "qlnativefc ql2xmaxqdepth", fmt.Sprintf("'ql2xmaxqdepth=%.0f'", n)
	case "lpfc":
		param, opt = "lpfc lpfc_lun_queue_depth", fmt.Sprintf("'lpfc_lun_queue_depth=%.0f'", n)
	}
	return fmt.Sprintf("Set the HBA driver's LUN queue depth on this host back to %s (%s): PowerCLI Get-VMHostModule -VMHost <host> -Name <driver> | Set-VMHostModule -Options %s (the options string replaces the module's others: keep them in it), or the host profile; then reboot the host in a maintenance window.", want, param, opt)
}

// portDrains reads the port-load page's slow-drainer ranking (fiDrain) for
// the host-side ports that drop frames past the timeout or that DIRL holds
// back, so the verdict names the same vHBA the port's page does (or says it
// finds none). At most two ports; FI ports only.
func (s *Server) portDrains(ctx context.Context, t *topology.Snapshot, hp *DiagHop) map[string]*FIDrain {
	if hp == nil || s.Metrics == nil {
		return nil
	}
	out := map[string]*FIDrain{}
	for _, it := range hp.Items {
		if len(out) >= 2 {
			break
		}
		if !slices.ContainsFunc(it.Checks, func(c Check) bool {
			return (strings.HasPrefix(c.Label, "Timeout discards") || strings.HasPrefix(c.Label, "DIRL rate limit")) && (c.State == "bad" || c.State == "warn")
		}) {
			continue
		}
		sw, port, ok := strings.Cut(it.Name, " ")
		if !ok {
			continue
		}
		pl, _, err := portHostsOf(ctx, t, sw, port)
		if err != nil || pl.FI == "" {
			continue
		}
		out[it.Name] = s.fiDrain(ctx, t, sw, pl.Hosts)
	}
	return out
}
