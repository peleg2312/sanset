package api

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// The ESXi host's multipathing for the VM's devices (docs/multipath.md):
// path policy, round robin IOPS limit, SATP, path states and queue depth,
// as the kuparashit esx export gives them. Nothing is read when the export
// has no records: the step is left out and "cannot see" says so.

// mpExpectSATP is the SATP each array wants.
var mpExpectSATP = map[string]string{"PowerMax": "VMW_SATP_SYMM", "NetApp": "VMW_SATP_ALUA"}

// mpNeedsRR: arrays whose LUNs should be on Round Robin (PowerFlex only
// when ESXi multipaths it, i.e. over FC or iSCSI rather than the SDC).
func mpNeedsRR(r topology.MPRow) bool {
	return r.Platform == "PowerMax" || r.Platform == "NetApp" || r.Platform == "PowerFlex" && r.Paths > 1
}

// mpItem builds one device's checks.
func mpItem(r topology.MPRow) DiagItem {
	short := strings.TrimPrefix(r.PSP, "VMW_PSP_")
	pol := Check{Label: "Path policy", Unit: "text", State: "nodata", Note: "not read"}
	if r.PSP != "" {
		pol.State, pol.Note = "ok", short
		if r.PSP == "VMW_PSP_RR" && r.RRIOPS >= 0 {
			pol.Note = fmt.Sprintf("RR, IOPS %d", r.RRIOPS)
		}
		switch {
		case mpNeedsRR(r) && r.PSP != "VMW_PSP_RR":
			pol.State, pol.Note = "bad", short+": one path carries all I/O"
		case r.Platform == "PowerMax" && r.PSP == "VMW_PSP_RR" && r.RRIOPS >= 0 && r.RRIOPS != 1:
			pol.State, pol.Note = "warn", fmt.Sprintf("RR, IOPS %d (Dell: 1)", r.RRIOPS)
		}
	}
	paths := Check{Label: "Paths", Unit: "text", State: "nodata", Note: "not read"}
	if r.Paths >= 0 || r.Active >= 0 {
		var parts []string
		for _, x := range []struct {
			n    int
			what string
		}{{r.Active, "active"}, {r.Standby, "standby"}, {r.Dead, "dead"}} {
			if x.n > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", x.n, x.what))
			}
		}
		if len(parts) == 0 {
			parts = []string{fmt.Sprintf("%d", r.Paths)}
		}
		paths.State, paths.Note = "ok", strings.Join(parts, ", ")
		if r.Dead > 0 {
			paths.State = "bad"
		} else if r.Platform == "PowerMax" && r.Standby > 0 {
			paths.State = "warn"
		}
	}
	satp := Check{Label: "SATP", Unit: "text", State: "nodata", Note: "not read"}
	if r.SATP != "" {
		satp.State, satp.Note = "ok", strings.TrimPrefix(r.SATP, "VMW_SATP_")
		if want := mpExpectSATP[r.Platform]; want != "" && r.SATP != want {
			satp.State, satp.Note = "warn", satp.Note+" (want "+strings.TrimPrefix(want, "VMW_SATP_")+")"
		}
	}
	qd := Check{Label: "Queue depth", Unit: "text", State: "nodata", Note: "not read"}
	if r.QueueDepth >= 0 {
		qd.State, qd.Note = "ok", fmt.Sprint(r.QueueDepth)
		if r.QueueDepth < topology.DefaultMinQueueDepth {
			qd.State, qd.Note = "warn", fmt.Sprintf("%d (under %d)", r.QueueDepth, topology.DefaultMinQueueDepth)
		}
	}
	it := DiagItem{Name: r.NAA, Sub: strings.TrimSpace(r.Platform + " LUN"), Link: "/luns/" + r.NAA, Checks: []Check{pol, paths, satp, qd}}
	it.Status = worst(it.Checks)
	return it
}

// mpNotRead is the multipathing step's line when part of it was not read:
// a step whose cells say "not read" never says "within limits".
func mpNotRead(items []DiagItem) string {
	var miss []string
	all := true
	for _, it := range items {
		for _, c := range it.Checks {
			if c.State == "nodata" {
				if l := strings.ToLower(c.Label); !slices.Contains(miss, l) {
					miss = append(miss, l)
				}
			} else {
				all = false
			}
		}
	}
	switch {
	case len(miss) == 0:
		return ""
	case all:
		return "not read: the export has no multipathing for these LUNs"
	}
	return strings.Join(miss, ", ") + " not read; the rest within limits"
}

