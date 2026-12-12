package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// DeviceHealth is the metric side of the device page: its storage groups, the VMs writing to it,
// the switch ports on its paths, and the path rows (host HBA, zone, array port) behind it.
// Per-device latency is not pulled in bulk (storage group level by design), so the array layer
// is the device's storage group.
type DeviceHealth struct {
	SlowMs, SlowRatio float64
	Groups            []GroupHealth
	// Volumes: the NetApp LUN (Harvest) or PowerFlex volume behind the
	// device, with its latency and IOPS. Empty for PowerMax (Groups).
	Volumes    []VolumeHealth `json:",omitempty"`
	IOPSNormal *float64       // its groups' 4-week median IOPS, summed
	VMs        []VMLoad       // busiest first, at most 15
	VMsTotal   int
	// VMsLoad: what the datastore's (or RDM's) VMs do together, read and write, from Aria
	// (the first 200 VMs); nil when none has numbers. The array's own LUN total sits next to it.
	VMsLoad *VMsLoad `json:",omitempty"`
	Ports   []PortHealth
	Paths   []DevicePath
	// ALUA: how many of the legs in Paths are optimized, non-optimized or not known
	// (NetApp only; nil for other arrays).
	ALUA *topology.PathCount `json:",omitempty"`
	// TargetPorts and PortNotes: per array target port latency, busy % and MB/s (portperf.go).
	TargetPorts []TargetPortHealth
	PortNotes   []string
	PathsFrom   int // VMs whose paths were read (at most 64)
	// HostsTotal: every host that sees the device (the LUN list's Hosts);
	// HostsFrom: those whose paths are in Paths (VM hosts first, at most 64).
	HostsTotal, HostsFrom int
	Errors                []string
}

// VMLoad is one VM on the device with its write latency and IOPS now and normal.
type VMLoad struct {
	VC, Name, Host string
	Write          Measure
	IOPS           Measure // write IOPS (Aria), now and normal
	// Read IOPS and throughput now (Aria sanset_vm_*_iops, *_kbps); nil when not reported.
	ReadIOPS          *float64 `json:",omitempty"`
	ReadBps, WriteBps *float64 `json:",omitempty"` // bytes per second
}

// VMsLoad is the sum over the device's VMs of each number the VMs report.
type VMsLoad struct {
	VMs                 int // VMs asked (at most 200)
	ReadIOPS, WriteIOPS *float64
	ReadBps, WriteBps   *float64
}

// DevicePath is one host HBA to array port leg that reaches the device.
type DevicePath struct {
	Host, WWPN, Fabric, Switch, Port, Zone, Target, TargetSwitch, TargetPort string
	LoggedIn, Zoned, Sees                                                    bool
	// NotInPortGroup: zoned, but to no array port of the device's port group (no path).
	NotInPortGroup bool `json:",omitempty"`
	// LoginUnknown: the HBA is logged in on no switch SANset read, but a switch is
	// unread or not answering: not known, not logged out. ZonesUnknown: no zoneset
	// of the HBA's fabric was read, so "no zone" is not known either.
	LoginUnknown bool `json:",omitempty"`
	ZonesUnknown bool `json:",omitempty"`
	// NoVMs: a host that sees the device but runs no VM on it.
	NoVMs bool `json:",omitempty"`
	// ALUA: NetApp path state of this leg's LIF for the LUN (optimized, non-optimized, not known).
	ALUA string `json:",omitempty"`
}

const devicePathVMs = 64

// devicePathHosts caps the hosts whose paths one device page reads.
const devicePathHosts = 64

// deviceRow is the one path row volumeHealth needs for a NetApp or PowerFlex
// device (Platform "" for others).
func deviceRow(d *topology.LUNDetail) topology.PathRow {
	r := topology.PathRow{NAA: d.NAA}
	switch {
	case d.PowerMax != nil:
	case topology.NetAppSerial(d.NAA) != "" || d.NetApp != nil && d.NetApp.NVMe:
		r.Platform, r.NetAppSerial, r.NetApp = "netapp", topology.NetAppSerial(d.NAA), d.NetApp
	case d.PowerFlex != nil:
		r.Platform, r.PFSystem, r.PFPool, r.PFVolume = "powerflex", d.PowerFlex.System, d.PowerFlex.Pool, d.PowerFlex.Name
	}
	return r
}

