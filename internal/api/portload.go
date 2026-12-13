package api

// GET /api/fabric/port-load?switch=&port=: who drives the load on one MDS
// port. Behind a UCS fabric interconnect many hosts share one MDS port (the
// FI's uplinks form a port-channel to the MDS), so the port alone names no
// host: the hosts are the vHBAs logged in through it (NPIV, ViaFI), each
// with its HBA's MB/s from Aria or vCenter, and their busiest VMs. A member
// of a port-channel answers for the whole port-channel (frames of every
// vHBA spread over all members) and lists the members side by side, so a
// slower or fuller member stands out.

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// PortLoad is the answer.
type PortLoad struct {
	Switch, Port string
	// PortChannel: the port-channel the port belongs to ("" when none).
	PortChannel string       `json:",omitempty"`
	Members     []PortMember `json:",omitempty"`
	FI          string       `json:",omitempty"` // "domain/A" when a UCS FI's uplinks log in here
	Hosts       []LoadHost   // busiest first
	HostsTotal  int          // hosts logged in through the port (or its port-channel)
	// HostsMBps, HostsIOPS: every host's HBA on the link together (not only
	// the hosts listed); PortMBps: the link's own Rx + Tx from the switch, now.
	HostsMBps *float64 `json:",omitempty"`
	HostsIOPS *float64 `json:",omitempty"`
	PortMBps  *float64 `json:",omitempty"`
	VMs       []LoadVM // the busiest VMs on the link: their share on it first (UX audit F130)
	Notes     []string `json:",omitempty"`
	// What changed in the last hours: the port's busy % and TxWait, and the
	// busiest VMs' MB/s, each with when it rose and its normal before.
	Changes  []LoadChange  `json:",omitempty"`
	Timeline *LoadTimeline `json:",omitempty"`
	// Drain: behind a UCS FI (NPV), which vHBA is the likely slow drainer,
	// from SAN Analytics per initiator (fidrain.go). Nil: not an FI port.
	Drain *FIDrain `json:",omitempty"`
}

// LoadChange is one number that rose: Now against Normal (the median
// before it rose), since Since (unix seconds).
type LoadChange struct {
	What, Kind   string // Kind: busy | txwait | vm
	VC, VM, Host string `json:",omitempty"`
	Now, Normal  float64
	Since        int64
	Sample       string `json:",omitempty"` // a log line, for Kind log
	// Usual: the highest the same hours reached on earlier days (usual.go);
	// IsUsual: Now is within it, a daily or weekly routine, not a change.
	// Kind config: a setting changed on Object, from Before to After.
	Object, Before, After string   `json:",omitempty"`
	Usual                 *float64 `json:",omitempty"`
	IsUsual               bool     `json:",omitempty"`
	// NoHistory: the state was already there when its history starts (its
	// series begins inside the window, or SANset keeps none): Since is where
	// the history starts, not when it changed (vmrises_more.go).
	NoHistory bool `json:",omitempty"`
}

// LoadTimeline is the chart under "What changed": the port and the VM
// that rose most, over the last hours.
type LoadTimeline struct {
	Start, End   int64
	Step         int
	Busy, TxWait [][2]float64
	VM           string       `json:",omitempty"`
	VMMBps       [][2]float64 `json:",omitempty"`
	// The same hours on earlier days (usual.go): the port's busy % and the VM's MB/s.
	BusyUsual *UsualBand `json:",omitempty"`
	VMUsual   *UsualBand `json:",omitempty"`
	Since     int64      `json:",omitempty"`
}

// PortMember is one member of the port's port-channel.
type PortMember struct {
	Port, State, Speed string
	Util, TxWait       *float64 `json:",omitempty"` // % now (15 min)
	RxMBps, TxMBps     *float64 `json:",omitempty"` // now (15 min); the port-channel's are their sum
}

// LoadHost is one ESXi host logged in through the port.
type LoadHost struct {
	VC, Host, WWPN, HBA string
	MBps, IOPS          *float64 `json:",omitempty"` // its HBA on this fabric, read + write
	ViaFI               string   `json:",omitempty"`
}

