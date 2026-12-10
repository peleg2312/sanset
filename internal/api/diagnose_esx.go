package api

import (
	"context"
	"fmt"

	"github.com/peleg2312/sanset/internal/topology"
)

// The slow-VM diagnosis step "ESXi latency" (Aria per-LUN DAVG/KAVG, aria
// hosts.go): for each of the VM's LUNs on its host, DAVG (device: HBA,
// fabric and array), KAVG (kernel) and QAVG (queued in ESXi). High KAVG or
// QAVG with a normal DAVG puts the delay in the host; a high DAVG puts it
// beyond the HBA (Broadcom KB 1008205).

// ESXi latency limits (ms), from VMware's esxtop guidance.
const (
	davgWarn, davgBad = 15.0, 25.0
	kavgWarn, kavgBad = 1.0, 2.0
)

// esxHop is the step for the VM's LUNs on its host; nil when Aria has no
// per-LUN numbers for them.
func (s *Server) esxHop(ctx context.Context, d *topology.VMDetail) *DiagHop {
	if s.Metrics == nil || d.Host == "" {
		return nil
	}
	naas := append([]string{}, d.RDMs...)
	if d.DatastoreNAA != "" {
		naas = append(naas, d.DatastoreNAA)
	}
	if len(naas) == 0 {
		return nil
	}
	p := s.esxPathsMemo(ctx, d.VC, d.Host) // read once per diagnosis (diagnose_hostfab.go)
	return esxHopOf(d.Host, naas, p.LUNs)
}

// esxHopOf builds the step from the host's per-LUN rows. Pure, for tests.
func esxHopOf(host string, naas []string, luns []ESXLUN) *DiagHop {
	want := map[string]bool{}
	for _, n := range naas {
		want[n] = true
	}
	h := &DiagHop{Key: "host-esx", Layer: "ESXi latency on " + host + " (Aria)"}
	for _, l := range luns {
		if !want[l.NAA] {
			continue
		}
		it := DiagItem{Name: l.NAA, Sub: "LUN on this host", Link: "/luns/" + l.NAA, Status: "ok"}
		add := func(label string, v *float64, warn, bad float64, note string) {
			c := Check{Label: label, Unit: "ms", Now: v, Warn: warn, Bad: bad, State: "nodata", Note: note}
			if v != nil {
				c.State = "ok"
				switch {
				case *v >= bad:
					c.State, it.Status = "bad", "bad"
				case *v >= warn:
					c.State = "warn"
					if it.Status == "ok" {
						it.Status = "warn"
					}
				}
			}
			it.Checks = append(it.Checks, c)
		}
		add("DAVG (device)", l.DeviceMs, davgWarn, davgBad, "HBA, fabric and array")
		add("KAVG (kernel)", l.KernelMs, kavgWarn, kavgBad, "time in the ESXi storage stack")
		add("QAVG (queued)", l.QueueMs, kavgWarn, kavgBad, "waiting for a device queue slot")
		h.Items = append(h.Items, it)
	}
	if len(h.Items) == 0 {
		return nil
	}
	return h
}

// esxVerdict names the side of the delay from DAVG and KAVG when nothing
// on the SAN was named before (set keeps the first cause).
func esxVerdict(find func(k, label string, states ...string) (*DiagItem, *Check), set func(key, code, title, detail string, next ...string), vmNow *float64) {
	it, k := find("host-esx", "KAVG", "bad")
	if it == nil {
		it, k = find("host-esx", "QAVG", "bad")
	}
	if it != nil {
		set("host-esx", "host-kavg", fmt.Sprintf("I/O waits in the ESXi host: %s %s on LUN %s", k.Label[:4], msText(k.Now), tail(it.Name, 10)),
			fmt.Sprintf("Time waits in ESXi's queue, before the HBA (KAVG/QAVG, Aria), while the device time is lower. The VM sees %s: the delay is on the host side, not the SAN.", msText(vmNow)),
			"Check the device queue depth (DQLEN) and Disk.SchedNumReqOutstanding, and the HBA queue depth, against the load of the busiest VMs on this LUN.",
			"Spread the busiest VMs over more LUNs or hosts; check the HBA driver and firmware.")
		return
	}
	if it, c := find("host-esx", "DAVG", "bad"); it != nil {
		set("host-esx", "host-davg", fmt.Sprintf("The device answers slowly: DAVG %s on LUN %s", msText(c.Now), tail(it.Name, 10)),
			"The time from the HBA to the array and back is high (DAVG, Aria) while the host adds little. The delay is on the storage side: the fabric between the HBA and the array, or the array itself.",
			"Compare the array's latency for this LUN and the switch ports on its paths (TxWait, errors).",
			"If the array is fast, look at the fabric: slow drain on the host or array port, the FI uplinks (or an ISL, where the path has one) near line rate.")
	}
}
