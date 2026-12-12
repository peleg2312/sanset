package sim

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// SAN Analytics on the simulated switches: the first AnalyticsSwitches of
// each fabric have it on their host ports, the others answer the analytics
// query with a CLI error (feature off). IT flows run from each host HBA to
// the two array ports it is zoned to; ITL rows add the host's LUNs.

// AnalyticsSwitches is how many switches per fabric have analytics.
const AnalyticsSwitches = 3

type flowEnd struct {
	sw, port int
	name     string
}

type simFlow struct {
	port      string
	init, tgt string // FCIDs
	host      *Host
	hot       bool
	w         float64 // IOPS weight (faults_hostfab.go); 0 is 1
	bad       bool    // the degraded path (pathlatency.go): slow outside the array
	aborts    bool    // fault fab-path-aborts: aborted I/Os on this path (faults_hostfab.go)
	wdelay    bool    // fault fab-write-host-delay: the host slow to send write data (faults_hostfab.go)
}

type analyticsSim struct {
	on    bool
	vsan  int
	ports []string
	flows []simFlow
}

var (
	loginOnce sync.Once
	loginAt   map[string]flowEnd // wwpn -> switch index, port index
)

func (e *Estate) logins() map[string]flowEnd {
	loginOnce.Do(func() {
		loginAt = map[string]flowEnd{}
		for i := 0; i < e.Scale.Switches; i++ {
			for n, p := range e.switchPorts(i) {
				if p.wwpn != "" && p.up {
					loginAt[p.wwpn] = flowEnd{i, n, p.name}
				}
			}
		}
	})
	return loginAt
}

func simFCID(at flowEnd) string { return fmt.Sprintf("0x%02x%04x", at.sw+1, at.port) }

func (e *Estate) analytics(i, vsan int) *analyticsSim {
	half := e.Scale.Switches / 2
	a := &analyticsSim{on: i%half < AnalyticsSwitches, vsan: vsan}
	if !a.on {
		return a
	}
	f := i / half
	at := e.logins()
	hotSG := map[string]bool{}
	for _, h := range e.Hosts {
		// A hot storage group is slow for a minority of its hosts' flows
		// (the busy ones), so the page shows a realistic few, not most.
		if e.HotSGs[h.Array]["SG_"+h.Cluster] && noise(h.Name, 5) < 0.08 {
			hotSG[h.Name] = true
		}
	}
	seen := map[string]bool{}
	for _, h := range e.Hosts {
		hp, ok := at[h.HBA[f]]
		if !ok || hp.sw != i {
			continue
		}
		var fa []string
		for p, w := range e.FEPorts[h.Array] {
			if p%2 == f {
				fa = append(fa, w)
			}
		}
		t, n := e.FEZone(h)
		pn := hp.name
		if !seen[pn] {
			seen[pn] = true
			a.ports = append(a.ports, pn)
		}
		for _, w := range fa[t : t+n] {
			if tp, ok := at[w]; ok {
				a.flows = append(a.flows, simFlow{port: pn, init: simFCID(hp), tgt: simFCID(tp), host: h, hot: hotSG[h.Name]})
				a.flows[len(a.flows)-1].w = e.flowWeight(h)
				a.flows[len(a.flows)-1].bad = e.degradedPath(h, f, len(a.flows)-1 > 0 && a.flows[len(a.flows)-2].init == simFCID(hp))
				e.fabPathFlow(&a.flows[len(a.flows)-1], h, f, len(a.flows)-1 > 0 && a.flows[len(a.flows)-2].init == simFCID(hp))
			}
		}
	}
	return a
}

var (
	reFrom  = regexp.MustCompile(`from fc-scsi\.(\w+)`)
	reWhere = regexp.MustCompile(`where port=(\S+) and vsan=(\d+) and initiator_id=(0x[0-9a-f]+)`)
)