func (s *Server) deviceHealth(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	t := ref.Snap
	naa := r.PathValue("naa")
	sha := ref.SHA
	h, err := s.devCache.get(sha+"|"+naa, held(s.Snaps, t, func() (*DeviceHealth, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return s.loadDevice(ctx, t, naa)
	}))
	if errors.Is(err, sql.ErrNoRows) {
		// An old link to a device that is gone: not a metrics store fault.
		writeErr(w, http.StatusNotFound, errors.New("not found"))
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, h)
}

func (s *Server) loadDevice(ctx context.Context, t *topology.Snapshot, naa string) (*DeviceHealth, error) {
	d, err := t.LUN(ctx, naa)
	if err != nil {
		return nil, err
	}
	h := &DeviceHealth{SlowMs: lim().SlowMs, SlowRatio: lim().SlowRatio, VMsTotal: len(d.VMRefs)}
	var mu sync.Mutex // volumeHealth calls try from several goroutines
	try := func(q string, key func(map[string]string) string) map[string]float64 {
		v, err := s.instant(ctx, q, key)
		if err != nil {
			mu.Lock()
			h.Errors = append(h.Errors, err.Error())
			mu.Unlock()
		}
		return v
	}
	// NetApp LUN (Harvest) or PowerFlex volume: the array layer's numbers.
	if dev := deviceRow(d); dev.Platform != "" {
		h.Volumes = s.volumeHealth(ctx, []topology.PathRow{dev}, s.storedNow(), try)
		for i := range h.Volumes {
			v := &h.Volumes[i]
			switch {
			case v.Platform == "powerflex":
				sel := fmt.Sprintf("{system=%q,volume=%q}", v.System, v.Name)
				v.IOMix = pfMix.load(try, "system, volume", sel, func(map[string]string) string { return "" })("")
			case v.Platform == "netapp" && v.Name != "":
				_, vol, _ := strings.Cut(v.Pool, "/")
				sel := fmt.Sprintf("{cluster=%q,volume=%q,lun=%q}", v.System, vol, v.Name) // no svm: the label may be vserver, and iomix puts __name__ in this one filter set
				v.IOMix = naMix.load(try, "cluster, svm, volume, lun", sel, func(map[string]string) string { return "" })("")
				s.naLunWhy(v, vol, try)
			}
		}
	}

	// A NetApp LUN Harvest reports without a serial (topology.KindNoNAA):
	// its numbers by cluster, SVM, volume and LUN name.
	if n := d.NetApp; n != nil && topology.NetAppSerial(d.NAA) == "" && !n.NVMe { // an NVMe namespace has its row from volumeHealth (estate.go)
		f := lunFamilies[0] // netapp
		k := topology.LUNStatKey{NAA: naa, Platform: "netapp", Cluster: n.Cluster, SVM: n.SVM, Volume: n.Volume, LUN: n.LUN}
		got, err := s.loadFamilyStats(ctx, f, []topology.LUNStatKey{k})
		if err != nil {
			mu.Lock()
			h.Errors = append(h.Errors, err.Error())
			mu.Unlock()
		}
		if st, ok := got[f.statKey(k)]; ok {
			h.Volumes = append(h.Volumes, VolumeHealth{NAA: naa, Platform: "netapp", System: n.Cluster, Pool: n.SVM + "/" + n.Volume, Name: n.LUN, Node: n.Node,
				Measure: Measure{st.Write, st.WriteNormal}, Read: st.Read, IOPS: st.IOPS})
		}
	}

	// PowerMax device with numbers of its own (the per-device pull): shown as
	// the device layer, below its storage groups.
	if pm := d.PowerMax; pm != nil && pm.Device != "" {
		if v, ok := s.pmDeviceHealth(ctx, pm.Array, pm.Device, try); ok {
			v.NAA = naa
			h.Volumes = append(h.Volumes, v)
		}
	}

	// Paths: read from the first VMs that use it; legs are deduplicated per host HBA and array port.
	var devRows []topology.PathRow // rows whose targets' ports get their own numbers (portperf.go)
	legs := map[string]bool{}
	ports := map[[2]string]bool{}
	hostOf := map[string]string{}
	vmHosts := map[string]bool{}
	for _, ref := range d.VMRefs {
		vc, name, _ := strings.Cut(ref, "/")
		if h.PathsFrom >= devicePathVMs {
			break
		}
		paths, err := t.VMPath(ctx, vc, name)
		if err != nil {
			return nil, err
		}
		for _, p := range paths {
			if p.NAA != naa {
				continue
			}
			vmHosts[p.Host] = true
			// The VM's host, PowerFlex too: its paths are over IP (no WWPN) but still name the host.
			if hostOf[ref] == "" {
				hostOf[ref] = p.Host
			}
			if p.WWPN == "" { // PowerFlex over IP, no FC path
				continue
			}
			devRows = append(devRows, p)
			if p.Switch != "" {
				ports[[2]string{p.Switch, p.SwitchPort}] = true
			}
			if len(p.Targets) == 0 {
				k := p.Host + "|" + p.WWPN
				if !legs[k] {
					legs[k] = true
					h.Paths = append(h.Paths, DevicePath{Host: p.Host, WWPN: p.WWPN, Fabric: p.Fabric, Switch: p.Switch, Port: p.SwitchPort, LoggedIn: p.Switch != "", LoginUnknown: p.LoginUnknown != "", ZonesUnknown: p.Switch != "" && !p.ZonesRead && len(p.Unmasked) == 0, Sees: p.HostSeesLUN, NotInPortGroup: len(p.Unmasked) > 0})
				}
				continue
			}
			for _, tg := range p.Targets {
				if tg.Switch != "" {
					ports[[2]string{tg.Switch, tg.SwitchPort}] = true
				}
				k := p.Host + "|" + p.WWPN + "|" + tg.WWPN
				if legs[k] {
					continue
				}
				legs[k] = true
				h.Paths = append(h.Paths, DevicePath{Host: p.Host, WWPN: p.WWPN, Fabric: p.Fabric, Switch: p.Switch, Port: p.SwitchPort, Zone: tg.Zone,
					Target: tg.WWPN, TargetSwitch: tg.Switch, TargetPort: tg.SwitchPort, LoggedIn: p.Switch != "" && !strings.EqualFold(tg.LIFState, "down"), // a down LIF is logged out
					Zoned: true, Sees: p.HostSeesLUN, ALUA: tg.ALUA})
			}
		}
		h.PathsFrom++
	}
	h.HostsTotal, h.HostsFrom = d.Hosts, len(vmHosts)
	// Hosts that see the device but run no VM on it: masking is about them too.
	if room := devicePathHosts - len(vmHosts); room > 0 && d.Hosts > len(vmHosts) {
		rows, n, err := t.HostLUNPaths(ctx, naa, vmHosts, room)
		if err != nil {
			return nil, err
		}
		h.HostsFrom += n
		for _, p := range rows {
			if p.WWPN == "" {
				continue
			}
			devRows = append(devRows, p)
			if p.Switch != "" {
				ports[[2]string{p.Switch, p.SwitchPort}] = true
			}
			if len(p.Targets) == 0 {
				k := p.Host + "|" + p.WWPN
				if !legs[k] {
					legs[k] = true
					h.Paths = append(h.Paths, DevicePath{Host: p.Host, WWPN: p.WWPN, Fabric: p.Fabric, Switch: p.Switch, Port: p.SwitchPort, LoggedIn: p.Switch != "", LoginUnknown: p.LoginUnknown != "", ZonesUnknown: p.Switch != "" && !p.ZonesRead && len(p.Unmasked) == 0, Sees: true, NotInPortGroup: len(p.Unmasked) > 0, NoVMs: true})
				}
				continue
			}
			for _, tg := range p.Targets {
				if tg.Switch != "" {
					ports[[2]string{tg.Switch, tg.SwitchPort}] = true
				}
				k := p.Host + "|" + p.WWPN + "|" + tg.WWPN
				if legs[k] {
					continue
				}
				legs[k] = true
				h.Paths = append(h.Paths, DevicePath{Host: p.Host, WWPN: p.WWPN, Fabric: p.Fabric, Switch: p.Switch, Port: p.SwitchPort, Zone: tg.Zone,
					Target: tg.WWPN, TargetSwitch: tg.Switch, TargetPort: tg.SwitchPort, LoggedIn: p.Switch != "" && !strings.EqualFold(tg.LIFState, "down"), // a down LIF is logged out
					Zoned: true, Sees: true, NoVMs: true, ALUA: tg.ALUA})
			}
		}
	}
	h.ALUA = aluaOf(h.Paths)
	if !s.present(t).MDS {
		// No switch read: every leg would say "not logged in", and the LUN
		// page "no host has a working route". Not known is not broken.
		h.Paths = nil
	}
	sort.Slice(h.Paths, func(i, j int) bool {
		a, b := h.Paths[i], h.Paths[j]
		if ok := a.LoggedIn && a.Zoned && a.Sees; ok != (b.LoggedIn && b.Zoned && b.Sees) {
			return !ok // problems first
		}
		return a.Host+a.Fabric+a.WWPN+a.Target < b.Host+b.Fabric+b.WWPN+b.Target
	})

	// Storage groups.
	if d.PowerMax != nil && len(d.PowerMax.StorageGroups) > 0 {
		sel := fmt.Sprintf("{array=%q,id=~%s}", d.PowerMax.Array, metricRE(d.PowerMax.StorageGroups))
		key := func(l map[string]string) string { return l["id"] }
		now := try("max by (id) (avg_over_time(sanset_powermax_storage_group_write_response_time"+sel+"[15m]))", key)
		norm := try(norm28("max by (id) (quantile_over_time(0.5, sanset_powermax_storage_group_write_response_time"+sel+"[28d]))"), key)
		iops := try("max by (id) (avg_over_time(sanset_powermax_storage_group_host_ios"+sel+"[15m]))", key)
		inorm := try(norm28("max by (id) (quantile_over_time(0.5, sanset_powermax_storage_group_host_ios"+sel+"[28d]))"), key)
		mix := pmaxMix.load(try, "id", sel, key)
		var sum float64
		for _, g := range d.PowerMax.StorageGroups {
			h.Groups = append(h.Groups, GroupHealth{Array: d.PowerMax.Array, Name: g, Measure: Measure{ptr(now, g), ptr(norm, g)}, IOPS: ptr(iops, g), IOMix: mix(g)})
			sum += inorm[g]
		}
		if len(inorm) > 0 {
			h.IOPSNormal = &sum
		}
	}

	// VMs writing to it (Aria). Shared datastores can hold hundreds; ask for up to 200.
	refs := d.VMRefs
	if len(refs) > 200 {
		refs = refs[:200]
	}
	if len(refs) > 0 {
		vi := s.vmNameIndex(t)
		sel := vi.sel(refs) // refs are vc/name, the VM key
		wNow := vi.pick(try("max by (vc, vm) (avg_over_time(sanset_vm_write_latency_ms"+sel+"[15m]))", vmKeyOf), refs)
		wNorm := vi.pick(try(norm28("max by (vc, vm) (quantile_over_time(0.5, sanset_vm_write_latency_ms"+sel+"[28d]))"), vmKeyOf), refs)
		iNow := vi.pick(try("max by (vc, vm) (avg_over_time(sanset_vm_write_iops"+sel+"[15m]))", vmKeyOf), refs)
		iNorm := vi.pick(try(norm28("max by (vc, vm) (quantile_over_time(0.5, sanset_vm_write_iops"+sel+"[28d]))"), vmKeyOf), refs)
		rIO := vi.pick(try("max by (vc, vm) (avg_over_time(sanset_vm_read_iops"+sel+"[15m]))", vmKeyOf), refs)
		rKB := vi.pick(try("max by (vc, vm) (avg_over_time(sanset_vm_read_kbps"+sel+"[15m]))", vmKeyOf), refs)
		wKB := vi.pick(try("max by (vc, vm) (avg_over_time(sanset_vm_write_kbps"+sel+"[15m]))", vmKeyOf), refs)
		tot := &VMsLoad{VMs: len(refs)}
		add := func(sum **float64, p *float64) {
			if p == nil {
				return
			}
			if *sum == nil {
				*sum = new(float64)
			}
			**sum += *p
		}
		for _, ref := range refs {
			vc, n := splitVMKey(ref)
			rb, wb := scaled(ptr(rKB, ref), vmKBpsBytes), scaled(ptr(wKB, ref), vmKBpsBytes) // Aria KBps (vSphere KB = 1024 bytes)
			h.VMs = append(h.VMs, VMLoad{VC: vc, Name: n, Host: hostOf[ref], Write: Measure{ptr(wNow, ref), ptr(wNorm, ref)}, IOPS: Measure{ptr(iNow, ref), ptr(iNorm, ref)},
				ReadIOPS: ptr(rIO, ref), ReadBps: rb, WriteBps: wb})
			add(&tot.ReadIOPS, ptr(rIO, ref))
			add(&tot.WriteIOPS, ptr(iNow, ref))
			add(&tot.ReadBps, rb)
			add(&tot.WriteBps, wb)
		}
		if tot.ReadIOPS != nil || tot.WriteIOPS != nil || tot.ReadBps != nil || tot.WriteBps != nil {
			h.VMsLoad = tot
		}
		val := func(p *float64) float64 {
			if p == nil {
				return -1
			}
			return *p
		}
		sort.SliceStable(h.VMs, func(i, j int) bool { return val(h.VMs[i].IOPS.Now) > val(h.VMs[j].IOPS.Now) })
		if len(h.VMs) > 15 {
			h.VMs = h.VMs[:15]
		}
	}

	// Switch ports on the paths.
	var util map[string]float64
	if len(ports) > 0 {
		var sws, pts []string
		for k := range ports {
			sws, pts = append(sws, k[0]), append(pts, k[1])
		}
		sel := fmt.Sprintf("{instance=~%s,port=~%s}", metricRE(uniq(sws)), metricRE(uniq(pts)))
		key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
		util = try("max by (instance, port) (avg_over_time(sanset_mds_port_utilization_ratio"+sel+"[15m]))", key)
		crc := try("max by (instance, port) ("+counterInc("sanset_mds_port_crc_errors_total", sel, "1h")+")", key)
		for k := range ports {
			id := k[0] + "/" + k[1]
			h.Ports = append(h.Ports, PortHealth{Switch: k[0], Port: k[1], Util: ptr(util, id), CRC: ptr(crc, id)})
		}
		sort.Slice(h.Ports, func(i, j int) bool { return h.Ports[i].Switch+h.Ports[i].Port < h.Ports[j].Switch+h.Ports[j].Port })
	}
	pp := portPerfOf(try, devRows, util, nil)
	h.TargetPorts, h.PortNotes = pp.Ports, pp.Notes
	h.Errors = uniq(h.Errors)
	return h, nil
}

