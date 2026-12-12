package demo

import (
	"sort"

	"github.com/peleg2312/sanset/internal/events"
)

// Events is the demo's syslog store: eight days of ordinary noise and the
// planted problems of events.SampleLines, about this estate's real hosts,
// devices, switches and FIs. The first host is the host-queue-full case's,
// the second the path-dead-events case's.
func Events(e *Estate) *events.Sample {
	var se events.SampleEstate
	seen := map[string]bool{}
	for _, c := range e.LogCases {
		if pl, ok := esxLogPlant(e, c); ok { // host-side plants on hosts of their own (cases_esxlog.go)
			se.Plants = append(se.Plants, pl)
			seen[c.Host] = true
			continue
		}
		se.Hosts = append(se.Hosts, events.SampleHost{Name: c.Host, Devices: []string{c.NAA}, HBAs: []string{"vmhba2", "vmhba3"}})
		seen[c.Host] = true
	}
	// Other hosts: ones no diagnosis case uses, so their noise and the abort
	// spike never touch a case's verdict.
	cases := map[string]bool{}
	for _, sc := range e.Scenarios {
		cases[sc.VC+"/"+sc.VM] = true
	}
	caseHost := map[string]bool{}
	for _, v := range e.VMs {
		if cases[v.VC+"/"+v.Name] || v.Hot > 0 {
			caseHost[v.Host] = true
		}
	}
	for _, x := range e.Exports {
		names := make([]string, 0, len(x.ESX))
		for n := range x.ESX {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			if len(se.Hosts) >= 12 {
				break
			}
			if seen[n] || caseHost[n] {
				continue
			}
			seen[n] = true
			h := x.ESX[n]
			var devs []string
			for _, l := range h.LUNs {
				if len(devs) == 3 {
					break
				}
				devs = append(devs, l)
			}
			se.Hosts = append(se.Hosts, events.SampleHost{Name: n, Devices: devs})
		}
	}
	se.Switches = append(se.Switches, e.MDS...)
	if len(se.Switches) > 0 {
		for _, p := range e.Ports {
			if p.Switch == se.Switches[0] && len(se.Ports) < 8 && p.Util < 0.5 && p.CRC == 0 && p.TxWait == 0 && p.CreditLoss == 0 {
				se.Ports = append(se.Ports, p.Port)
			}
		}
	}
	fis := map[string]bool{}
	for _, x := range e.Exports {
		for _, h := range x.ESX {
			if h.FI != "" && !fis[h.FI] {
				fis[h.FI] = true
				se.FIs = append(se.FIs, h.FI)
			}
		}
	}
	sort.Strings(se.FIs)
	if len(se.FIs) > 4 {
		se.FIs = se.FIs[:4]
	}
	se.PowerFlex = []string{pfSystem}
	return &events.Sample{E: se}
}
