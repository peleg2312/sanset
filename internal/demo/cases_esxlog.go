package demo

import "github.com/peleg2312/sanset/internal/events"

// ESXi log, host side (api diagnose_esxlog.go): the SAN counters look clean,
// only the host's vmkernel and vobd lines show the problem. Each case has a
// host of its own (scope "host"), planted in events.go as a SamplePlant.
var esxLogCaseKinds = map[string]string{
	"host-scsi-aborts":          events.KAbort,
	"host-thinprov-space":       events.KThinProv,
	"host-vmfs-heartbeat":       events.KVMFSHB,
	"host-reservation-conflict": events.KResvConflict,
}

func (p *picker) esxLogCases() {
	// Only in UCS domains another case already uses (or hosts outside UCS):
	// the FI cases (fi.go) need domains no case touches.
	blocked := map[string]bool{}
	for dom, hs := range p.e.fiHosts {
		used := false
		for _, h := range hs {
			used = used || p.usedHost[h] || p.shared[h] > 0
		}
		if dom == "" || used {
			continue
		}
		for _, h := range hs {
			if !p.usedHost[h] {
				p.usedHost[h], blocked[h] = true, true
			}
		}
	}
	defer func() {
		for h := range blocked {
			delete(p.usedHost, h)
		}
	}()
	for _, c := range []struct{ code, story string }{
		{"host-scsi-aborts", "ESXi aborts commands to the VM's LUN; only the host's log shows it"},
		{"host-thinprov-space", "The array's thin pool behind the LUN is out of space; ESXi logs refused writes"},
		{"host-vmfs-heartbeat", "VMFS heartbeat to the datastore times out (ATS miscompare), paths up"},
		{"host-reservation-conflict", "Another host holds a SCSI reservation on the LUN"},
	} {
		if v := p.pick(c.code, c.story, "host", false); v != nil {
			v.Hot = 6.5
			x := p.exp[v.VC]
			p.e.LogCases = append(p.e.LogCases, LogCase{Cause: c.code, VC: v.VC, VM: v.Name, Host: v.Host, NAA: x.DS[x.VMs[v.Name].Datastore].NAA})
		}
	}
}

// esxLogPlant is the sample plant of a host-side log case, or false.
func esxLogPlant(e *Estate, c LogCase) (events.SamplePlant, bool) {
	k, ok := esxLogCaseKinds[c.Cause]
	if !ok {
		return events.SamplePlant{}, false
	}
	pl := events.SamplePlant{Kind: k, Host: events.SampleHost{Name: c.Host, Devices: []string{c.NAA}, HBAs: []string{"vmhba2", "vmhba3"}}}
	for _, x := range e.Exports {
		if x.VC == c.VC {
			pl.Datastore = x.VMs[c.VM].Datastore
		}
	}
	return pl, true
}
