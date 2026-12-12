package demo

import (
	"math"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// EMSEvent is an ONTAP EMS event the demo's Harvest exports (ems_events),
// relative to now: raised Ago, cleared after Lasted (0: still active).
type EMSEvent struct {
	Name, Severity, Node, Volume, LUN, Port, Aggr string
	Ago, Lasted                                   time.Duration
}

// emsCases plants a few storage events: the volume of the na-ems-space case
// filled up when the incident started (the diagnosis names it), the rest
// touch no slow VM (a LUN offline for 4 minutes, a SnapMirror resync, an
// FC port down yesterday, ransomware protection learning).
func (e *Estate) emsCases() {
	node := ""
	for _, l := range e.NALuns {
		if l.Volume == e.naCaseVol["ems-space"] {
			node = l.Node
		}
	}
	if node != "" {
		e.EMS = append(e.EMS, EMSEvent{Name: "wafl.vol.full", Severity: "alert", Node: node, Volume: e.naCaseVol["ems-space"], Ago: 50 * time.Minute})
	}
	e.EMS = append(e.EMS,
		EMSEvent{Name: "LUN.offline", Severity: "error", Node: "ntap-01-04", Volume: naAggrWebVol, LUN: "/vol/" + naAggrWebVol + "/cms_01_01", Ago: 9 * time.Hour, Lasted: 4 * time.Minute},
		EMSEvent{Name: "sms.status.out.of.sync", Severity: "notice", Node: "ntap-01-04", Volume: naAggrNoisyVol, Ago: 5 * time.Hour, Lasted: 40 * time.Minute},
		EMSEvent{Name: "fcp.link.down", Severity: "error", Node: "ntap-01-05", Port: "0e", Ago: 30 * time.Hour, Lasted: 12 * time.Minute},
		EMSEvent{Name: "arw.volume.state", Severity: "notice", Node: "ntap-01-04", Volume: naAggrDBVol, Ago: 3 * 24 * time.Hour},
	)
}

// labels are the event's ems_events labels, as Harvest's ems.yaml names them.
func (x EMSEvent) labels() map[string]string {
	l := map[string]string{"message": x.Name, "severity": x.Severity, "cluster": naCluster, "node": x.Node, "datacenter": "dc1"}
	if x.Volume != "" {
		l["volume"], l["svm"] = x.Volume, naSVM
	}
	if x.LUN != "" {
		l["lun_path"] = x.LUN
	}
	if x.Port != "" {
		l["port"] = x.Port
	}
	if x.Aggr != "" {
		l["aggr"] = x.Aggr
	}
	return l
}

// EMSEvents are the planted events at now, resolved to the LUN devices.
func (e *Estate) EMSEvents(now time.Time) []ontap.Event {
	var out []ontap.Event
	for _, x := range e.EMS {
		ev := ontap.Event{Name: x.Name, Category: ontap.Category(x.Name), Severity: x.Severity, Cluster: naCluster, Node: x.Node,
			Volume: x.Volume, LUN: x.LUN, Port: x.Port, Aggr: x.Aggr, At: now.Add(-x.Ago).UTC().Truncate(time.Minute)}
		if x.Volume != "" {
			ev.SVM = naSVM
		}
		if x.Lasted > 0 {
			ev.Cleared = ev.At.Add(x.Lasted)
		} else {
			ev.Active = true
		}
		out = append(out, ev)
	}
	ontap.Resolve(out, e.Inputs.ONTAP)
	ontap.SortEvents(out)
	return out
}

// emsSeries makes ems_events: 1 while raised (any part of the query's
// window), 0 for six hours after it cleared, nothing otherwise.
func (m *Metrics) emsSeries(q string) []gen {
	win := windowOf(q)
	now := m.now()
	var out []gen
	for _, x := range m.E.EMS {
		at := math.Floor((now-x.Ago.Seconds())/60) * 60
		cleared := math.NaN()
		if x.Lasted > 0 {
			cleared = at + x.Lasted.Seconds()
		}
		out = append(out, gen{labels: x.labels(), f: func(t float64) float64 {
			switch {
			case t < at:
				return math.NaN()
			case !math.IsNaN(cleared) && t-win >= cleared:
				if t-cleared > 6*3600 {
					return math.NaN()
				}
				return 0
			}
			return 1
		}})
	}
	return out
}
