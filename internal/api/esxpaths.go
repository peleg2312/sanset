package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// ESXi host paths and HBA and per-LUN latency read from Aria (aria
// hosts.go): the host page's Paths card, the HBA hop of the VM path view,
// the esx_paths_inactive check and the slow-VM diagnosis.

// ESXPaths is GET /api/hosts/{vc}/{name}/aria-paths.
type ESXPaths struct {
	Read          bool     // Aria has anything for this host
	Paths, Active *float64 // nil when not read
	Policy        string
	HBAs          []ESXHBA
	LUNs          []ESXLUN // worst total (or device) latency first
	LUNNote       string   // why there is no per-LUN row
	// ALUA: the host's live paths by ALUA state, from the topology (zoning,
	// masking, LUN maps): Aria's "active" counts optimized and non-optimized
	// alike. nil when the topology has no FC paths for the host.
	ALUA *topology.HostALUA `json:",omitempty"`
	// Host page only (not the diagnosis): host CPU usage now (15 min) and its
	// 7-day median, %; each VM's CPU ready % now (15 min), by VM name; and
	// HBAImbalance, said when one HBA carries over 3x the other's MB/s.
	CPUUsage       *float64           `json:",omitempty"`
	CPUUsageNormal *float64           `json:",omitempty"`
	VMReady        map[string]float64 `json:",omitempty"`
	HBAImbalance   string             `json:",omitempty"`
}

// ESXHBA is one FC HBA's numbers (last 15 minutes).
type ESXHBA struct {
	HBA, WWPN, Fabric                             string
	ReadMs, WriteMs, ReadIOPS, WriteIOPS, QueueMs *float64
	// ReadMBps, WriteMBps: MB/s through the HBA (Aria storageAdapter read/write KBps / 1024).
	ReadMBps, WriteMBps *float64 `json:",omitempty"`
}

// ESXLUN is one LUN on the host: DAVG (device), KAVG (kernel), QAVG and total.
type ESXLUN struct {
	NAA                                  string
	DeviceMs, KernelMs, QueueMs, TotalMs *float64
}

func esxSel(vc, host string) string { return fmt.Sprintf("{vc=%s,host=%s}", pql(vc), pql(host)) }

func (s *Server) esxPaths(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	ctx := r.Context()
	vc, name := r.PathValue("vc"), r.PathValue("name")
	fabric := map[string]string{}
	var vms []string
	if d, err := t.Host(ctx, vc, name); err == nil && d != nil {
		for _, v := range d.VMList {
			vms = append(vms, v.Name)
		}
		vc, name = d.VC, d.Name
		for _, h := range d.Fabric {
			f := h.Fabric
			if f == "" {
				f = h.FISide
			}
			fabric[strings.ToLower(h.WWPN)] = f
		}
	}
	var alua *topology.HostALUA
	if a, err := t.HostALUA(ctx, vc, name); err == nil && a.Total > 0 {
		alua = a
	}
	if s.Metrics == nil {
		return &ESXPaths{ALUA: alua}, nil
	}
	out := *s.loadESXPaths(ctx, vc, name, fabric) // a copy: the loaded answer may be cached
	out.ALUA = alua
	s.hostCPU(ctx, vc, name, vms, &out)
	if busy, quiet, bmb, qmb, off, ok := hbaSplit(out.HBAs); ok && off {
		out.HBAImbalance = fmt.Sprintf("%s carries %.0f MB/s, %s %.0f MB/s: I/O is not spread over both fabrics", busy.HBA, bmb, quiet.HBA, qmb)
	}
	return &out, nil
}

// hostCPU reads the host's CPU usage (now and its 7-day median) and its VMs'
// CPU ready: a VM limited by its own CPU limit has high ready while the host
// is not busy; host contention raises ready on many VMs with the host busy.
func (s *Server) hostCPU(ctx context.Context, vc, host string, vms []string, out *ESXPaths) {
	sel := esxSel(vc, host)
	one := func(q string) *float64 {
		m, _ := s.instant(ctx, q, func(map[string]string) string { return "" })
		if v, ok := m[""]; ok {
			return &v
		}
		return nil
	}
	fns := []func(){
		func() { out.CPUUsage = one("max(avg_over_time(sanset_esx_cpu_usage_pct" + sel + "[15m]))") },
		func() {
			out.CPUUsageNormal = one("max(quantile_over_time(0.5, sanset_esx_cpu_usage_pct" + sel + "[7d]))")
		},
	}
	if len(vms) > 0 && len(vms) <= 500 {
		fns = append(fns, func() {
			m, _ := s.instant(ctx, "max by (vm) (avg_over_time(sanset_vm_cpu_ready_pct{vc="+pql(vc)+",vm=~"+metricRE(vms)+"}[15m]))", func(l map[string]string) string { return l["vm"] })
			if len(m) > 0 {
				out.VMReady = m
			}
		})
	}
	parallel(fns...)
}

