package api

// GET /api/vms/{vc}/{name}/rises[?window=1h|3h|6h|12h, default 6h]: what
// changed around a VM in the last hours, so a slow VM shows WHEN it began and WHAT rose with it: its own
// latency and load, the VMs that share its host or datastore, and the
// switch ports on its path. Each rise has its time and its normal before
// (riseOf, portload.go). Read-only: range queries on stored metrics.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// VMRises is the answer.
type VMRises struct {
	VC, VM, Host string
	Window       string
	Began        int64        `json:",omitempty"` // when the VM's latency rose (unix)
	Changes      []LoadChange // biggest first within each kind; Kind latency | load | neighbour | port-busy | port-txwait | port-crc
	// UsualLoadNewHurt: the load that rose is usual at this hour, but the
	// latency it brings is not (something else changed, or it no longer fits).
	UsualLoadNewHurt bool        `json:",omitempty"`
	Timeline         *VMTimeline `json:",omitempty"`
}

// VMTimeline: the VM's latency and the load that rose most, over the window.
type VMTimeline struct {
	Start, End int64
	Step       int
	Latency    [][2]float64 // ms, the slower of read and write
	Load       [][2]float64 `json:",omitempty"`
	LoadName   string       `json:",omitempty"` // "app-1181 MB/s"
	Since      int64        `json:",omitempty"`
	// The same hours on earlier days (usual.go): the latency's and the load's.
	LatencyUsual *UsualBand `json:",omitempty"`
	LoadUsual    *UsualBand `json:",omitempty"`
}

const vmRisesNeighbours = 400

