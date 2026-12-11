package demo

// Ports off their hour-of-week normal (docs/port-normals.md): two ports
// planted off normal and one that is busy now but always is at this hour.
//   - A host HBA port sends 4.5x its usual traffic since the incident.
//   - A PowerMax front-end port moves 4x its usual MB/s since the incident.
//   - A host port runs a backup every day from an hour before now to two
//     hours after: 4x its quiet traffic, but the same every day, so it is
//     normal for this hour (a flat 4-week median would call it off normal).

import (
	"math"
	"sort"
	"strings"
)

// PortNorm names the planted ports: switch/port of the surge, switch/port
// of the daily backup, and array/id of the busy front-end port.
type PortNorm struct{ Surge, Backup, FE string }

func (e *Estate) portNormCases() {
	var cand []int
	for i, p := range e.Ports {
		if p.HostPort && !p.Down && p.Util > 0.03 && p.Util < 0.09 && p.TxWait == 0 && p.RxWait == 0 && p.Grow == 0 && p.CRC == 0 &&
			p.CRCRise == 0 && p.CreditLoss == 0 && p.Flaps == 0 && p.BadSince == 0 && !strings.HasPrefix(p.Port, "port-channel") {
			cand = append(cand, i)
		}
	}
	sort.Slice(cand, func(a, b int) bool {
		pa, pb := e.Ports[cand[a]], e.Ports[cand[b]]
		return frac(pa.Switch+pa.Port+"pn") < frac(pb.Switch+pb.Port+"pn")
	})
	if len(cand) >= 2 {
		s, b := &e.Ports[cand[0]], &e.Ports[cand[1]]
		s.Surge, b.Daily = 4.5, true
		e.PortNorm.Surge, e.PortNorm.Backup = s.Switch+"/"+s.Port, b.Switch+"/"+b.Port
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
