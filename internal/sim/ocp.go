package sim

import "fmt"

// OpenShift PV placement. Every PV has a volume of its own, as the CSI
// drivers make them: PowerMax PVs get new devices in a storage group per
// cluster (SG_OCP1...), PowerFlex PVs a volume of their own on systems taken
// in turn, past the volumes ESXi uses and the unmapped ones. Two cases break
// that on purpose (TwoOwners): one PowerFlex volume bound by PVs in two
// clusters, and one PowerMax device that is both an ESXi datastore and a PV.

// ocpBackend is what PV p of a cluster sits on: "pmax", "pflex" or "trident".
func ocpBackend(p int) string {
	switch {
	case p%10 == 3 || p%10 == 7:
		return "trident"
	case p%4 == 0:
		return "pflex"
	}
	return "pmax"
}

// pfRef is one PowerFlex volume: system index and volume index.
type pfRef struct{ sys, vol int }

// OwnerCase is one deliberate two-owner volume.
type OwnerCase struct {
	What   string // "pflex two clusters" or "pmax datastore and PV"
	Object string // PowerFlex "system-id/volume-id", or the device NAA
}

// placeOCP gives every OpenShift PV its device or volume. Runs after the
// ESXi estate is built, so the rest of the estate is what it was.
func (e *Estate) placeOCP() {
	s := e.Scale
	e.ocpDev = make([][]*Device, s.OCPClusters)
	e.ocpPF = make([][]pfRef, s.OCPClusters)
	// PowerFlex volumes free for OpenShift: past the ones ESXi uses, and not
	// the unmapped ones (every tenth, servers.go). A tiny estate reuses.
	var free []int
	for v := pfOnESXi; v < s.PFVolumes; v++ {
		if v%10 != 0 {
			free = append(free, v)
		}
	}
	if len(free) == 0 {
		for v := 0; v < s.PFVolumes; v++ {
			free = append(free, v)
		}
	}
	g := 0
	for idx := 0; idx < s.OCPClusters; idx++ {
		e.ocpDev[idx] = make([]*Device, s.PVsPerOCP)
		e.ocpPF[idx] = make([]pfRef, s.PVsPerOCP)
		for p := 0; p < s.PVsPerOCP; p++ {
			switch ocpBackend(p) {
			case "pmax":
				if idx == 0 && p == 1 && len(e.Devices) > 0 {
					continue // the datastore case below
				}
				a := (idx*7 + p) % s.Arrays
				e.ocpDev[idx][p] = e.newDev(a, 100<<30, fmt.Sprintf("SG_OCP%d", idx+1))
			case "pflex":
				if s.PowerFlex > 0 && len(free) > 0 {
					e.ocpPF[idx][p] = pfRef{g % s.PowerFlex, free[(g/s.PowerFlex)%len(free)]}
					g++
				}
			}
		}
	}
	// The deliberate cases. The second PowerFlex PV of cluster 1 (PV 4; PV 0
	// is Released) takes the volume of cluster 0's; the first PowerMax PV of
	// cluster 0 sits on the first datastore's device.
	if s.OCPClusters >= 2 && s.PowerFlex > 0 && s.PVsPerOCP > 4 {
		r := e.ocpPF[0][4]
		e.ocpPF[1][4] = r
		e.TwoOwners = append(e.TwoOwners, OwnerCase{"pflex two clusters", PFSystemID(r.sys) + "/" + PFVolumeID(r.sys, r.vol)})
	}
	if s.OCPClusters >= 1 && s.PVsPerOCP > 1 && len(e.Devices) > 0 {
		d := e.Devices[0] // CL-001-DS001
		e.ocpDev[0][1] = d
		e.TwoOwners = append(e.TwoOwners, OwnerCase{"pmax datastore and PV", d.NAA})
	}
}