// LoadVM is one VM on those hosts.
type LoadVM struct {
	VC, VM, Host string
	MBps, IOPS   float64 // the VM's total, all its paths on both fabrics
	// PortMBps, PortIOPS: its share on this link, by its host's HBA on the
	// link against all the host's HBAs; the VMs of a host never add up to
	// more than that HBA. Nil when the host's HBA numbers are not read.
	PortMBps *float64 `json:",omitempty"`
	PortIOPS *float64 `json:",omitempty"`
}

const (
	portLoadHosts = 30  // hosts listed
	portLoadVMs   = 10  // VMs listed
	portLoadVMCap = 600 // VMs asked about (of the busiest hosts)
)

func (s *Server) portLoad(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	sw, port := r.URL.Query().Get("switch"), r.URL.Query().Get("port")
	if sw == "" || port == "" {
		return nil, httpErr{http.StatusBadRequest, errBadArg("switch and port")}
	}
	return s.loadPortLoad(r.Context(), t, sw, port)
}

type errBadArg string

func (e errBadArg) Error() string { return "give " + string(e) }

func (s *Server) loadPortLoad(ctx context.Context, t *topology.Snapshot, sw, port string) (*PortLoad, error) {
	out, ports, err := portHostsOf(ctx, t, sw, port)
	if err != nil {
		return nil, err
	}
	return s.portLoadNumbers(ctx, t, out, sw, port, ports)
}

// portHostsOf is the port's port-channel and the hosts logged in through it
// (and, behind a UCS FI, the vHBAs pinned to it): no metrics read.
func portHostsOf(ctx context.Context, t *topology.Snapshot, sw, port string) (*PortLoad, []string, error) {
	d, err := t.SwitchPage(ctx, sw)
	if err != nil {
		return nil, nil, httpErr{http.StatusNotFound, errBadArg("a switch SANset knows")}
	}
	out := &PortLoad{Switch: sw, Port: port, Hosts: []LoadHost{}, VMs: []LoadVM{}}
	ports := []string{port}
	for _, pc := range d.PortChannels {
		in := pc.Name == port
		for _, m := range pc.Members {
			in = in || m.Port == port
		}
		if !in {
			continue
		}
		out.PortChannel = pc.Name
		ports = []string{pc.Name}
		for _, m := range pc.Members {
			ports = append(ports, m.Port)
			out.Members = append(out.Members, PortMember{Port: m.Port, State: m.State, Speed: m.Speed})
		}
	}
	// Logins on the port and, for a port-channel, on the channel and every member.
	seen := map[string]bool{}
	var logins []topology.PortLogin
	for _, p := range d.PortList {
		if !slices.Contains(ports, p.Port) {
			continue
		}
		for _, l := range p.Logins {
			if !seen[l.WWPN] {
				seen[l.WWPN] = true
				logins = append(logins, l)
			}
		}
	}
	for _, l := range logins {
		if l.FI != "" && out.FI == "" {
			out.FI = l.FI
		}
		if l.Host == "" {
			continue
		}
		if out.FI == "" && l.ViaFI != "" {
			out.FI = l.ViaFI
		}
		out.Hosts = append(out.Hosts, LoadHost{VC: l.VC, Host: l.Host, WWPN: l.WWPN, ViaFI: l.ViaFI})
	}
	// An FI uplink (NPV): the vHBAs behind it may be listed on the FI rather
	// than on this port (FDISC logins can sit on a member or another
	// interface). Add the FI's ESXi vHBAs that go over this link: pinned to
	// one of its uplinks or port-channels that land here, or not pinned.
	if out.FI != "" && len(out.Hosts) == 0 || out.FI != "" && out.PortChannel != "" {
		if dom, side, ok := strings.Cut(out.FI, "/"); ok {
			if fi, err := t.FIDetail(ctx, dom, side); err == nil && fi != nil {
				here := map[string]bool{}
				for _, u := range fi.Uplinks {
					if u.Switch == sw && slices.Contains(ports, u.SwitchPort) {
						here[u.Port] = true
						if u.PortChannel != "" {
							here["pc-"+strings.TrimPrefix(u.PortChannel, "pc-")] = true
						}
					}
				}
				for _, pc := range fi.PortChannels {
					if pc.Switch == sw && slices.Contains(ports, pc.SwitchPort) {
						here["pc-"+pc.ID] = true
					}
				}
				for _, v := range fi.VHBAs {
					if v.Host == "" || seen[v.WWPN] || len(here) == 0 || v.Pinned != "" && !here[v.Pinned] {
						continue
					}
					seen[v.WWPN] = true
					out.Hosts = append(out.Hosts, LoadHost{VC: v.VC, Host: v.Host, WWPN: v.WWPN, HBA: v.VHBA, ViaFI: out.FI})
				}
			}
		}
	}
	out.HostsTotal = len(out.Hosts)
	return out, ports, nil
}

