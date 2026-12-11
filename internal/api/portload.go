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
	"maps"
	"net/http"
	"slices"
	"strings"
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
	VMs         []LoadVM     // the busiest VMs of those hosts, both fabrics together
	Notes       []string     `json:",omitempty"`
}

// PortMember is one member of the port's port-channel.
type PortMember struct {
	Port, State, Speed string
	Util, TxWait       *float64 `json:",omitempty"` // % now (15 min)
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
	MBps, IOPS   float64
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
	d, err := t.SwitchPage(ctx, sw)
	if err != nil {
		return nil, httpErr{http.StatusNotFound, errBadArg("a switch SANset knows")}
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
	byWWPN := map[string]*LoadHost{}
	for i := range out.Hosts {
		byWWPN[strings.ToLower(out.Hosts[i].WWPN)] = &out.Hosts[i]
	}
	out.HostsTotal = len(out.Hosts)
	if s.Metrics == nil {
		return out, nil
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
		for i := range out.Members {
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
		slices.SortStableFunc(vms, func(a, b LoadVM) int { return cmp.Or(cmp.Compare(b.MBps, a.MBps), cmp.Compare(b.IOPS, a.IOPS)) })
		out.VMs = vms[:min(len(vms), portLoadVMs)]
	}
	if len(out.Hosts) > portLoadHosts {
		out.Hosts = out.Hosts[:portLoadHosts]
	}
	if out.FI != "" {
		out.Notes = append(out.Notes, "Behind a UCS fabric interconnect: every host below shares this link. Its own HBA numbers show who sends or reads the most.")
	}
	return out, nil
}