func (s *Server) loadESXPaths(ctx context.Context, vc, host string, fabric map[string]string) *ESXPaths {
	out := &ESXPaths{HBAs: []ESXHBA{}, LUNs: []ESXLUN{}}
	sel := esxSel(vc, host)
	one := func(metric, window string) *float64 {
		m, _ := s.instant(ctx, "max(last_over_time("+metric+sel+"["+window+"]))", func(map[string]string) string { return "" })
		if v, ok := m[""]; ok {
			out.Read = true
			return &v
		}
		return nil
	}
	out.Paths, out.Active = one("sanset_esx_paths", "2h"), one("sanset_esx_paths_active", "2h")
	if pol, _ := s.instant(ctx, "last_over_time(sanset_esx_multipath_policy"+sel+"[2h])", func(l map[string]string) string { return l["policy"] }); len(pol) > 0 {
		var ps []string
		for p := range pol {
			ps = append(ps, p)
		}
		slices.Sort(ps)
		out.Policy = strings.Join(ps, ", ")
	}
	hbas := map[string]*ESXHBA{}
	for _, m := range []struct {
		name string
		set  func(h *ESXHBA, v *float64)
	}{
		{"sanset_esx_hba_read_latency_ms", func(h *ESXHBA, v *float64) { h.ReadMs = v }},
		{"sanset_esx_hba_write_latency_ms", func(h *ESXHBA, v *float64) { h.WriteMs = v }},
		{"sanset_esx_hba_read_iops", func(h *ESXHBA, v *float64) { h.ReadIOPS = v }},
		{"sanset_esx_hba_write_iops", func(h *ESXHBA, v *float64) { h.WriteIOPS = v }},
		{"sanset_esx_hba_queue_ms", func(h *ESXHBA, v *float64) { h.QueueMs = v }},
		{"sanset_esx_hba_read_kbps", func(h *ESXHBA, v *float64) { x := *v / 1024; h.ReadMBps = &x }},
		{"sanset_esx_hba_write_kbps", func(h *ESXHBA, v *float64) { x := *v / 1024; h.WriteMBps = &x }},
	} {
		vals, _ := s.instant(ctx, "max by (hba, wwpn) (last_over_time("+m.name+sel+"[15m]))", func(l map[string]string) string { return l["hba"] + "\x00" + l["wwpn"] })
		for k, v := range vals {
			hba, wwpn, _ := strings.Cut(k, "\x00")
			h := hbas[hba]
			if h == nil {
				h = &ESXHBA{HBA: hba, WWPN: wwpn, Fabric: fabric[strings.ToLower(wwpn)]}
				hbas[hba] = h
			}
			v := v
			m.set(h, &v)
			out.Read = true
		}
	}
	for _, h := range hbas {
		out.HBAs = append(out.HBAs, *h)
	}
	slices.SortFunc(out.HBAs, func(a, b ESXHBA) int { return cmp.Compare(hbaNum(a.HBA), hbaNum(b.HBA)) })
	luns := map[string]*ESXLUN{}
	for _, m := range []struct {
		name string
		set  func(l *ESXLUN, v *float64)
	}{
		{"sanset_esx_lun_device_latency_ms", func(l *ESXLUN, v *float64) { l.DeviceMs = v }},
		{"sanset_esx_lun_kernel_latency_ms", func(l *ESXLUN, v *float64) { l.KernelMs = v }},
		{"sanset_esx_lun_queue_latency_ms", func(l *ESXLUN, v *float64) { l.QueueMs = v }},
		{"sanset_esx_lun_total_latency_ms", func(l *ESXLUN, v *float64) { l.TotalMs = v }},
	} {
		vals, _ := s.instant(ctx, "max by (naa) (last_over_time("+m.name+sel+"[15m]))", func(l map[string]string) string { return l["naa"] })
		for naa, v := range vals {
			l := luns[naa]
			if l == nil {
				l = &ESXLUN{NAA: naa}
				luns[naa] = l
			}
			v := v
			m.set(l, &v)
		}
	}
	for _, l := range luns {
		out.LUNs = append(out.LUNs, *l)
	}
	worst := func(l ESXLUN) float64 {
		return max(val0(l.TotalMs), val0(l.DeviceMs)+val0(l.KernelMs))
	}
	slices.SortFunc(out.LUNs, func(a, b ESXLUN) int { return cmp.Or(cmp.Compare(worst(b), worst(a)), cmp.Compare(a.NAA, b.NAA)) })
	if len(out.LUNs) == 0 && out.Read {
		out.LUNNote = "Aria has no per-LUN latency (disk instance metrics) for this host: they are off by default in Aria policies"
	}
	return out
}