// portLoadNumbers adds the members' load, each host's MB/s, the busiest VMs,
// what changed and, behind a UCS FI, the likely slow drainer (fidrain.go).
func (s *Server) portLoadNumbers(ctx context.Context, t *topology.Snapshot, out *PortLoad, sw, port string, ports []string) (*PortLoad, error) {
	byWWPN := map[string]*LoadHost{}
	for i := range out.Hosts {
		byWWPN[strings.ToLower(out.Hosts[i].WWPN)] = &out.Hosts[i]
	}
	if s.Metrics == nil {
		return out, nil
	}
	if out.FI != "" {
		out.Drain = s.fiDrain(ctx, t, sw, out.Hosts)
	}
	// Members side by side: busy and TxWait now.
	if len(out.Members) > 0 {
		var names []string
		for _, m := range out.Members {
			names = append(names, m.Port)
		}
		sel := `{instance=` + pql(sw) + `,port=~` + metricRE(names) + `}`
		util, _ := s.instant(ctx, "max by (instance, port) (avg_over_time(sanset_mds_port_utilization_ratio"+sel+"[15m]))", func(l map[string]string) string { return l["port"] })
		tw, _ := s.instant(ctx, "max by (instance, port) (increase(sanset_mds_port_txwait_total"+sel+"[15m]))", func(l map[string]string) string { return l["port"] })
		rx, _ := s.instant(ctx, "max by (instance, port) (avg_over_time(sanset_mds_port_rx_bytes_per_second"+sel+"[15m]))", func(l map[string]string) string { return l["port"] })
		tx, _ := s.instant(ctx, "max by (instance, port) (avg_over_time(sanset_mds_port_tx_bytes_per_second"+sel+"[15m]))", func(l map[string]string) string { return l["port"] })
		for i := range out.Members {
			if v, ok := rx[out.Members[i].Port]; ok {
				out.Members[i].RxMBps = fp(round2(v / 1e6))
			}
			if v, ok := tx[out.Members[i].Port]; ok {
				out.Members[i].TxMBps = fp(round2(v / 1e6))
			}
			if v, ok := util[out.Members[i].Port]; ok {
				x := round2(v * 100)
				out.Members[i].Util = &x
			}
			if v, ok := tw[out.Members[i].Port]; ok {
				x := round2(min(v*2.5e-6/900*100, 100))
				out.Members[i].TxWait = &x
			}
		}
	}
	// The link's own Rx + Tx (the port-channel's when the port is in one: its
	// members' sum), for the totals row under the hosts.
	{
		link := port
		if out.PortChannel != "" {
			link = out.PortChannel
		}
		sel := `{instance=` + pql(sw) + `,port=` + pql(link) + `}`
		var tot float64
		var got bool
		for _, m := range []string{"sanset_mds_port_rx_bytes_per_second", "sanset_mds_port_tx_bytes_per_second"} {
			v, _ := s.instant(ctx, "max by (instance, port) (avg_over_time("+m+sel+"[15m]))", func(map[string]string) string { return "" })
			if x, ok := v[""]; ok {
				tot, got = tot+x, true
			}
		}
		if got {
			out.PortMBps = fp(round2(tot / 1e6))
		}
	}
	// Each host's HBA on this fabric, by its WWPN (Aria or vCenter).
	if len(byWWPN) > 0 {
		var ws []string
		for w := range byWWPN {
			ws = append(ws, w)
		}
		slices.Sort(ws)
		hs := map[string]bool{}
		for _, h := range out.Hosts {
			hs[h.Host] = true
		}
		hl := slices.Sorted(maps.Keys(hs))
		sel := `{host=~` + metricRE(hl) + `,wwpn=~"(?i)` + strings.Trim(metricRE(ws), `"`) + `"}` // WWPN spelling differs by source
		key := func(l map[string]string) string { return strings.ToLower(l["wwpn"]) + "\x00" + l["hba"] }
		for _, m := range []struct {
			metrics []string
			set     func(h *LoadHost, v float64)
		}{
			{[]string{"sanset_esx_hba_read_kbps", "sanset_esx_hba_write_kbps"}, func(h *LoadHost, v float64) { x := round2(v / 1024); h.MBps = &x }},
			{[]string{"sanset_esx_hba_read_iops", "sanset_esx_hba_write_iops"}, func(h *LoadHost, v float64) { x := round2(v); h.IOPS = &x }},
		} {
			sum := map[string]float64{}
			for _, name := range m.metrics {
				vals, _ := s.instant(ctx, "max by (wwpn, hba) (last_over_time("+name+sel+"[15m]))", key)
				for k, v := range vals {
					sum[k] += v
				}
			}
			for k, v := range sum {
				w, hba, _ := strings.Cut(k, "\x00")
				if h := byWWPN[w]; h != nil {
					h.HBA = hba
					m.set(h, v)
				}
			}
		}
	}
	val := func(p *float64) float64 {
		if p == nil {
			return -1
		}
		return *p
	}
	slices.SortStableFunc(out.Hosts, func(a, b LoadHost) int {
		return cmp.Or(cmp.Compare(val(b.MBps), val(a.MBps)), cmp.Compare(val(b.IOPS), val(a.IOPS)), cmp.Compare(a.Host, b.Host))
	})
	// The busiest VMs of the busiest hosts: the VMs whose I/O crosses the port.
	hostSet := map[string]bool{}
	for i, h := range out.Hosts {
		if i >= portLoadHosts {
			break
		}
		hostSet[h.VC+"/"+h.Host] = true
	}
	var vms []LoadVM
	if len(hostSet) > 0 {
		// The VMs whose paths cross the port (or its port-channel); behind an
		// FI whose vHBAs are not listed on the port, the VMs of the FI.
		vmSeen := map[string]bool{}
		for _, ref := range []struct{ kind, val string }{{"port", sw + "/" + port}, {"port", sw + "/" + out.PortChannel}, {"fi", out.FI}} {
			if ref.val == "" || strings.HasSuffix(ref.val, "/") || len(vms) >= portLoadVMCap {
				continue
			}
			// The impact answer is per snapshot: shared with /api/impact (impCache).
			im, err := s.impCache.get(t, ref.kind+"|"+ref.val, func() (*topology.Impact, error) {
				ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
				defer cancel()
				return t.Impact(ictx, ref.kind, ref.val)
			})
			if err != nil || im == nil {
				continue
			}
			for _, l := range [][]topology.ImpactVM{im.LoseAccess, im.LoseRedundancy} {
				for _, v := range l {
					k := v.VC + "/" + v.Name
					if hostSet[v.VC+"/"+v.Host] && !vmSeen[k] && len(vms) < portLoadVMCap {
						vmSeen[k] = true
						vms = append(vms, LoadVM{VC: v.VC, VM: v.Name, Host: v.Host})
					}
				}
			}
		}
	}
	if len(vms) > 0 {
		names := make([]string, 0, len(vms))
		for _, v := range vms {
			names = append(names, v.VM)
		}
		sel := `{vm=~` + metricRE(names) + `}`
		key := func(l map[string]string) string { return l["vc"] + "/" + l["vm"] }
		mb, io := map[string]float64{}, map[string]float64{}
		for _, m := range []string{"sanset_vm_read_kbps", "sanset_vm_write_kbps"} {
			vals, _ := s.instant(ctx, "max by (vc, vm) (last_over_time("+m+sel+"[15m]))", key)
			for k, v := range vals {
				mb[k] += v / 1024
			}
		}
		for _, m := range []string{"sanset_vm_read_iops", "sanset_vm_write_iops"} {
			vals, _ := s.instant(ctx, "max by (vc, vm) (last_over_time("+m+sel+"[15m]))", key)
			for k, v := range vals {
				io[k] += v
			}
		}
		for i := range vms {
			k := vms[i].VC + "/" + vms[i].VM
			vms[i].MBps, vms[i].IOPS = round2(mb[k]), round2(io[k])
		}
		s.vmPortShare(ctx, out.Hosts, vms)
		on := func(v LoadVM) (float64, float64) {
			if v.PortMBps != nil {
				return *v.PortMBps, val(v.PortIOPS)
			}
			return v.MBps, v.IOPS
		}
		slices.SortStableFunc(vms, func(a, b LoadVM) int {
			am, ai := on(a)
			bm, bi := on(b)
			return cmp.Or(cmp.Compare(bm, am), cmp.Compare(bi, ai))
		})
		out.VMs = vms[:min(len(vms), portLoadVMs)]
	}
	var hm, hi float64
	var nm, ni int
	for _, h := range out.Hosts {
		if h.MBps != nil {
			hm, nm = hm+*h.MBps, nm+1
		}
		if h.IOPS != nil {
			hi, ni = hi+*h.IOPS, ni+1
		}
	}
	if nm > 0 {
		out.HostsMBps = fp(round2(hm))
	}
	if ni > 0 {
		out.HostsIOPS = fp(round2(hi))
	}
	if len(out.Hosts) > portLoadHosts {
		out.Hosts = out.Hosts[:portLoadHosts]
	}
	s.portLoadChanges(ctx, out, sw, port)
	if out.FI != "" {
		out.Notes = append(out.Notes, "Behind a UCS fabric interconnect: every host below shares this link. Its own HBA numbers show who sends or reads the most.")
	}
	return out, nil
}

