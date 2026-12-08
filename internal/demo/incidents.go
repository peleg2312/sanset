package demo

import (
	"fmt"
	"time"

	"github.com/peleg2312/sanset/internal/incidents"
)

// IncidentHistory is the demo's incident story before now, replayed
// through the real grouping (api.SeedIncidents fills in the paths):
//
//   - 6 hours ago unis02 went quiet for 45 minutes (the morning brief shows
//     it) while Grafana fired a busy-director alert on one of its arrays:
//     one incident on that array.
//   - 3 days ago Grafana fired disk latency for one VM, then HBA errors on
//     its host four minutes later: one incident on the host.
//   - Yesterday evening a PowerFlex pool rebuilt for 80 minutes, with
//     Grafana's rebuild alert: one incident on the pool.
//   - Now: Grafana fires disk latency on ora-prod-db71, the VM of the busy
//     front-end case, eight minutes before SANset's own root cause; the
//     live cycle groups them.
//
// Elements are given as names only; the API maps Grafana labels and adds
// each element's path from the topology snapshot.
func (e *Estate) IncidentHistory(now time.Time) []incidents.Step {
	var out []incidents.Step
	at := func(ago time.Duration) time.Time { return now.Add(-ago).Truncate(time.Minute) }
	alert := func(fp, name, summary, sev string, start time.Time, labels map[string]string) incidents.Signal {
		l := map[string]string{"alertname": name, "severity": sev}
		for k, v := range labels {
			l[k] = v
		}
		return incidents.Signal{Key: "grafana:" + fp, Source: incidents.SrcGrafana, Title: name + ": " + summary, Severity: map[string]string{"critical": "crit"}[sev],
			Start: start, Labels: l}
	}
	resolved := func(s incidents.Signal, end time.Time) incidents.Signal {
		s.End = &end
		return s
	}
	step := func(t time.Time, full map[string][]incidents.Signal, alerts ...incidents.Signal) {
		out = append(out, incidents.Step{At: t, Obs: incidents.Observation{Full: full, Alerts: alerts}})
	}

	// unis02 quiet overnight, and a director alert on one of its arrays.
	if len(e.Inputs.PowerMax) > 1 && len(e.Inputs.PowerMax[1].Arrays) > 0 {
		var covers []string
		in := map[string]bool{}
		for _, a := range e.Inputs.PowerMax[1].Arrays {
			covers = append(covers, "array:"+a.Array)
			in[a.Array] = true
		}
		arr := e.Inputs.PowerMax[1].Arrays[0].Array
		for _, v := range e.VMs { // an array of unis02's with VMs on it
			if in[v.Array] {
				arr = v.Array
				break
			}
		}
		dir := "FA-2D"
		for _, f := range e.FE {
			if f.Array == arr {
				dir = f.Director
				break
			}
		}
		t0 := at(6 * time.Hour)
		stale := incidents.Signal{Key: "stale:unisphere/unis02", Title: "Unisphere unis02: no fresh data for over 10 minutes", Severity: "warn",
			Link: "/sources", Element: "source:unisphere/unis02", Subjects: covers, Start: t0.Add(10 * time.Minute)}
		busy := alert("demo-fe", "PowerMaxFEDirectorBusy", dir+" over 80% busy on "+arr, "warning", t0.Add(4*time.Minute),
			map[string]string{"array": arr, "director": dir})
		step(t0.Add(4*time.Minute), nil, busy)
		step(t0.Add(10*time.Minute), map[string][]incidents.Signal{incidents.SrcStale: {stale}})
		step(t0.Add(38*time.Minute), nil, resolved(busy, t0.Add(38*time.Minute)))
		step(t0.Add(55*time.Minute), map[string][]incidents.Signal{incidents.SrcStale: {}})
		step(t0.Add(70*time.Minute), map[string][]incidents.Signal{incidents.SrcStale: {}})
	}

	// A VM and then its host, three days ago.
	if len(e.VMs) > 40 {
		v := e.VMs[40]
		t0 := at(3*24*time.Hour - 5*time.Hour)
		lat := alert("demo-vm", "VMDiskLatencyHigh", v.Name+" disk latency over 20 ms", "warning", t0, map[string]string{"vm": v.Name, "vc": v.VC})
		hba := alert("demo-hba", "EsxiHBAErrors", "vmhba2 link errors on "+v.Host, "critical", t0.Add(4*time.Minute), map[string]string{"host": v.Host, "vc": v.VC})
		step(t0, nil, lat)
		step(t0.Add(4*time.Minute), nil, hba)
		step(t0.Add(40*time.Minute), nil, resolved(lat, t0.Add(40*time.Minute)), resolved(hba, t0.Add(36*time.Minute)))
		step(t0.Add(55*time.Minute), nil)
	}

	// A PowerFlex pool rebuilt yesterday evening (the rebuild case's pool,
	// or the OpenShift pool in a small demo).
	pools := e.PFPools
	if len(pools) == 0 && len(e.PFVols) > 0 {
		pools = []PFPool{{System: e.PFVols[0].System, Name: e.PFVols[0].Pool, RebuildMBs: 1}}
	}
	for _, p := range pools {
		if p.RebuildMBs == 0 {
			continue
		}
		t0 := at(14 * time.Hour)
		rc := incidents.Signal{Key: "rc:pool:" + p.System + "/" + p.Name, Title: fmt.Sprintf("PowerFlex %s pool %s rebuilding", p.System, p.Name), Severity: "crit",
			Element: "pfpool:" + p.System + "/" + p.Name, Subjects: []string{"pfpool:" + p.System + "/" + p.Name, "pfsystem:" + p.System}, Start: t0}
		ga := alert("demo-pf", "PowerFlexRebuild", "pool "+p.Name+" rebuilding at 180 MB/s", "critical", t0.Add(2*time.Minute),
			map[string]string{"system": p.System, "pool": p.Name})
		step(t0, map[string][]incidents.Signal{incidents.SrcRootCause: {rc}}, ga)
		step(t0.Add(80*time.Minute), map[string][]incidents.Signal{incidents.SrcRootCause: {}}, resolved(ga, t0.Add(78*time.Minute)))
		step(t0.Add(95*time.Minute), map[string][]incidents.Signal{incidents.SrcRootCause: {}})
		break
	}

	// Firing now, a little before SANset's own cycle sees the busy front end.
	if vc, x, _ := e.vm("ora-prod-db71"); x != nil {
		t0 := at(8 * time.Minute)
		step(t0, nil, alert("demo-db71", "VMDiskLatencyHigh", "ora-prod-db71 disk latency over 20 ms", "critical", t0,
			map[string]string{"vm": "ora-prod-db71", "vc": vc}))
	}
	return out
}
