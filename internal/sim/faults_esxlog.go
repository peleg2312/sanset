package sim

import (
	"github.com/peleg2312/sanset/internal/events"
)

// ESXi log, host side (api diagnose_esxlog.go): one fault mode per cause,
// named after it. Each plants its lines in the syslog sample (syslog.go) on a
// host of its own (from the 3rd on), on a device of its own: the
// device of the datastore of the host's first VM, and makes the VMs on that
// datastore and host slow in Aria while the array stays normal:
//   - host-scsi-aborts: H:0x5 aborts every 5 minutes, resets and "state in doubt";
//   - host-thinprov-space: thin soft threshold, then writes refused (0x7 0x27 0x7);
//   - host-vmfs-heartbeat: ATS miscompares and heartbeat timeouts, paths up;
//   - host-reservation-conflict: D:0x18 every 4 minutes.
var esxLogFaults = []struct{ fault, kind string }{
	{"host-scsi-aborts", events.KAbort},
	{"host-thinprov-space", events.KThinProv},
	{"host-vmfs-heartbeat", events.KVMFSHB},
	{"host-reservation-conflict", events.KResvConflict},
}

func init() {
	for _, f := range esxLogFaults {
		FaultModes = append(FaultModes, f.fault)
	}
}

// esxLogPlant is one planted host-side problem.
type esxLogPlant struct {
	fault, kind, vc, host, ds, naa string
}

// esxLogPlants are the plants of the fault modes that are on. The k-th mode
// always takes the k-th suitable host (from the 3rd on, not the
// peer-outlier host, not on a hot storage group, a device no other mode
// uses), whichever modes are on.
func (e *Estate) esxLogPlants() []esxLogPlant {
	on := false
	for _, f := range esxLogFaults {
		on = on || e.Fault(f.fault)
	}
	if !on {
		return nil
	}
	po := e.PeerOutlierHost()
	first := map[string]*VM{} // host -> its first VM on a SAN datastore
	for _, v := range e.VMs {
		if _, ok := first[v.Host]; !ok && e.dsNAA(v.VC, v.Datastore) != "" {
			first[v.Host] = v
		}
	}
	var out []esxLogPlant
	k := 0
	usedNAA := map[string]bool{}
	for i := 2; i < len(e.Hosts) && k < len(esxLogFaults); i++ {
		h := e.Hosts[i]
		v, ok := first[h.Name]
		if !ok || h.Name == po || e.HotSGs[h.Array]["SG_"+h.Cluster] || usedNAA[e.dsNAA(v.VC, v.Datastore)] {
			continue
		}
		usedNAA[e.dsNAA(v.VC, v.Datastore)] = true
		f := esxLogFaults[k]
		k++
		if e.Fault(f.fault) {
			out = append(out, esxLogPlant{fault: f.fault, kind: f.kind, vc: v.VC, host: h.Name, ds: v.Datastore, naa: e.dsNAA(v.VC, v.Datastore)})
		}
	}
	return out
}

func (e *Estate) dsNAA(vc, name string) string {
	for _, d := range e.DS[vc] {
		if d.Name == name {
			return d.NAA
		}
	}
	return ""
}

// esxLogSamplePlants are the plants as syslog sample plants.
func (e *Estate) esxLogSamplePlants() []events.SamplePlant {
	var out []events.SamplePlant
	for _, p := range e.esxLogPlants() {
		out = append(out, events.SamplePlant{Kind: p.kind, Host: events.SampleHost{Name: p.host, Devices: []string{p.naa}, HBAs: []string{"vmhba2", "vmhba3"}}, Datastore: p.ds})
	}
	return out
}

// esxLogHotVMs: the VMs on a planted datastore of a planted host (vc/name).
func (e *Estate) esxLogHotVMs() map[string]bool {
	ps := e.esxLogPlants()
	if len(ps) == 0 {
		return nil
	}
	out := map[string]bool{}
	for _, v := range e.VMs {
		for _, p := range ps {
			if v.VC == p.vc && v.Host == p.host && v.Datastore == p.ds {
				out[v.VC+"/"+v.Name] = true
			}
		}
	}
	return out
}