// portLoadWindow: how far back "What changed" looks.
const portLoadWindow = 6 * time.Hour

// portLoadChanges fills Changes and Timeline: the port's own lines and the
// busiest VMs' MB/s over the last hours, and when each rose.
func (s *Server) portLoadChanges(ctx context.Context, out *PortLoad, sw, port string) {
	h, err := s.loadPortHistory(ctx, sw, port, portLoadWindow, portHistEnd(evalAt(ctx), portHistStep(portLoadWindow)))
	if err != nil || h == nil {
		return
	}
	tl := &LoadTimeline{Start: h.Start, End: h.End, Step: h.Step, Busy: h.Util, TxWait: h.TxWait}
	if since, normal, now, ok := riseOf(h.Util, 15); ok {
		out.Changes = append(out.Changes, LoadChange{What: "Port busy %", Kind: "busy", Now: now, Normal: normal, Since: since})
	}
	if since, normal, now, ok := riseOf(h.TxWait, 1); ok {
		out.Changes = append(out.Changes, LoadChange{What: "TxWait %", Kind: "txwait", Now: now, Normal: normal, Since: since})
	}
	// The busiest VMs' MB/s over the same window.
	top := out.VMs[:min(len(out.VMs), 5)]
	if len(top) > 0 {
		names := make([]string, 0, len(top))
		for _, v := range top {
			names = append(names, v.VM)
		}
		sel := `{vm=~` + metricRE(names) + `}`
		step := time.Duration(h.Step) * time.Second
		start, end := time.Unix(h.Start, 0), time.Unix(h.End, 0)
		sum := map[string]map[float64]float64{}
		for _, m := range []string{"sanset_vm_read_kbps", "sanset_vm_write_kbps"} {
			ser, err := s.Metrics.QueryRange(ctx, "max by (vc, vm) (avg_over_time("+m+sel+fmt.Sprintf("[%ds]))", h.Step), start, end, step)
			if err != nil {
				continue
			}
			for _, x := range ser {
				k := x.Labels["vc"] + "/" + x.Labels["vm"]
				if sum[k] == nil {
					sum[k] = map[float64]float64{}
				}
				for _, p := range x.Points {
					sum[k][p[0]] += p[1] / 1024
				}
			}
		}
		var best float64
		for _, v := range top {
			byT := sum[v.VC+"/"+v.VM]
			if len(byT) == 0 {
				continue
			}
			pts := make([][2]float64, 0, len(byT))
			for t, x := range byT {
				pts = append(pts, [2]float64{t, round2(x)})
			}
			slices.SortFunc(pts, func(a, b [2]float64) int { return cmp.Compare(a[0], b[0]) })
			since, normal, now, ok := riseOf(pts, 20)
			if !ok {
				continue
			}
			out.Changes = append(out.Changes, LoadChange{What: "MB/s", Kind: "vm", VC: v.VC, VM: v.VM, Host: v.Host, Now: now, Normal: normal, Since: since})
			if now-normal > best {
				best, tl.VM, tl.VMMBps, tl.Since = now-normal, v.VM, pts, since
			}
		}
	}
	// Usual at this hour: the same hours on earlier days.
	step := time.Duration(h.Step) * time.Second
	start, end := time.Unix(h.Start, 0), time.Unix(h.End, 0)
	win := fmt.Sprintf("[%ds]", h.Step)
	psel := `{instance=` + pql(sw) + `,port=` + pql(port) + `}`
	var tw *UsualBand
	fns := []func(){
		func() {
			tl.BusyUsual = s.usualAt(ctx, []string{"max(avg_over_time(sanset_mds_port_utilization_ratio" + psel + win + usualOff + "))"}, true, 100, start, end, step)
		},
		func() {
			tw = s.usualAt(ctx, []string{"max(increase(sanset_mds_port_txwait_total" + psel + win + usualOff + "))"}, true, 2.5e-6/step.Seconds()*100, start, end, step)
		},
	}
	vmBands := map[string]*UsualBand{}
	for _, c := range out.Changes {
		if c.Kind != "vm" {
			continue
		}
		vsel := `{vc=` + pql(c.VC) + `,vm=` + pql(c.VM) + `}`
		k := c.VC + "/" + c.VM
		vmBands[k] = nil
		fns = append(fns, func() {
			b := s.usualAt(ctx, []string{"max(avg_over_time(sanset_vm_read_kbps" + vsel + win + usualOff + "))", "max(avg_over_time(sanset_vm_write_kbps" + vsel + win + usualOff + "))"}, false, 1.0/1024, start, end, step)
			bandMu.Lock()
			vmBands[k] = b
			bandMu.Unlock()
		})
	}
	parallel(fns...)
	for i := range out.Changes {
		c := &out.Changes[i]
		switch c.Kind {
		case "busy":
			judgeUsual(c, tl.BusyUsual, 15)
		case "txwait":
			judgeUsual(c, tw, 1)
		case "vm":
			judgeUsual(c, vmBands[c.VC+"/"+c.VM], 20)
			if c.VM == tl.VM {
				tl.VMUsual = vmBands[c.VC+"/"+c.VM]
			}
		}
	}
	if tl.Since == 0 {
		for _, c := range out.Changes {
			if tl.Since == 0 || c.Since < tl.Since {
				tl.Since = c.Since
			}
		}
	}
	out.Timeline = tl
}