func (s *Server) vmRises(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errMetricsOff)
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	vm, err := s.vmDetail(ref.Snap, r.PathValue("vc"), r.PathValue("name"))
	if err != nil || vm == nil {
		writeErr(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	win := portLoadWindow
	if v := r.URL.Query().Get("window"); v != "" {
		d, ok := risesWindows[v]
		if !ok {
			writeErr(w, http.StatusBadRequest, errors.New("window: one of 1h, 3h, 6h, 12h"))
			return
		}
		win = d
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	out := s.loadVMRises(ctx, ref.Snap, vm, win)
	if s.gameBlind && out != nil {
		out.Began = 0 // a detective game: the rows keep their times, SANset's "it began here" goes with the verdict
	}
	writeJSON(w, out)
}

// blindPortRow: in a detective game a switch port row keeps its port and
// number, not the counter's name (credit loss, DIRL, link resets name the
// cause); busy % stays, as a symptom any port shows.
func blindPortRow(blind bool, c LoadChange) LoadChange {
	if !blind || c.Kind == "port-busy" {
		return c
	}
	f := strings.Fields(c.What)
	if len(f) >= 2 {
		c.What = f[0] + " " + f[1] + " a port counter"
	}
	c.Kind = "port"
	return c
}

// risesWindows: the VM page's range picker drives "What changed" up to 12
// hours (the same windows as Who is hurting it, docs/ui-objects.md). Stored
// metrics only, 5-minute steps: 12 h is 144 points per series, no source call.
var risesWindows = map[string]time.Duration{"1h": time.Hour, "3h": 3 * time.Hour, "6h": 6 * time.Hour, "12h": 12 * time.Hour}

func (s *Server) loadVMRises(ctx context.Context, t *topology.Snapshot, vm *topology.VMDetail, window time.Duration) *VMRises {
	if window <= 0 {
		window = portLoadWindow
	}
	out := &VMRises{VC: vm.VC, VM: vm.Name, Host: vm.Host, Window: shortDur(window), Changes: []LoadChange{}}
	step := 5 * time.Minute
	end := portHistEnd(evalAt(ctx), step)
	start := end.Add(-window)
	tl := &VMTimeline{Start: start.Unix(), End: end.Unix(), Step: int(step.Seconds())}
	win := fmt.Sprintf("[%ds]", int(step.Seconds()))
	// usual: per change, the expressions that read the same hours on earlier days.
	type usualReq struct {
		exprs  []string
		useMax bool
		scale  float64
		floor  float64
		band   *UsualBand
	}
	usual := map[int]*usualReq{} // by index in out.Changes
	add := func(c LoadChange, r *usualReq) {
		out.Changes = append(out.Changes, c)
		if r != nil {
			usual[len(out.Changes)-1] = r
		}
	}
	avgOff := func(metric, sel string) string { return "max(avg_over_time(" + metric + sel + win + usualOff + "))" }
	// series runs one range query by (vc, vm) and returns points per "vc/vm".
	series := func(metric, sel string) map[string][][2]float64 {
		ser, err := s.Metrics.QueryRange(ctx, "max by (vc, vm) (avg_over_time("+metric+sel+win+"))", start, end, step)
		if err != nil {
			return nil
		}
		m := map[string][][2]float64{}
		for _, x := range ser {
			m[x.Labels["vc"]+"/"+x.Labels["vm"]] = x.Points
		}
		return m
	}
	sum := func(a, b [][2]float64, scale float64) [][2]float64 {
		byT := map[float64]float64{}
		for _, l := range [][][2]float64{a, b} {
			for _, p := range l {
				byT[p[0]] += p[1] * scale
			}
		}
		pts := make([][2]float64, 0, len(byT))
		for k, v := range byT {
			pts = append(pts, [2]float64{k, round2(v)})
		}
		slices.SortFunc(pts, func(x, y [2]float64) int { return cmp.Compare(x[0], y[0]) })
		return pts
	}
	self := vm.VC + "/" + vm.Name
	one := `{vc=` + pql(vm.VC) + `,vm=` + pql(vm.Name) + `}`
	// The VM's latency: the slower of read and write at each step.
	rl, wl := series("sanset_vm_read_latency_ms", one)[self], series("sanset_vm_write_latency_ms", one)[self]
	lat := map[float64]float64{}
	for _, l := range [][][2]float64{rl, wl} {
		for _, p := range l {
			lat[p[0]] = max(lat[p[0]], p[1])
		}
	}
	for k, v := range lat {
		tl.Latency = append(tl.Latency, [2]float64{k, round2(v)})
	}
	slices.SortFunc(tl.Latency, func(x, y [2]float64) int { return cmp.Compare(x[0], y[0]) })
	if since, normal, now, ok := riseOf(tl.Latency, 2); ok {
		out.Began = since
		add(LoadChange{What: "latency ms", Kind: "latency", VC: vm.VC, VM: vm.Name, Now: now, Normal: normal, Since: since},
			&usualReq{exprs: []string{avgOff("sanset_vm_read_latency_ms", one), avgOff("sanset_vm_write_latency_ms", one)}, useMax: true, scale: 1, floor: 2})
	}
	// The host's HBAs: one slower than the others is the HBA or its link.
	if vm.Host != "" {
		for _, m := range []string{"sanset_esx_hba_read_latency_ms", "sanset_esx_hba_write_latency_ms"} {
			ser, err := s.Metrics.QueryRange(ctx, "max by (hba, wwpn) (avg_over_time("+m+`{vc=`+pql(vm.VC)+`,host=`+pql(vm.Host)+`}`+win+"))", start, end, step)
			if err != nil {
				continue
			}
			for _, x := range ser {
				if since, normal, now, ok := riseOf(x.Points, 2); ok {
					what := strings.TrimSuffix(strings.TrimPrefix(m, "sanset_esx_hba_"), "_ms")
					hsel := `{vc=` + pql(vm.VC) + `,host=` + pql(vm.Host) + `,hba=` + pql(x.Labels["hba"]) + `}`
					add(LoadChange{What: cmp.Or(x.Labels["hba"], x.Labels["wwpn"]) + " " + strings.ReplaceAll(what, "_", " ") + " ms", Kind: "hba", Host: vm.Host, Now: now, Normal: normal, Since: since},
						&usualReq{exprs: []string{avgOff(m, hsel)}, useMax: true, scale: 1, floor: 2})
				}
			}
		}
	}
	// Inside the host: CPU ready and I/O queued in ESXi.
	for _, x := range []struct {
		metric, what string
		floor        float64
	}{{"sanset_vm_cpu_ready_pct", "CPU ready %", 3}, {"sanset_vm_outstanding_io", "outstanding I/O (queued in ESXi)", 8}} {
		if pts := series(x.metric, one)[self]; len(pts) > 0 {
			if since, normal, now, ok := riseOf(pts, x.floor); ok {
				add(LoadChange{What: x.what, Kind: "host", VC: vm.VC, VM: vm.Name, Host: vm.Host, Now: now, Normal: normal, Since: since},
					&usualReq{exprs: []string{avgOff(x.metric, one)}, useMax: true, scale: 1, floor: x.floor})
			}
		}
	}
	// The array's own latency for the VM's devices (as the VM page's array view).
	for _, dv := range vmDevices(vm, 4) {
		ld, err := t.LUN(ctx, dv[0])
		if err != nil {
			continue
		}
		var objs []latObj
		if o, ok := deviceOwnObj(ld); ok {
			objs = append(objs, o)
		}
		if o, ok := deviceLatObj(ld); ok {
			objs = append(objs, o) // a PowerMax device's storage group: its numbers rise when the device's are not kept
		}
	objLoop:
		for _, o := range objs {
			for _, q := range []struct{ q, what string }{{o.write, "write latency ms"}, {o.read, "read latency ms"}} {
				ser, err := s.Metrics.QueryRange(ctx, q.q, start, end, step)
				if err != nil || len(ser) == 0 {
					continue
				}
				fs := finiteSeries(ser)
				if len(fs) == 0 {
					continue
				}
				if since, normal, now, ok := riseOf(fs[0].Points, 2); ok {
					add(LoadChange{What: o.Label + " " + q.what, Kind: "array", Host: o.System, Now: now, Normal: normal, Since: since}, nil)
					break objLoop
				}
			}
		}
	}
	// The objects its LUNs share on the array: misaligned writes, sibling
	// LUNs and volumes, the group's IOPS, cache hits and hottest device,
	// pool space, SDS states, rebuilds (vmrises_scope.go).
	for _, sr := range s.scopeRises(ctx, t, vm, start, end, step, out.Began) {
		c := sr.c
		var u *usualReq
		if len(sr.usual) > 0 {
			u = &usualReq{exprs: sr.usual, scale: sr.scale, floor: sr.floor}
		}
		if s.gameBlind { // a detective game day: the numbers, not the other objects' names
			if c.Kind == "config" {
				c = LoadChange{Kind: "config", What: "a setting on its path", Since: c.Since}
			} else {
				c = blindScopeRow(c, nil)
			}
		}
		add(c, u)
	}
	// The VM's own memory read back from swap (a memory limit, a host short of RAM).
	if pts := series("sanset_vm_mem_swapin_mbps", one)[self]; len(pts) > 0 {
		if since, normal, now, ok := riseOf(pts, 1); ok {
			add(LoadChange{What: "memory swapped in MB/s", Kind: "host", VC: vm.VC, VM: vm.Name, Host: vm.Host, Now: now, Normal: normal, Since: since}, nil)
		}
	}
	// The host's ESXi log: storage lines per 5 minutes (paths dead, QUEUE FULL, aborts).
	if s.Events != nil && vm.Host != "" {
		if lines, err := s.Events.Events(ctx, start, end, 5000); err == nil {
			counts := map[int64]float64{}
			var last string
			mine := vmNAAs(vm)
			for _, l := range lines {
				h := strings.ToLower(l.Host)
				if h != strings.ToLower(vm.Host) && !strings.HasPrefix(h, strings.ToLower(vm.Host)+".") {
					continue
				}
				if !logForVM(l.Msg, mine) { // a line about another VM's device on the host
					continue
				}
				counts[l.Time.Truncate(step).Unix()]++
				if last == "" {
					last = l.Msg // newest first
				}
			}
			if len(counts) > 0 {
				// Lines in the 15 minutes up to each step: a line every 10
				// minutes is a steady run, not on-off.
				var pts [][2]float64
				for t := start; !t.After(end); t = t.Add(step) {
					n := counts[t.Unix()] + counts[t.Add(-step).Unix()] + counts[t.Add(-2*step).Unix()]
					pts = append(pts, [2]float64{float64(t.Unix()), n})
				}
				since, normal, now, ok := riseOf(pts, 2)
				if !ok { // the newest step may still be filling: read up to the one before
					since, normal, now, ok = riseOf(pts[:len(pts)-1], 2)
				}
				if ok {
					add(LoadChange{What: "storage log lines per 15 min", Kind: "log", Host: vm.Host, Now: now, Normal: normal, Since: since, Sample: clipAround(last, "Failed:", 120)}, nil)
				}
			}
		}
	}
	// Load of the VM and its neighbours (same host, same datastore LUN).
	names := []string{vm.Name}
	if vm.Host != "" {
		if h, err := t.Host(ctx, vm.VC, vm.Host); err == nil && h != nil {
			names = append(names, h.VMNames...)
		}
	}
	names = append(names, vm.SharedDatastoreVMs...)
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) > vmRisesNeighbours {
		names = names[:vmRisesNeighbours]
		if !slices.Contains(names, vm.Name) {
			names = append(names, vm.Name)
		}
	}
	sel := `{vc=` + pql(vm.VC) + `,vm=~` + metricRE(names) + `}`
	rk, wk := series("sanset_vm_read_kbps", sel), series("sanset_vm_write_kbps", sel)
	ri, wi := series("sanset_vm_read_iops", sel), series("sanset_vm_write_iops", sel)
	// The worst 20 seconds of each 5 minutes: a VM that bursts fills a queue
	// while its 15-minute average looks ordinary.
	rp, wp := series("sanset_vm_read_iops_peak", sel), series("sanset_vm_write_iops_peak", sel)
	type cand struct {
		c    LoadChange
		pts  [][2]float64
		rise float64
		u    *usualReq
	}
	var mbs, ios, pks []cand
	for _, n := range names {
		k := vm.VC + "/" + n
		kind := "neighbour"
		if n == vm.Name {
			kind = "load"
		}
		if pts := sum(rk[k], wk[k], 1.0/1024); len(pts) > 0 {
			if since, normal, now, ok := riseOf(pts, 20); ok {
				vsel := `{vc=` + pql(vm.VC) + `,vm=` + pql(n) + `}`
				mbs = append(mbs, cand{LoadChange{What: "MB/s", Kind: kind, VC: vm.VC, VM: n, Host: vm.Host, Now: now, Normal: normal, Since: since}, pts, now - normal,
					&usualReq{exprs: []string{avgOff("sanset_vm_read_kbps", vsel), avgOff("sanset_vm_write_kbps", vsel)}, scale: 1.0 / 1024, floor: 20}})
			}
		}
		if pts := sum(ri[k], wi[k], 1); len(pts) > 0 {
			if since, normal, now, ok := riseOf(pts, 500); ok {
				vsel := `{vc=` + pql(vm.VC) + `,vm=` + pql(n) + `}`
				ios = append(ios, cand{LoadChange{What: "IOPS", Kind: kind, VC: vm.VC, VM: n, Host: vm.Host, Now: now, Normal: normal, Since: since}, pts, now - normal,
					&usualReq{exprs: []string{avgOff("sanset_vm_read_iops", vsel), avgOff("sanset_vm_write_iops", vsel)}, scale: 1, floor: 500}})
			}
		}
	}
	for _, n := range names {
		k := vm.VC + "/" + n
		if pts := sum(rp[k], wp[k], 1); len(pts) > 0 {
			if since, normal, now, ok := riseOf(pts, 5000); ok && now >= 3*normal {
				kind := "neighbour"
				if n == vm.Name {
					kind = "load"
				}
				vsel := `{vc=` + pql(vm.VC) + `,vm=` + pql(n) + `}`
				pks = append(pks, cand{LoadChange{What: "IOPS peak", Kind: kind, VC: vm.VC, VM: n, Host: vm.Host, Now: now, Normal: normal, Since: since}, pts, now / max(normal, 1),
					&usualReq{exprs: []string{avgOff("sanset_vm_read_iops_peak", vsel), avgOff("sanset_vm_write_iops_peak", vsel)}, scale: 1, floor: 5000}})
			}
		}
	}
	// Its own load that FELL (an IOPS limit, a throttle: IOPS 500 -> 150).
	for _, x := range []struct {
		what  string
		pts   [][2]float64
		floor float64
	}{{"IOPS", sum(ri[self], wi[self], 1), 100}, {"MB/s", sum(rk[self], wk[self], 1.0/1024), 10}} {
		if since, normal, now, ok := fallOf(x.pts, x.floor); ok {
			add(LoadChange{What: x.what, Kind: "load", VC: vm.VC, VM: vm.Name, Host: vm.Host, Now: now, Normal: normal, Since: since}, nil)
		}
	}
	byRise := func(a, b cand) int { return cmp.Compare(b.rise, a.rise) }
	slices.SortFunc(mbs, byRise)
	slices.SortFunc(ios, byRise)
	slices.SortFunc(pks, byRise)
	if s.gameBlind { // a detective game day: a neighbour's rise, not its name
		onHost := map[string]bool{}
		if h, err := t.Host(ctx, vm.VC, vm.Host); err == nil && h != nil {
			for _, n := range h.VMNames {
				onHost[n] = true
			}
		}
		mbs, ios = blindNeighbours(mbs, onHost, func(c *cand) *LoadChange { return &c.c }), blindNeighbours(ios, onHost, func(c *cand) *LoadChange { return &c.c })
		pks = blindNeighbours(pks, onHost, func(c *cand) *LoadChange { return &c.c })
	}
	var best *cand
	for _, l := range [][]cand{mbs, ios, pks[:min(len(pks), 1)]} {
		for i := range l[:min(len(l), 3)] {
			add(l[i].c, l[i].u)
			if best == nil || l[i].c.What == "MB/s" && best.c.What != "MB/s" && l[i].c.Kind == "neighbour" {
				best = &l[i]
			}
		}
	}
	if best != nil {
		tl.Load, tl.LoadName, tl.Since = best.pts, best.c.VM+" "+best.c.What, best.c.Since
		if best.c.VM == "" {
			tl.LoadName = "" // blind: the neighbour is not named
		}
	}
	// The switch ports on the VM's path: host side (up to 4), then the
	// ports facing the array (up to 4 more): a dim optic or a full link
	// toward the array shows there, not on the host's port.
	type swPort struct{ Switch, SwitchPort, Fabric string }
	var ports []swPort
	seen := map[string]bool{}
	for _, p := range vm.Paths {
		k := p.Switch + "/" + p.SwitchPort
		if p.Switch == "" || p.SwitchPort == "" || seen[k] || len(ports) >= 4 {
			continue
		}
		seen[k] = true
		ports = append(ports, swPort{p.Switch, p.SwitchPort, p.Fabric})
	}
	host := len(ports)
	for _, p := range vm.Paths {
		for _, tg := range p.Targets {
			k := tg.Switch + "/" + tg.SwitchPort
			if tg.Switch == "" || tg.SwitchPort == "" || seen[k] || len(ports) >= host+4 {
				continue
			}
			seen[k] = true
			ports = append(ports, swPort{tg.Switch, tg.SwitchPort, cmp.Or(tg.Fabric, p.Fabric)})
		}
	}
	for _, p := range ports {
		h, err := s.loadPortHistory(ctx, p.Switch, p.SwitchPort, window, end)
		psel := `{instance=` + pql(p.Switch) + `,port=` + pql(p.SwitchPort) + `}`
		if err != nil || h == nil {
			continue
		}
		// Credit-loss recoveries per step (not in the port history): a link
		// that loses R_RDYs (a bad SFP or cable) resets its credits.
		var credit [][2]float64
		if ser, err := s.Metrics.QueryRange(ctx, fmt.Sprintf("max by (instance, port) (increase(sanset_mds_port_credit_loss_total%s%s) <= %g)", psel, win, counterPerSec["sanset_mds_port_credit_loss_total"]*2*step.Seconds()), start, end, step); err == nil && len(ser) > 0 {
			credit = ser[0].Points
		}
		for _, x := range []struct {
			kind, what string
			pts        [][2]float64
			floor      float64
			usual      string
			scale      float64
		}{{"port-busy", "busy %", h.Util, 15, avgOff("sanset_mds_port_utilization_ratio", psel), 100},
			{"port-txwait", "TxWait %", h.TxWait, 1, "max(increase(sanset_mds_port_txwait_total" + psel + win + usualOff + "))", 2.5e-6 / step.Seconds() * 100},
			{"port-crc", "CRC errors per 5 min", h.CRC, 5, "max(increase(sanset_mds_port_crc_errors_total" + psel + win + usualOff + "))", 1},
			{"port-creditloss", "credit loss recoveries per 5 min", credit, 1, "max(increase(sanset_mds_port_credit_loss_total" + psel + win + usualOff + "))", 1}} {
			if since, normal, now, ok := riseOf(x.pts, x.floor); ok {
				add(blindPortRow(s.gameBlind, LoadChange{What: p.Switch + " " + p.SwitchPort + " " + x.what, Kind: x.kind, Host: p.Fabric, Now: now, Normal: normal, Since: since}),
					&usualReq{exprs: []string{x.usual}, useMax: true, scale: x.scale, floor: x.floor})
			}
		}
		// Link resets, FEC and DIRL on the same port (vmrises_link.go).
		for _, x := range s.linkRiseSeries(ctx, psel, win, start, end, step) {
			if since, normal, now, ok := riseOf(x.pts, x.floor); ok {
				add(blindPortRow(s.gameBlind, LoadChange{What: p.Switch + " " + p.SwitchPort + " " + x.what, Kind: x.kind, Host: p.Fabric, Now: now, Normal: normal, Since: since}),
					&usualReq{exprs: []string{x.usual}, useMax: true, scale: x.scale, floor: x.floor})
			}
		}
	}
	// Settings that changed: QoS, host I/O limits, queue depth, the path.
	for _, c := range s.vmConfigChanges(ctx, t, vm, start, end, step) {
		if s.gameBlind { // a detective game day: when, not what nor to which value
			c = LoadChange{Kind: "config", What: "a setting on its path", Since: c.Since}
		}
		add(c, nil)
	}
	// Usual at this hour: the same hours on earlier days, for every rise.
	var fns []func()
	if s.gameBlind { // "usual at this hour" would tell the herring from the cause
		usual = nil
	}
	for _, r := range usual {
		fns = append(fns, func() { r.band = s.usualAt(ctx, r.exprs, r.useMax, r.scale, start, end, step) })
	}
	parallel(fns...)
	loadUsual, latNew := false, false
	for i, r := range usual {
		c := &out.Changes[i]
		judgeUsual(c, r.band, r.floor)
		switch {
		case c.Kind == "latency":
			tl.LatencyUsual = r.band
			latNew = !c.IsUsual
		case c.Kind == "load" || c.Kind == "neighbour":
			loadUsual = loadUsual || c.IsUsual
			if best != nil && c.VM == best.c.VM && c.What == best.c.What {
				tl.LoadUsual = r.band
			}
		}
	}
	out.UsualLoadNewHurt = loadUsual && latNew
	// Another object's rise that began well after the latency did is not
	// what changed (vmrises_more.go); an ONTAP event the change feed already
	// lists is one row.
	feed := ""
	for _, c := range out.Changes {
		if c.Kind == "config" && c.Host == "" { // the change feed's rows
			feed += " " + c.After
		}
	}
	out.Changes = slices.DeleteFunc(out.Changes, func(c LoadChange) bool {
		if c.Kind == "config" && c.What == "ONTAP event" && c.Host != "" && c.After != "" && strings.Contains(feed, strings.SplitN(c.After, " (", 2)[0]) {
			return true
		}
		return lateRow(c, out.Began)
	})
	// Usual rises last: what is new reads first.
	slices.SortStableFunc(out.Changes, func(a, b LoadChange) int {
		if (a.Kind == "config") != (b.Kind == "config") { // what someone changed reads first
			if a.Kind == "config" {
				return -1
			}
			return 1
		}
		if a.IsUsual != b.IsUsual {
			if a.IsUsual {
				return 1
			}
			return -1
		}
		return 0
	})
	if tl.Since == 0 {
		tl.Since = out.Began
	}
	if len(tl.Latency) > 0 {
		out.Timeline = tl
	}
	return out
}

// fallOf finds the last fall in pts, as riseOf finds a rise: the run of
// points at the end below the normal before them (under 2/3 of it and at
// least floor less). A VM held back by an IOPS limit or a throttle does less
// I/O than it did (500 to 150 IOPS): that is "what changed" too.
func fallOf(pts [][2]float64, floor float64) (since int64, normal, now float64, ok bool) {
	if len(pts) < 6 {
		return 0, 0, 0, false
	}
	vals := make([]float64, 0, len(pts)/2)
	for _, p := range pts[:len(pts)/2] {
		vals = append(vals, p[1])
	}
	base := median(vals)
	low := func(v float64) bool { return v < base/1.5 && v <= base-floor }
	now = pts[len(pts)-1][1]
	if base < 2*floor || !low(now) {
		return 0, 0, 0, false
	}
	i := len(pts) - 1
	for i > 0 && low(pts[i-1][1]) {
		i--
	}
	if i == 0 || len(pts)-i < 2 { // one low step is a dip, not a change
		return 0, 0, 0, false
	}
	before := make([]float64, 0, i)
	for _, p := range pts[:i] {
		before = append(before, p[1])
	}
	return int64(pts[i][0]), round2(median(before)), now, true
}

// blindNeighbours: in a detective game day the VM page does not name the VM
// next door that rose (that is the case's answer). The biggest rise stays,
// as "a VM on the same host" (or datastore), with no VM name; the rest go.
func blindNeighbours[T any](l []T, onHost map[string]bool, c func(*T) *LoadChange) []T {
	out := l[:0:0]
	named := false
	for i := range l {
		x := c(&l[i])
		if x.Kind != "neighbour" {
			out = append(out, l[i])
			continue
		}
		if named {
			continue
		}
		named = true
		x.Object = "a VM on the same datastore"
		if onHost[x.VM] {
			x.Object = "a VM on the same host"
		}
		x.VM, x.VC = "", ""
		out = append(out, l[i])
	}
	return out
}

// vmNAAs are the VM's devices, lower case.
func vmNAAs(vm *topology.VMDetail) []string {
	var out []string
	for _, d := range vmDevices(vm, 64) {
		out = append(out, strings.ToLower(d[0]))
	}
	return out
}

// logForVM: an ESXi log line counts for the VM when it names one of the VM's
// devices, or names no device at all (an HBA or link line). A line about
// another VM's device on the same host does not.
func logForVM(msg string, naas []string) bool {
	m := strings.ToLower(msg)
	if !strings.Contains(m, "naa.") && !strings.Contains(m, "eui.") {
		return true
	}
	for _, n := range naas {
		if n != "" && strings.Contains(m, n) {
			return true
		}
	}
	return false
}

// clipAround clips s to about n characters, keeping the text after tok in
// view: an NMP line's status ("Failed: H:0x0 D:0x28 P:0x0", QUEUE FULL)
// sits past the first 120 characters.
func clipAround(s, tok string, n int) string {
	i := strings.Index(s, tok)
	if len(s) <= n || i < 0 || i+len(tok)+40 <= n {
		return clip(s, n)
	}
	from := max(0, i-n/3)
	return "…" + clip(strings.TrimSpace(s[from:]), n)
}
