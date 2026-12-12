package sim

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// Per-path latency (docs/path-latency.md): the periodic ITL read of SAN
// Analytics, "select <fields> from fc-scsi.scsi_initiator_itl_flow
// [where port=X] limit N", answered with only the asked fields, as a switch
// does. One path is degraded: the second fabric A path of one host (see
// degradedPath) is ~10 ms with a normal DAL, aborts and slow write data.

// DegradedPathHost is the host whose fabric A path to its second array
// port is degraded: from the 7th host on, the first whose fabric A HBA
// logs in on a switch with SAN Analytics and whose storage group is not hot.
func (e *Estate) DegradedPathHost() string {
	if v, ok := degradedHost.Load(e); ok {
		return v.(string)
	}
	name := ""
	at := e.logins()
	half := max(e.Scale.Switches/2, 1)
	for i := 6; i < len(e.Hosts); i++ {
		h := e.Hosts[i]
		if e.HotSGs[h.Array]["SG_"+h.Cluster] {
			continue // a hot storage group would hide the path in the array's slowness
		}
		if p, ok := at[h.HBA[0]]; ok && p.sw%half < AnalyticsSwitches && p.sw < half {
			name = h.Name
			break
		}
	}
	degradedHost.Store(e, name)
	return name
}

var degradedHost sync.Map // *Estate -> host name

// degradedPath: flow of host h in fabric f is the degraded one (the host's
// second flow in fabric A).
func (e *Estate) degradedPath(h *Host, f int, second bool) bool {
	return f == 0 && second && h.Name == e.DegradedPathHost()
}

// itlExtras adds the fields the ITL read asks beyond the IT flow totals:
// bytes, aborts and failures, outstanding I/Os and the 9.2(2) write delay split.
func itlExtras(row map[string]any, key string, now int64, r, w, rd, wr, dal float64, bad bool) {
	row["total_read_io_bytes"], row["total_write_io_bytes"] = fmt.Sprint(int64(r*1.02*32768)), fmt.Sprint(int64(w*1.02*16384))
	ab, fl := 0.0, 0.0
	if bad {
		ab, fl = float64(now)*0.04, float64(now)*0.01
	}
	row["read_io_aborts"], row["write_io_aborts"] = fmt.Sprint(int64(ab*0.6)), fmt.Sprint(int64(ab*0.4))
	row["read_io_failures"], row["write_io_failures"] = fmt.Sprint(int64(fl)), "0"
	iops := (r + w) / float64(max(now, 1))
	act := iops * (0.6*rd + 0.4*wr) / 1000 // Little's law
	row["active_io_read_count"], row["active_io_write_count"] = fmt.Sprint(int64(act*0.6+0.5)), fmt.Sprint(int64(act*0.4+0.5))
	host := 0.02 + 0.03*noise(key, 14)
	if bad {
		host = 4 + 2*noise(key, 15)
	}
	row["total_write_io_host_delay_time"] = fmt.Sprint(int64(w * host * 1000))
	row["total_write_io_array_delay_time"] = fmt.Sprint(int64(w * wr * dal * 0.3 * 1000))
	row["total_write_io_sequences_count"] = fmt.Sprint(int64(w))
}

var (
	reSelect = regexp.MustCompile(`select (.+?) from `)
	rePortEq = regexp.MustCompile(`where port=(\S+?)(?:\s|')`)
	reLimit  = regexp.MustCompile(`limit (\d+)`)
)

// itlRead answers the periodic ITL read: every flow's LUNs, or one port's.
func (a *analyticsSim) itlRead(cmd string, totals func(map[string]any, string, float64, bool, ...bool)) (string, bool) {
	port := ""
	if m := rePortEq.FindStringSubmatch(cmd); m != nil {
		port = m[1]
	}
	limit := 1 << 30
	if m := reLimit.FindStringSubmatch(cmd); m != nil {
		limit, _ = strconv.Atoi(m[1])
	}
	want := map[string]bool{}
	if m := reSelect.FindStringSubmatch(cmd); m != nil && strings.TrimSpace(m[1]) != "all" {
		for _, f := range strings.Split(m[1], ",") {
			want[strings.TrimSpace(f)] = true
		}
	}
	vals := map[string]map[string]any{}
	for _, f := range a.flows {
		if port != "" && f.port != port {
			continue
		}
		for l := 0; l < len(f.host.LUNs) && l < 64 && len(vals) < limit; l++ {
			row := map[string]any{"port": f.port, "vsan": fmt.Sprint(a.vsan), "initiator_id": f.init, "target_id": f.tgt, "lun": fmt.Sprintf("%04x-0000-0000-0000", l+1)}
			totals(row, f.init+f.tgt+fmt.Sprint(l), 0.05, f.hot && l%3 == 0, f.bad)
			fabPathRow(row, f) // faults_hostfab.go
			if len(want) > 0 {
				for k := range row {
					if !want[k] {
						delete(row, k)
					}
				}
			}
			vals[fmt.Sprint(len(vals)+1)] = row
		}
	}
	b, _ := json.Marshal(map[string]any{"values": vals})
	return string(b), true
}