// mpHop is the step for the VM's devices on its host; nil without records.
func (s *Server) mpHop(ctx context.Context, t *topology.Snapshot, d *topology.VMDetail) *DiagHop {
	if t == nil || d.Host == "" {
		return nil
	}
	naas := append([]string{}, d.RDMs...)
	if d.DatastoreNAA != "" {
		naas = append(naas, d.DatastoreNAA)
	}
	if len(naas) == 0 {
		return nil
	}
	rows, err := t.HostPaths(ctx, d.VC, d.Host, naas)
	if err != nil || len(rows) == 0 {
		return nil
	}
	h := &DiagHop{Key: "host-mp", Layer: "ESXi multipathing on " + d.Host}
	keys := make([]string, 0, len(rows))
	for k := range rows {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		it := mpItem(rows[k])
		if c := findCheck(&it, "Paths"); c != nil {
			if w := mpPathsNamed(d.Paths, k); w != "" {
				c.Note += "; " + w
			}
		}
		if c := maskingCheck(ctx, t, d.VC, d.Host, d.Paths, k); c != nil { // diagnose_mask.go
			it.Checks = append(it.Checks, *c)
			it.Status = worst(it.Checks)
		}
		h.Items = append(h.Items, it)
	}
	return h
}

// mpPathsNamed names the device's paths that are not active by HBA, ESXi
// target number and array port ("dead: vmhba2 T1 = FA-1D:4"), from the
// real ESXi paths a vCenter source reads (esxits.go); "" without them.
func mpPathsNamed(paths []topology.PathRow, naa string) string {
	by := map[string][]string{}
	var order []string
	for _, r := range paths {
		if !strings.EqualFold(r.NAA, naa) || !r.ESXPathsRead {
			continue
		}
		port := map[string]string{}
		for _, t := range append(append([]topology.Target{}, r.Targets...), r.Unmasked...) {
			n := t.FEPort
			if n == "" {
				n = t.LIF
			}
			if n == "" {
				n = "…" + tail(t.WWPN, 5)
			}
			port[strings.ToLower(t.WWPN)] = n
		}
		for _, p := range r.ESXPaths {
			if p.State == "active" {
				continue
			}
			name := p.HBA
			if name == "" {
				name = "…" + tail(r.WWPN, 5)
			}
			if p.T >= 0 {
				name += fmt.Sprintf(" T%d", p.T)
			}
			name += " = " + port[strings.ToLower(p.Target)]
			if _, ok := by[p.State]; !ok {
				order = append(order, p.State)
			}
			by[p.State] = append(by[p.State], name)
		}
	}
	var out []string
	for _, st := range order {
		l := uniq(by[st])
		sort.Strings(l)
		out = append(out, st+": "+strings.Join(l, ", "))
	}
	return strings.Join(out, "; ")
}

// pathsDownExplained: verdicts that are about the paths that carry no I/O
// (a zone lost its member, paths died, an HBA is down): the Also line would
// say it again, with another count (HBA-to-array paths, not ESXi paths).
func pathsDownExplained(code string) bool {
	switch code {
	case "path-dead-events", "lun-masking", "fab-zone-change", "host-hba-down", "host-one-fabric", "fi-uplink-down", "pmax-port-down":
		return true
	}
	return false
}

// pathsDownLine is the Also line for HBA-to-array paths that carry no I/O.
// With a verdict on something else it says it is a standing gap, not
// today's slowness.
func pathsDownLine(n int, otherCause bool) string {
	s := fmt.Sprintf("%d of its HBA-to-array paths carry no I/O (not logged in, not zoned or no port in the port group): no redundancy until fixed", n)
	if n == 1 {
		s = "1 of its HBA-to-array paths carries no I/O (not logged in, not zoned or no port in the port group): no redundancy until fixed"
	}
	if otherCause {
		s += "; a standing gap in the setup, not what slows it now"
	}
	return s
}
