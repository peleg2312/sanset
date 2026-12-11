package demo

// Ports off their hour-of-week normal (docs/port-normals.md): two ports
// planted off normal and one that is busy now but always is at this hour.
//   - An FI's F port-channel toward the hosts (NPV) sends 4.5x its usual
//     traffic since the incident.
//   - A PowerMax front-end port moves 4x its usual MB/s since the incident.
//   - Another FI's port-channel runs a backup every day from an hour before now to two
//     hours after: 4x its quiet traffic, but the same every day, so it is
//     normal for this hour (a flat 4-week median would call it off normal).

import (
	"math"
	"slices"
)

// PortNorm names the planted ports: switch/port of the surge, switch/port
// of the daily backup, and array/id of the busy front-end port.
type PortNorm struct{ Surge, Backup, FE string }

func (e *Estate) portNormCases() {
	// NPV: a host's traffic crosses its FI's F port-channel, and a member's
	// traffic is judged on its channel. The surge and the daily backup are
	// two FIs' port-channels (every member, and the FI uplinks at their other
	// end, run quiet at 6 % outside them): the FIs of the domain that holds
	// the permanent faults first (unfit for games already), else of a
	// domain no case uses.
	inPerm := map[int]bool{}
	for _, i := range e.permMembers {
		inPerm[i] = true
	}
	free := map[int]bool{}
	for _, i := range e.caseFreeMembers() {
		free[i] = true
	}
	var pick []*FIInfo
	for _, pass := range []func(fi *FIInfo) bool{
		func(fi *FIInfo) bool { return inPerm[fi.Ports[0].mds] || len(fi.Ports) > 1 && inPerm[fi.Ports[1].mds] },
		func(fi *FIInfo) bool { return free[fi.Ports[0].mds] },
	} {
		for i := range e.FIs {
			fi := &e.FIs[i]
			if len(pick) < 2 && len(fi.Ports) > 0 && fi.up() == len(fi.Ports) && !slices.Contains(pick, fi) && pass(fi) {
				pick = append(pick, fi)
			}
		}
	}
	if len(pick) == 2 {
		for k, fi := range pick {
			for j := range fi.Ports {
				fi.Ports[j].Util = 0.06
				m := &e.Ports[fi.Ports[j].mds]
				m.Util = 0.06
				if k == 0 {
					m.Surge = 4.5
				} else {
					m.Daily = true
				}
			}
			e.pcAggregate(fi)
		}
		e.PortNorm.Surge = pick[0].Switch + "/" + pick[0].MDSPC
		e.PortNorm.Backup = pick[1].Switch + "/" + pick[1].MDSPC
	}
	tunArr, _, _ := e.TunerDirector()
	for i, f := range e.FE {
		if f.Hot == 0 && f.Busy < 30 && f.Array != tunArr {
			e.FE[i].MBSurge = 4
			e.PortNorm.FE = f.Array + "/" + f.ID
			break
		}
	}
}

// dailyBackup is the backup port's traffic factor: 4 from an hour before
// the time of day now to two hours after, every day; 1 otherwise (and for a median).
func (m *Metrics) dailyBackup(t float64) float64 {
	if t < 0 {
		return 1
	}
	d := math.Mod(st(t)-st(m.now()), 86400)
	if d >= 43200 {
		d -= 86400
	} else if d < -43200 {
		d += 86400
	}
	if d >= -3600 && d < 7200 {
		return 4
	}
	return 1
}