// bandMu guards the bands filled in parallel.
var bandMu sync.Mutex

// riseOf finds the last rise in pts: the run of points at the end that sit
// above the normal before them (1.5x and at least floor more). since is the
// run's first point, normal the median before it, now the last value. ok is
// false when the end is not high or it was high the whole window.
func riseOf(pts [][2]float64, floor float64) (since int64, normal, now float64, ok bool) {
	if len(pts) < 6 {
		return 0, 0, 0, false
	}
	vals := make([]float64, 0, len(pts)/2)
	for _, p := range pts[:len(pts)/2] {
		vals = append(vals, p[1])
	}
	base := median(vals)
	high := func(v float64) bool { return v > base*1.5 && v >= base+floor }
	now = pts[len(pts)-1][1]
	if !high(now) {
		return 0, 0, 0, false
	}
	i := len(pts) - 1
	for i > 0 && high(pts[i-1][1]) {
		i--
	}
	if i == 0 {
		return 0, 0, 0, false
	}
	before := make([]float64, 0, i)
	for _, p := range pts[:i] {
		before = append(before, p[1])
	}
	return int64(pts[i][0]), round2(median(before)), now, true
}

// vmPortShare fills each VM's share on the link (UX audit F130): its MB/s
// and IOPS times its host's HBA on the link over all the host's HBAs, then
// scaled so a host's VMs never add up to more than that HBA carries. The
// VM numbers from Aria are totals over every path of both fabrics.
func (s *Server) vmPortShare(ctx context.Context, hosts []LoadHost, vms []LoadVM) {
	type two struct{ mb, io float64 }
	onLink := map[string]*two{}
	var names []string
	for _, h := range hosts {
		k := h.VC + "/" + h.Host
		if h.MBps == nil && h.IOPS == nil {
			continue
		}
		if onLink[k] == nil {
			onLink[k] = &two{}
			names = append(names, h.Host)
		}
		onLink[k].mb += val0(h.MBps)
		onLink[k].io += val0(h.IOPS)
	}
	if len(onLink) == 0 {
		return
	}
	slices.Sort(names)
	sel := `{host=~` + metricRE(slices.Compact(names)) + `}`
	key := func(l map[string]string) string { return l["vc"] + "/" + l["host"] + "\x00" + l["hba"] }
	all := map[string]*two{}
	for _, m := range []struct {
		name string
		io   bool
		sc   float64
	}{{"sanset_esx_hba_read_kbps", false, 1.0 / 1024}, {"sanset_esx_hba_write_kbps", false, 1.0 / 1024}, {"sanset_esx_hba_read_iops", true, 1}, {"sanset_esx_hba_write_iops", true, 1}} {
		vals, _ := s.instant(ctx, "max by (vc, host, hba) (last_over_time("+m.name+sel+"[15m]))", key)
		for k, v := range vals {
			h, _, _ := strings.Cut(k, "\x00")
			if all[h] == nil {
				all[h] = &two{}
			}
			if m.io {
				all[h].io += v
			} else {
				all[h].mb += v * m.sc
			}
		}
	}
	share := func(on, of float64) float64 {
		if of <= 0 {
			return 0
		}
		return min(1, on/of)
	}
	sum := map[string]*two{}
	for i := range vms {
		k := vms[i].VC + "/" + vms[i].Host
		l, a := onLink[k], all[k]
		if l == nil || a == nil {
			continue
		}
		vms[i].PortMBps = fp(vms[i].MBps * share(l.mb, a.mb))
		vms[i].PortIOPS = fp(vms[i].IOPS * share(l.io, a.io))
		if sum[k] == nil {
			sum[k] = &two{}
		}
		sum[k].mb += *vms[i].PortMBps
		sum[k].io += *vms[i].PortIOPS
	}
	for i := range vms {
		k := vms[i].VC + "/" + vms[i].Host
		if vms[i].PortMBps == nil {
			continue
		}
		l, t := onLink[k], sum[k]
		if t.mb > l.mb && t.mb > 0 {
			*vms[i].PortMBps *= l.mb / t.mb
		}
		if t.io > l.io && t.io > 0 {
			*vms[i].PortIOPS *= l.io / t.io
		}
		*vms[i].PortMBps, *vms[i].PortIOPS = round2(*vms[i].PortMBps), round2(*vms[i].PortIOPS)
	}
}