// answer prints what "show analytics query" prints: JSON text.
func (a *analyticsSim) answer(cmd string, now int64) (string, bool) {
	if !a.on || !strings.HasPrefix(cmd, "show analytics query ") {
		return "", false
	}
	view := ""
	if m := reFrom.FindStringSubmatch(cmd); m != nil {
		view = m[1]
	}
	vals := map[string]map[string]any{}
	add := func(row map[string]any) { vals[fmt.Sprint(len(vals)+1)] = row }
	totals := func(row map[string]any, key string, scale float64, hot bool, bad ...bool) {
		// Running totals that grow with time: 200 to 1,200 IOPS, 0.3 to 1.5 ms,
		// 6 to 25 ms on hot storage groups.
		iops := (200 + 1000*noise(key, 0)) * scale
		rd, wr := 0.3+1.2*noise(key, 1), 0.5+1.0*noise(key, 2)
		if hot {
			rd, wr = 6+19*noise(key, 3), 8+17*noise(key, 4)
		}
		// DAL is most of ECT when the array is slow. A few flows lose time in
		// the fabric instead: high ECT, low DAL.
		dal := 0.85
		if !hot && noise(key, 9) > 0.993 {
			rd, wr, dal = 5+6*noise(key, 10), 6+6*noise(key, 11), 0.08
		}
		if len(bad) > 0 && bad[0] {
			rd, wr, dal = 9+2*noise(key, 12), 10+2*noise(key, 13), 0.08
		}
		r, w := float64(now)*iops*0.6, float64(now)*iops*0.4
		itlExtras(row, key, now, r, w, rd, wr, dal, len(bad) > 0 && bad[0])
		row["total_read_io_initiation_time"], row["total_write_io_initiation_time"] = fmt.Sprint(int64(r*rd*dal*1000)), fmt.Sprint(int64(w*wr*dal*1000))
		row["total_read_io_count"], row["total_write_io_count"] = fmt.Sprint(int64(r*1.02)), fmt.Sprint(int64(w*1.02))
		row["total_time_metric_based_read_io_count"], row["total_time_metric_based_write_io_count"] = fmt.Sprint(int64(r)), fmt.Sprint(int64(w))
		row["total_read_io_time"], row["total_write_io_time"] = fmt.Sprint(int64(r*rd*1000)), fmt.Sprint(int64(w*wr*1000))
		row["read_io_completion_time_max"], row["write_io_completion_time_max"] = fmt.Sprint(int64(rd*8000)), fmt.Sprint(int64(wr*9000))
	}
	switch view {
	case "logical_port":
		for _, p := range a.ports {
			add(map[string]any{"port": p})
		}
	case "scsi_initiator_it_flow":
		for _, f := range a.flows {
			row := map[string]any{"port": f.port, "vsan": fmt.Sprint(a.vsan), "initiator_id": f.init, "target_id": f.tgt}
			totals(row, f.init+f.tgt, max(f.w, 1), f.hot, f.bad)
			fabPathRow(row, f) // faults_hostfab.go
			add(row)
		}
	case "scsi_target_it_flow":
		// Analytics is on host ports only here: no target-side rows.
	case "scsi_initiator_itl_flow":
		m := reWhere.FindStringSubmatch(cmd)
		if m == nil {
			return a.itlRead(cmd, totals) // the periodic ITL read (pathlatency.go)
		}
		for _, f := range a.flows {
			if f.port != m[1] || f.init != m[3] {
				continue
			}
			for l := 0; l < len(f.host.LUNs) && l < 64; l++ {
				row := map[string]any{"port": f.port, "vsan": m[2], "initiator_id": f.init, "target_id": f.tgt, "lun": fmt.Sprintf("%04x-0000-0000-0000", l+1)}
				totals(row, f.init+f.tgt+fmt.Sprint(l), 0.05, f.hot && l%3 == 0, f.bad)
				fabPathRow(row, f) // faults_hostfab.go
				add(row)
			}
		}
	default:
		return `{ "values": {} }`, true
	}
	b, _ := json.MarshalIndent(map[string]any{"values": vals}, "", "\t")
	return string(b), true
}