// pmDeviceHealth is one PowerMax device's own write and read latency, IOPS and
// 4-week normal (sanset_powermax_device_*, unisphere.device_metrics). ok is
// false when the device has no numbers of its own.
func (s *Server) pmDeviceHealth(ctx context.Context, array, dev string, try func(string, func(map[string]string) string) map[string]float64) (VolumeHealth, bool) {
	sel := fmt.Sprintf("{array=%q,device=%q}", array, dev)
	k := func(map[string]string) string { return "d" }
	var w, wn, r, io map[string]float64
	all(
		func() { w = try("max(avg_over_time(sanset_powermax_device_write_response_time"+sel+"[15m]))", k) },
		func() { r = try("max(avg_over_time(sanset_powermax_device_read_response_time"+sel+"[15m]))", k) },
		func() { io = try("max(avg_over_time(sanset_powermax_device_io_rate"+sel+"[15m]))", k) },
		func() {
			wn = try(norm28("max(quantile_over_time(0.5, sanset_powermax_device_write_response_time"+sel+"[28d]))"), k)
		},
	)
	v := VolumeHealth{Platform: "powermax", System: array, Name: dev, Measure: Measure{ptr(w, "d"), ptr(wn, "d")}, Read: ptr(r, "d"), IOPS: ptr(io, "d")}
	return v, v.Now != nil || v.IOPS != nil
}

// aluaOf counts the legs that work (logged in, zoned, seen) by ALUA state;
// nil when no leg has one (not a NetApp device).
func aluaOf(legs []DevicePath) *topology.PathCount {
	c := topology.PathCount{Policy: topology.PolicyALUA}
	for _, l := range legs {
		if l.ALUA == "" || !l.LoggedIn || !l.Zoned || !l.Sees {
			continue
		}
		switch l.ALUA {
		case topology.ALUAOptimized:
			c.Optimized++
		case topology.ALUANonOptimized:
			c.NonOptimized++
		default:
			c.Unknown++
		}
	}
	if c.Optimized+c.NonOptimized+c.Unknown == 0 {
		return nil
	}
	return &c
}
