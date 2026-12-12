package vcenter

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/types"
)

// Per-path I/O, read on demand: ESXi's storagePath counters (read and
// write IOPS and latency per path) for one host, the last 5 minutes at 20
// seconds. ONE QueryPerf call on the HostSystem, for the paths of one
// device or, with no device, of the devices the host's VMs use most, at
// most LivePathCap paths. The 5-minute cycle never asks these counters
// unless vcenter.path_luns is set (off by default): a site has millions of
// paths.

// LivePathCap is the most paths one live read asks for.
const LivePathCap = 64

// LivePaths is one host's per-path numbers, read live.
type LivePaths struct {
	VC, Host, MOID string
	Source         string // the vcenter source that answered
	Paths          []LivePath
	// Capped: the host has more paths than LivePathCap for the asked
	// devices; the first devices' paths only (the most used first).
	Capped bool
	// NotFC: paths left out because they are not Fibre Channel (iSCSI,
	// NVMe/TCP) and the inventory keeps no runtime name for them.
	NotFC int
}

// LivePath is one ESXi path of a device with its last 5 minutes.
type LivePath struct {
	Name, NAA    string
	HBA, HBAWWPN string // vmhba2, its port WWN
	TargetWWPN   string // the array port
	T            *int   `json:",omitempty"` // ESXi's target number of that port on the HBA (vmhba2:C0:T1), nil unknown
	State        string // active, standby, dead, off
	Working      bool   // ESXi sends I/O down it now (Active (I/O))
	Policy, SATP string // the device's path selection and array type plugins
	Points       []LivePathPoint
	ReadIOPS     *float64 // averages over the window
	WriteIOPS    *float64
	ReadMs       *float64
	WriteMs      *float64
	PeakMs       *float64 // the worst 20-second sample, read or write
	Share        *float64 // this path's part of the device's I/O (0..1)
	HasSamples   bool
	instance     string
}

// LivePathPoint is one 20-second sample of a path. nil: vCenter had none.
type LivePathPoint struct {
	T                   time.Time
	ReadMs, WriteMs     *float64
	ReadIOPS, WriteIOPS *float64
}

// ErrNoHost: this vCenter's inventory has no such host.
var ErrNoHost = errors.New("no such ESXi host in this vCenter")

// FindHost looks a host up by moid or name (case does not matter; a
// short name matches its FQDN) in the last inventory; nil when none.
func (col *Collector) FindHost(host string) *Host {
	inv := col.Inventory()
	if inv == nil || host == "" {
		return nil
	}
	if h := inv.Hosts[host]; h != nil {
		return h
	}
	short, _, _ := strings.Cut(host, ".")
	var found *Host
	for _, h := range inv.Hosts {
		if strings.EqualFold(h.Name, host) {
			return h
		}
		hs, _, _ := strings.Cut(h.Name, ".")
		if found == nil && strings.EqualFold(hs, short) {
			found = h
		}
	}
	return found
}

// fcPathName is the runtime name ESXi gives an FC path and uses as the
// storagePath counter instance: fc.<hba wwnn>:<hba wwpn>-fc.<target
// wwnn>:<target wwpn>-<device>, hex without colons. "" when a part is
// not known (the path is not FC, or the HBA is not in the inventory).
func fcPathName(a HBA, p Path, naa string) string {
	hx := func(w string) string { return strings.ToLower(strings.ReplaceAll(w, ":", "")) }
	if a.PWWN == "" || a.NWWN == "" || p.TargetWWPN == "" || p.TargetWWNN == "" || naa == "" {
		return ""
	}
	return "fc." + hx(a.NWWN) + ":" + hx(a.PWWN) + "-fc." + hx(p.TargetWWNN) + ":" + hx(p.TargetWWPN) + "-" + naa
}

// instanceName is the counter instance of path p of device m: the name
// the inventory kept, else the FC runtime name built from the WWNs.
func instanceName(h *Host, m MPLun, p Path, naa string) string {
	if p.Name != "" {
		return p.Name
	}
	for _, a := range h.HBAs {
		if a.Key == p.Adapter {
			return fcPathName(a, p, naa)
		}
	}
	return ""
}