func val0(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

// hbaNum orders vmhba2 before vmhba10.
func hbaNum(h string) int {
	n := 0
	for _, c := range strings.TrimPrefix(h, "vmhba") {
		if c < '0' || c > '9' {
			return 1 << 20
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// ---------------------------------------------------------------- check

const esxPathsCheckID = "esx_paths_inactive"

// esxPathsCheck: a host with fewer active paths than paths (Aria).
var esxPathsCheck = topology.Check{
	ID: esxPathsCheckID, Area: "hosts", Severity: "warn",
	Title: "ESXi host with paths not active (Aria)",
	Why: "Aria reports fewer active storage paths than paths on the host: the others are dead or standby. " +
		"A dead path is one fewer route for its LUNs; the next fault on the other fabric can stop them.",
	Fix: "Open the host page: the HBA and switch rows show which HBA or port lost its paths. " +
		"On the host, esxcli storage core path list | grep -i dead; rescan once the cause is fixed.",
}

type esxInactive struct {
	VC, Host      string
	Paths, Active float64
}

func (s *Server) esxInactiveCached(ctx context.Context) []esxInactive {
	v, err := s.esxCache.get("inactive", func() ([]esxInactive, error) {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		key := func(l map[string]string) string { return l["vc"] + "/" + l["host"] }
		total, err := s.instant(c, "max by (vc, host) (last_over_time(sanset_esx_paths[2h]))", key)
		if err != nil {
			return nil, err
		}
		active, err := s.instant(c, "max by (vc, host) (last_over_time(sanset_esx_paths_active[2h]))", key)
		if err != nil {
			return nil, err
		}
		return inactiveHosts(total, active), nil
	})
	if err != nil {
		return nil
	}
	_ = ctx
	return v
}

// inactiveHosts: hosts whose active paths are fewer than their paths. Pure, for tests.
func inactiveHosts(total, active map[string]float64) []esxInactive {
	var out []esxInactive
	for k, p := range total {
		a, ok := active[k]
		if !ok || a >= p {
			continue
		}
		vc, host, _ := strings.Cut(k, "/")
		out = append(out, esxInactive{VC: vc, Host: host, Paths: p, Active: a})
	}
	slices.SortFunc(out, func(a, b esxInactive) int {
		return cmp.Or(cmp.Compare(b.Paths-b.Active, a.Paths-a.Active), cmp.Compare(a.VC+a.Host, b.VC+b.Host))
	})
	return out
}

func esxFinding(x esxInactive) topology.Finding {
	n := int(x.Paths - x.Active)
	return topology.Finding{Check: esxPathsCheckID, Object: x.VC + "/" + x.Host,
		Detail: fmt.Sprintf("%d of %d paths not active (dead or standby) — Aria", n, int(x.Paths)),
		Refs:   []string{"host:" + x.VC + "/" + x.Host}}
}

// withESXPathsCheck adds the Aria paths row to the checks answer (a copy).
func (s *Server) withESXPathsCheck(ctx context.Context, in *checksResp, now time.Time) *checksResp {
	if s.Metrics == nil {
		return in
	}
	out := *in
	out.Checks = slices.Clone(in.Checks)
	row := checkRow{CheckResult: topology.CheckResult{Check: esxPathsCheck, Ran: true}}
	rules := s.checkIgnores()
	x, _ := s.triageNow()
	for _, h := range s.esxInactiveCached(ctx) {
		f := esxFinding(h)
		row.Findings++
		switch st := x.state(findingKey(f.Check, f.Object), findingObjects(f), now); {
		case ignoredBy(rules, f) != nil:
			row.Ignored++
		case st.Muted():
			row.Muted++
		default:
			row.Open++
			if st.Acked() {
				row.Acked++
			}
		}
	}
	out.Checks = append(out.Checks, row)
	out.Open += row.Open
	out.Ignored += row.Ignored
	out.Muted += row.Muted
	out.Acked += row.Acked
	if row.Open > 0 {
		out.Failing++
	} else {
		out.Passing++
	}
	return &out
}

func (s *Server) esxPathsFindings(r *http.Request) (any, error) {
	var all []topology.Finding
	for _, h := range s.esxInactiveCached(r.Context()) {
		all = append(all, esxFinding(h))
	}
	rows := s.filterFindings(r, all)
	p := page(r)
	total := len(rows)
	lo := min(p.Offset, total)
	hi := min(lo+p.Limit, total)
	return list(rows[lo:hi], total), nil
}