// LivePaths reads host's per-path numbers of the last 5 minutes: the
// paths of device naa, or (naa "") of the devices the host's VMs use most,
// at most LivePathCap paths. One QueryPerf call on the source's own
// session and call budget.
func (col *Collector) LivePaths(ctx context.Context, host, naa string, now time.Time) (*LivePaths, error) {
	h := col.FindHost(host)
	if h == nil {
		return nil, ErrNoHost
	}
	inv := col.Inventory()
	out := &LivePaths{VC: col.VC(), Host: h.Name, MOID: h.MOID, Source: col.c.src.Name}
	paths := pickPaths(h, naa, usedLUNs(inv)[h.MOID], out)
	if len(paths) == 0 || h.Conn != "" && h.Conn != "connected" {
		out.Paths = paths
		return out, nil // nothing to read: the page says why
	}
	ps, err := col.setup(ctx)
	if err != nil {
		return nil, err
	}
	var ids []types.PerfMetricId
	for _, p := range paths {
		ids = append(ids, metricIDs(ps, pathCounters, p.instance)...)
	}
	spec := querySpec{entity: types.ManagedObjectReference{Type: "HostSystem", Value: h.MOID}, ids: ids}
	var res map[string]entityData
	err = col.c.Call(ctx, func(ctx context.Context, cl *vim25.Client, _ int) error {
		var err error
		res, err = queryPerf(ctx, cl, []querySpec{spec}, now.Add(-LiveWindow), 16)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("live path read of %s: %w", h.Name, err)
	}
	fillPaths(paths, res[h.MOID], ps)
	out.Paths = paths
	return out, nil
}

// pickPaths lists the paths to read: those of naa, or of the host's
// devices in use order (used first, then the rest by name), up to the cap.
func pickPaths(h *Host, naa string, used []string, out *LivePaths) []LivePath {
	canon := map[string]string{}
	for _, l := range h.LUNs {
		canon[l.Key] = l.Canonical
	}
	hba := map[string]HBA{}
	for _, a := range h.HBAs {
		hba[a.Key] = a
	}
	byNAA := map[string]MPLun{}
	var all []string
	for _, m := range h.MP {
		n := canon[m.LUNKey]
		if !sanDevice(n) {
			continue
		}
		byNAA[strings.ToLower(n)] = m
		all = append(all, strings.ToLower(n))
	}
	var order []string
	if naa != "" {
		order = []string{strings.ToLower(naa)}
	} else {
		seen := map[string]bool{}
		for _, n := range used {
			n = strings.ToLower(n)
			if _, ok := byNAA[n]; ok && !seen[n] {
				seen[n] = true
				order = append(order, n)
			}
		}
		sort.Strings(all)
		for _, n := range all {
			if !seen[n] {
				seen[n] = true
				order = append(order, n)
			}
		}
	}
	var paths []LivePath
	for _, n := range order {
		m, ok := byNAA[n]
		if !ok {
			continue
		}
		if len(paths)+len(m.Paths) > LivePathCap && len(paths) > 0 {
			out.Capped = true
			break
		}
		for _, p := range m.Paths {
			inst := instanceName(h, m, p, canon[m.LUNKey])
			if inst == "" {
				out.NotFC++
				continue
			}
			a := hba[p.Adapter]
			lp := LivePath{Name: inst, NAA: canon[m.LUNKey], HBA: a.Device, HBAWWPN: a.PWWN, TargetWWPN: p.TargetWWPN,
				State: p.State, Working: p.Working, Policy: m.Policy, SATP: m.SATP, instance: inst}
			if p.Target >= 0 {
				t := int(p.Target)
				lp.T = &t
			}
			paths = append(paths, lp)
		}
	}
	return paths
}

// fillPaths turns the host's answer into per-path points and averages,
// and each path's share of its device's I/O.
func fillPaths(paths []LivePath, d entityData, ps *perfSetup) {
	id := func(n string) int32 { return ps.ids[n] }
	get := func(c, inst string) *series { return d[metricKey{id(c), inst}] }
	times := sortedTimes(d)
	devIO := map[string]float64{}
	for i := range paths {
		p := &paths[i]
		var rIO, wIO, rLat, wLat, rW, wW float64
		var nR, nW, n int
		peak := math.NaN()
		for _, t := range times {
			pt := LivePathPoint{T: t,
				ReadMs: num(get(cPathRL, p.instance).at(t)), WriteMs: num(get(cPathWL, p.instance).at(t)),
				ReadIOPS: num(get(cPathRI, p.instance).at(t)), WriteIOPS: num(get(cPathWI, p.instance).at(t))}
			if pt.ReadIOPS == nil && pt.WriteIOPS == nil && pt.ReadMs == nil && pt.WriteMs == nil {
				continue
			}
			n++
			p.Points = append(p.Points, pt)
			ri, wi := val(pt.ReadIOPS), val(pt.WriteIOPS)
			if pt.ReadIOPS != nil {
				rIO += ri
				nR++
			}
			if pt.WriteIOPS != nil {
				wIO += wi
				nW++
			}
			if pt.ReadMs != nil {
				w := math.Max(ri, 0.01) // an idle sample still says how slow the path is, with little weight
				rLat += *pt.ReadMs * w
				rW += w
				if math.IsNaN(peak) || *pt.ReadMs > peak {
					peak = *pt.ReadMs
				}
			}
			if pt.WriteMs != nil {
				w := math.Max(wi, 0.01)
				wLat += *pt.WriteMs * w
				wW += w
				if math.IsNaN(peak) || *pt.WriteMs > peak {
					peak = *pt.WriteMs
				}
			}
		}
		p.HasSamples = n > 0
		if nR > 0 {
			p.ReadIOPS = num(rIO / float64(nR))
		}
		if nW > 0 {
			p.WriteIOPS = num(wIO / float64(nW))
		}
		if rW > 0 {
			p.ReadMs = num(rLat / rW)
		}
		if wW > 0 {
			p.WriteMs = num(wLat / wW)
		}
		p.PeakMs = num(peak)
		devIO[strings.ToLower(p.NAA)] += val(p.ReadIOPS) + val(p.WriteIOPS)
	}
	for i := range paths {
		p := &paths[i]
		if t := devIO[strings.ToLower(p.NAA)]; t > 0 && p.HasSamples {
			p.Share = num((val(p.ReadIOPS) + val(p.WriteIOPS)) / t)
		}
	}
}

func val(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}
