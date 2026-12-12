package sim

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ONTAPRest is a fake ONTAP REST API of cluster idx (sansim -ontap-rest):
// the same estate the fake Harvest exporter of that cluster serves, as ONTAP
// itself would answer (docs/vendor/ontap-rest.md). The inventory comes from
// that exporter's label and size series; the counter manager tables hold
// cumulative counters whose rates over any window inside one 5-minute bucket
// are exactly the exporter's numbers, so a direct read and Harvest agree.
//
// ONTAPRestVersion "9.8" (sansim -ontap-rest-version) answers like 9.8: no
// counter manager over REST (404), statistics on the objects, and the fields
// of later releases (reporting_nodes, snapshot_count, anti_ransomware.state,
// connectivity_tracking) refused with 400.
func (e *Estate) ONTAPRest(idx int) http.Handler {
	f := &ontapFake{e: e, idx: idx, cl: ONTAPName(idx), now: ontapRestNow, old: strings.HasPrefix(e.ONTAPRestVersion, "9.8") || strings.HasPrefix(e.ONTAPRestVersion, "9.9") || strings.HasPrefix(e.ONTAPRestVersion, "9.10")}
	return f
}

// ontapRestNow is the fake's clock (tests move it).
var ontapRestNow = time.Now

type promLine struct {
	name string
	l    map[string]string
	v    float64
}

type ontapFake struct {
	e   *Estate
	idx int
	cl  string
	now func() time.Time
	old bool

	once  sync.Once
	lines []promLine
	vols  []SimVol

	mu   sync.Mutex
	last int64              // unix seconds the counters are advanced to
	cum  map[string]float64 // table|row|counter -> cumulative value
	rows map[string]map[string]map[string]string
}

// parseProm reads Prometheus text lines (the fake exporter's own output).
func parseProm(b []byte) []promLine {
	var out []promLine
	for _, ln := range bytes.Split(b, []byte("\n")) {
		s := string(ln)
		if s == "" || s[0] == '#' {
			continue
		}
		i := strings.IndexByte(s, '{')
		if i < 0 {
			continue
		}
		pl := promLine{name: s[:i], l: map[string]string{}}
		j := i + 1
		for j < len(s) && s[j] != '}' {
			eq := strings.IndexByte(s[j:], '=')
			if eq < 0 {
				break
			}
			k := s[j : j+eq]
			j += eq + 2 // past ="
			var v strings.Builder
			for j < len(s) && s[j] != '"' {
				if s[j] == '\\' && j+1 < len(s) {
					j++
					switch s[j] {
					case 'n':
						v.WriteByte('\n')
					default:
						v.WriteByte(s[j])
					}
				} else {
					v.WriteByte(s[j])
				}
				j++
			}
			pl.l[k] = v.String()
			j++ // closing quote
			if j < len(s) && s[j] == ',' {
				j++
			}
		}
		if j >= len(s) {
			continue
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(s[j+1:]), 64)
		if err != nil {
			continue
		}
		pl.v = f
		out = append(out, pl)
	}
	return out
}

func (f *ontapFake) load() {
	f.once.Do(func() {
		rec := httptest.NewRecorder()
		f.e.harvestBase(f.idx).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		f.lines = parseProm(rec.Body.Bytes())
		f.vols = f.e.ONTAPVolumes(f.idx)
	})
}

func (f *ontapFake) find(name string) []promLine {
	var out []promLine
	for _, p := range f.lines {
		if p.name == name {
			out = append(out, p)
		}
	}
	return out
}

func lkey(l map[string]string, keys ...string) string {
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(l[k])
		b.WriteByte('|')
	}
	return b.String()
}

func (f *ontapFake) sizeOf(name string, l map[string]string, keys ...string) (float64, bool) {
	k := lkey(l, keys...)
	for _, p := range f.lines {
		if p.name == name && lkey(p.l, keys...) == k {
			return p.v, true
		}
	}
	return 0, false
}

func (f *ontapFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, `{"error":{"message":"read-only fake","code":"6"}}`, http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Authorization") == "" {
		w.Header().Set("WWW-Authenticate", `Basic realm="ONTAP"`)
		http.Error(w, `{"error":{"message":"not authorized","code":"6"}}`, http.StatusUnauthorized)
		return
	}
	f.load()
	q := r.URL.Query()
	p := r.URL.Path
	if f.old {
		if bad := oldRefused(q.Get("fields")); bad != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"error":{"message":"The value \"%s\" is invalid for field \"fields\"","code":"262197","target":"fields"}}`, bad)
			return
		}
	}
	now := f.now()
	w.Header().Set("Date", now.UTC().Format(http.TimeFormat)) // the cluster's clock (tests move it)
	switch {
	case p == "/api/cluster":
		gen := [3]int{9, 14, 1}
		if f.old {
			gen = [3]int{9, 8, 0}
		}
		writeJSON(w, map[string]any{"name": f.cl, "uuid": simUUID("ontap/" + f.cl),
			"version": map[string]any{"full": fmt.Sprintf("NetApp Release %d.%d.%d: sim", gen[0], gen[1], gen[2]), "generation": gen[0], "major": gen[1], "minor": gen[2]}})
	case strings.HasPrefix(p, "/api/cluster/counter/tables/"):
		if f.old {
			http.Error(w, `{"error":{"message":"API not found","code":"3"}}`, http.StatusNotFound)
			return
		}
		rest := strings.TrimPrefix(p, "/api/cluster/counter/tables/")
		if t, ok := strings.CutSuffix(rest, "/rows"); ok {
			f.serveRows(w, r, t, now)
			return
		}
		f.serveSchema(w, rest)
	default:
		recs, ok := f.collection(p, q, now)
		if !ok {
			http.Error(w, `{"error":{"message":"API not found","code":"3"}}`, http.StatusNotFound)
			return
		}
		f.page(w, r, recs)
	}
}

// oldRefused names a field 9.8 does not have, or "".
func oldRefused(fields string) string {
	for _, fl := range strings.Split(fields, ",") {
		switch fl {
		case "reporting_nodes.name", "snapshot_count", "anti_ransomware.state", "connectivity_tracking.connection_state", "space.snapshot.autodelete_enabled":
			return fl
		}
	}
	return ""
}

// page answers one page of recs (max_records, start_index), with a next link.
func (f *ontapFake) page(w http.ResponseWriter, r *http.Request, recs []any) {
	q := r.URL.Query()
	if q.Get("return_records") == "false" {
		writeJSON(w, map[string]any{"records": []any{}, "num_records": len(recs)})
		return
	}
	max := 10000
	if n, err := strconv.Atoi(q.Get("max_records")); err == nil && n > 0 {
		max = n
	}
	start, _ := strconv.Atoi(q.Get("start_index"))
	end := min(start+max, len(recs))
	if start > len(recs) {
		start = len(recs)
	}
	out := map[string]any{"records": recs[start:end], "num_records": end - start}
	if end < len(recs) {
		q.Set("start_index", strconv.Itoa(end))
		out["_links"] = map[string]any{"next": map[string]any{"href": r.URL.Path + "?" + q.Encode()}}
	}
	writeJSON(w, out)
}

func nm(s string) map[string]any { return map[string]any{"name": s} }

// collection answers the inventory lists (and their statistics on 9.8).
func (f *ontapFake) collection(p string, q url.Values, now time.Time) ([]any, bool) {
	var recs []any
	stats := strings.Contains(q.Get("fields"), "statistics")
	switch p {
	case "/api/cluster/nodes":
		nls := map[string]map[string]string{}
		for _, x := range f.find("node_labels") {
			nls[x.l["node"]] = x.l
		}
		for _, n := range f.nodes() {
			rec := map[string]any{"name": n, "uuid": simUUID("node/" + n), "model": "AFF-A800", "serial_number": "sim" + n, "state": "up",
				"version": map[string]any{"full": "NetApp Release 9.14.1: sim"}}
			rec["state"] = f.e.simNodeState(f.idx, f.cl, n) // the ontap-takeover fault (faults_arrays.go)
			if l := nls[n]; l != nil {                      // harvest_health.go: model, serial and the HA partner
				rec["model"], rec["serial_number"] = l["model"], l["serial"]
				if l["ha_partner"] != "" {
					rec["ha"] = map[string]any{"partners": []any{nm(l["ha_partner"])}}
				}
			}
			if stats {
				c := f.counters("system:node", now)[n]
				rec["statistics"] = map[string]any{"timestamp": now.UTC().Format(time.RFC3339), "status": "ok",
					"processor_utilization_raw": c["average_processor_busy_percent"], "processor_utilization_base": c["cpu_elapsed_time"]}
			}
			recs = append(recs, rec)
		}
	case "/api/storage/aggregates":
		for _, a := range f.find("aggr_labels") {
			used, _ := f.sizeOf("aggr_space_used", a.l, "node", "aggr")
			total, _ := f.sizeOf("aggr_space_total", a.l, "node", "aggr")
			recs = append(recs, map[string]any{"name": a.l["aggr"], "uuid": simUUID("aggr/" + f.cl + a.l["aggr"]), "home_node": nm(a.l["node"]), "node": nm(a.l["node"]), "state": "online",
				"space": map[string]any{"block_storage": map[string]any{"size": total, "used": used, "available": total - used}}})
		}
	case "/api/storage/volumes":
		vc := f.counters("volume", now)
		for _, v := range f.find("volume_labels") {
			l := v.l
			k := []string{"svm", "volume"}
			size, _ := f.sizeOf("volume_size", l, k...)
			rp, _ := f.sizeOf("volume_snapshot_reserve_percent", l, k...)
			su, _ := f.sizeOf("volume_snapshots_size_used", l, k...)
			ow, _ := f.sizeOf("volume_overwrite_reserve_total", l, k...)
			mx, _ := f.sizeOf("volume_autosize_maximum_size", l, k...)
			sc, _ := f.sizeOf("volume_snapshot_count", l, k...)
			used, uok := f.sizeOf("volume_size_used", l, k...)
			afs, aok := f.sizeOf("volume_size_total", l, k...)
			rec := map[string]any{"name": l["volume"], "uuid": simUUID("vol/" + f.cl + l["svm"] + l["volume"]), "svm": nm(l["svm"]), "aggregates": []any{nm(l["aggr"])},
				"type": l["type"], "style": l["style"], "state": "online", "is_svm_root": false,
				"space":    map[string]any{"size": size, "overwrite_reserve": ow, "snapshot": map[string]any{"reserve_percent": rp, "used": su, "autodelete_enabled": l["snapshot_autodelete"] == "true"}},
				"autosize": map[string]any{"mode": l["autosize_mode"], "maximum": mx}, "snapshot_count": sc, "snapshot_policy": nm(l["snapshot_policy"]),
				"anti_ransomware": map[string]any{"state": l["antiRansomwareState"]}}
			if sp := rec["space"].(map[string]any); uok && aok {
				sp["used"], sp["afs_total"] = used, afs
			}
			if stats {
				rec["statistics"] = statsOf(vc[l["svm"]+"/"+l["volume"]], now, "total_read_ops", "total_write_ops", "total_ops", "read_latency", "write_latency", "average_latency", "bytes_read", "bytes_written")
			}
			recs = append(recs, rec)
		}
	case "/api/storage/disks": // harvest_health.go's disk_labels
		for _, d := range f.find("disk_labels") {
			l := d.l
			bay, _ := strconv.Atoi(l["shelf_bay"])
			state := l["state"]
			if state == "" {
				state = map[bool]string{true: "broken", false: "present"}[l["container_type"] == "broken"]
			}
			rec := map[string]any{"name": l["disk"], "state": state,
				"container_type": l["container_type"], "type": strings.ToLower(l["type"]), "node": nm(l["node"]), "home_node": nm(l["owner_node"]),
				"bay": bay, "shelf": map[string]any{"uid": l["shelf"]}}
			if l["aggr"] != "" {
				rec["aggregates"] = []any{nm(l["aggr"])}
			}
			recs = append(recs, rec)
		}
	case "/api/storage/luns":
		lc := f.counters("lun", now)
		for _, ln := range f.find("lun_labels") {
			l := ln.l
			k := []string{"svm", "volume", "lun"}
			size, _ := f.sizeOf("lun_size", l, k...)
			used, _ := f.sizeOf("lun_size_used", l, k...)
			serial, _ := hex.DecodeString(l["serial_hex"])
			path := "/vol/" + l["volume"] + "/" + l["lun"]
			rec := map[string]any{"name": path, "uuid": simUUID("lun/" + f.cl + l["svm"] + path), "svm": nm(l["svm"]), "os_type": "vmware",
				"serial_number": string(serial), "location": map[string]any{"volume": nm(l["volume"]), "logical_unit": l["lun"]},
				"space": map[string]any{"size": size, "used": used}, "status": map[string]any{"state": l["state"]}}
			if stats {
				rec["statistics"] = statsOf(lc[l["svm"]+"/"+path], now, "read_ops", "write_ops", "", "average_read_latency", "average_write_latency", "", "read_data", "write_data")
			}
			recs = append(recs, rec)
		}
	case "/api/protocols/san/lun-maps":
		for _, m := range f.find("lun_map_labels") {
			var rn []any
			for _, n := range strings.Split(m.l["reporting_nodes"], ",") {
				if n != "" {
					rn = append(rn, nm(n))
				}
			}
			rec := map[string]any{"svm": nm(m.l["svm"]), "lun": nm(m.l["lun"]), "igroup": nm(m.l["igroup"]), "logical_unit_number": 0}
			if !f.old {
				rec["reporting_nodes"] = rn
			}
			recs = append(recs, rec)
		}
	case "/api/protocols/san/igroups":
		for _, g := range f.find("igroup_labels") {
			var ini []any
			for _, i := range strings.Split(g.l["initiator"], ",") {
				ini = append(ini, nm(i))
			}
			recs = append(recs, map[string]any{"name": g.l["igroup"], "svm": nm(g.l["svm"]), "protocol": g.l["protocol"], "os_type": g.l["os_type"],
				"initiators": ini, "connectivity_tracking": map[string]any{"connection_state": g.l["connection_state"]}})
		}
	case "/api/network/fc/interfaces":
		fc := f.counters("fcp_lif", now)
		for _, li := range f.find("fc_lif_labels") {
			l := li.l
			rec := map[string]any{"name": l["lif"], "uuid": simUUID("lif/" + f.cl + l["lif"]), "svm": nm(l["svm"]), "wwpn": l["wwpn"], "state": l["state"],
				"location": map[string]any{"home_node": nm(l["home_node"]), "home_port": nm(l["home_port"]), "node": nm(l["node"]), "port": nm(l["port"])}}
			if stats {
				rec["statistics"] = statsOf(fc[l["svm"]+"/"+l["lif"]], now, "read_ops", "write_ops", "total_ops", "average_read_latency", "average_write_latency", "average_latency", "read_data", "write_data")
			}
			recs = append(recs, rec)
		}
	case "/api/network/fc/ports":
		fp := f.counters("fcp", now)
		rows := f.fcpRows(now)
		for _, id := range sortedKeys(rows) {
			if _, ok := rows[id]["read_data"]; !ok {
				continue // a port with link-error counters only (ontap-deep): not one of the exporter's FC ports
			}
			n, port, _ := strings.Cut(id, "/")
			rec := map[string]any{"name": port, "uuid": simUUID("fcport/" + f.cl + id), "node": nm(n), "state": "online",
				"speed": map[string]any{"configured": "auto", "maximum": "32", "negotiated": 32}}
			if stats {
				c := fp[id]
				rec["statistics"] = map[string]any{"timestamp": now.UTC().Format(time.RFC3339), "status": "ok",
					"throughput_raw": map[string]any{"read": c["read_data"], "write": c["write_data"], "total": c["read_data"] + c["write_data"]}}
			}
			recs = append(recs, rec)
		}
	case "/api/storage/namespaces":
		nc := f.counters("namespace", now)
		for _, n := range f.find("namespace_labels") {
			l := n.l
			size, _ := f.sizeOf("namespace_size", l, "svm", "path")
			used, _ := f.sizeOf("namespace_size_used", l, "svm", "path")
			id, _ := strconv.Atoi(l["nsid"])
			rec := map[string]any{"name": l["path"], "uuid": l["uuid"], "svm": nm(l["svm"]), "os_type": l["os_type"],
				"location":      map[string]any{"volume": nm(l["volume"]), "node": nm(l["node"])},
				"status":        map[string]any{"state": l["state"], "read_only": l["is_read_only"] == "true"},
				"space":         map[string]any{"size": size, "used": used},
				"subsystem_map": map[string]any{"nsid": fmt.Sprintf("%08xh", id), "subsystem": nm(l["subsystem"])}}
			if stats {
				rec["statistics"] = statsOf(nc[l["svm"]+"/"+l["path"]], now, "read_ops", "write_ops", "", "average_read_latency", "average_write_latency", "", "read_data", "write_data")
			}
			recs = append(recs, rec)
		}
	case "/api/snapmirror/relationships":
		for _, s := range f.find("snapmirror_labels") {
			l := s.l
			lag, _ := f.sizeOf("snapmirror_lag_time", l, "relationship_id")
			size, _ := f.sizeOf("snapmirror_last_transfer_size", l, "relationship_id")
			end := now.Add(-time.Duration(lag) * time.Second)
			recs = append(recs, map[string]any{"uuid": l["relationship_id"],
				"source":      map[string]any{"path": l["source_vserver"] + ":" + l["source_volume"], "svm": nm(l["source_vserver"]), "cluster": nm(l["source_cluster"])},
				"destination": map[string]any{"path": l["destination_vserver"] + ":" + l["destination_volume"], "svm": nm(l["destination_vserver"])},
				"policy":      map[string]any{"name": "MirrorAllSnapshots", "type": strings.TrimSuffix(l["policy_type"], "_mirror")},
				"state":       "snapmirrored", "healthy": l["healthy"] == "true", "unhealthy_reason": []any{},
				"lag_time": fmt.Sprintf("PT%dS", int64(lag)), "transfer_schedule": nm(l["schedule"]),
				"transfer": map[string]any{"state": transferState(l["relationship_status"]), "bytes_transferred": size, "end_time": end.UTC().Format(time.RFC3339)}})
		}
	case "/api/storage/qos/workloads":
		for _, v := range f.vols {
			recs = append(recs, map[string]any{"name": f.workload(v), "svm": nm(v.SVM), "volume": v.Name, "workload_class": "autovolume"})
		}
	case "/api/support/ems/events":
		recs = f.ems(q, now)
	default:
		return nil, false
	}
	if recs == nil {
		recs = []any{}
	}
	return recs, true
}

func (f *ontapFake) workload(v SimVol) string {
	return fmt.Sprintf("%s-wid%d", v.Name, 1000+fnvIdx(v.SVM+v.Name, 90000))
}

func (f *ontapFake) nodes() []string {
	set := map[string]bool{}
	for _, v := range f.vols {
		set[v.Node] = true
	}
	for _, l := range f.find("fc_lif_labels") {
		set[l.l["home_node"]] = true
	}
	return sortedKeys(set)
}

// statsOf builds a 9.8 statistics block from cumulative counters.
func statsOf(c map[string]float64, now time.Time, rd, wr, tot, rl, wl, tl, rb, wb string) map[string]any {
	g := func(k string) float64 {
		if k == "" {
			return 0
		}
		return c[k]
	}
	total := g(tot)
	if tot == "" {
		total = g(rd) + g(wr)
	}
	lat := g(tl)
	if tl == "" {
		lat = g(rl) + g(wl)
	}
	return map[string]any{"timestamp": now.UTC().Format(time.RFC3339), "status": "ok",
		"iops_raw":       map[string]any{"read": g(rd), "write": g(wr), "other": 0, "total": total},
		"latency_raw":    map[string]any{"read": g(rl), "write": g(wl), "other": 0, "total": lat},
		"throughput_raw": map[string]any{"read": g(rb), "write": g(wb), "other": 0, "total": g(rb) + g(wb)}}
}

// Counter tables: schema (type, base) per table.
var ontapFakeSchema = map[string][][3]string{
	"lun": {{"read_ops", "rate", ""}, {"write_ops", "rate", ""}, {"read_data", "rate", ""}, {"write_data", "rate", ""},
		{"remote_ops", "rate", ""}, {"queue_full", "rate", ""}, {"write_partial_blocks", "percent", "write_ops"},
		{"average_read_latency", "average", "read_ops"}, {"average_write_latency", "average", "write_ops"}},
	"namespace": {{"read_ops", "rate", ""}, {"write_ops", "rate", ""}, {"read_data", "rate", ""}, {"write_data", "rate", ""},
		{"average_read_latency", "average", "read_ops"}, {"average_write_latency", "average", "write_ops"}},
	"volume": {{"total_ops", "rate", ""}, {"total_read_ops", "rate", ""}, {"total_write_ops", "rate", ""}, {"bytes_read", "rate", ""}, {"bytes_written", "rate", ""},
		{"read_latency", "average", "total_read_ops"}, {"write_latency", "average", "total_write_ops"}, {"average_latency", "average", "total_ops"}},
	"fcp_lif": {{"read_ops", "rate", ""}, {"write_ops", "rate", ""}, {"total_ops", "rate", ""}, {"read_data", "rate", ""}, {"write_data", "rate", ""},
		{"average_latency", "average", "total_ops"}, {"average_read_latency", "average", "read_ops"}, {"average_write_latency", "average", "write_ops"}},
	"fcp": {{"read_data", "rate", ""}, {"write_data", "rate", ""}, {"total_ops", "rate", ""}, {"threshold_full", "rate", ""}, {"link.speed", "string", ""},
		{"invalid.crc", "delta", ""}, {"invalid.transmission_word", "delta", ""}, {"link_failure", "delta", ""}, {"loss_of_sync", "delta", ""}, {"loss_of_signal", "delta", ""}},
	"system:node": {{"cpu_busy", "percent", "cpu_elapsed_time"}, {"average_processor_busy_percent", "percent", "cpu_elapsed_time"},
		{"domain_busy", "percent", "cpu_elapsed_time"}, {"cpu_elapsed_time", "delta", ""}},
	"wafl": {{"cp_count", "delta", ""}, {"cp_phase_times", "percent", "total_cp_msecs"}, {"total_cp_msecs", "delta", ""},
		{"total_cp_util", "percent", "cpu_elapsed_time"}, {"cpu_elapsed_time", "delta", ""}},
	"disk:constituent":   {{"disk_busy_percent", "percent", "base_for_disk_busy"}, {"base_for_disk_busy", "delta", ""}},
	"headroom_aggregate": ontapFakeHeadroomSchema,
	"headroom_cpu":       ontapFakeHeadroomSchema,
	"qos_volume":         {{"ops", "rate", ""}, {"latency", "average", "ops"}},
	"qos_detail_volume":  {{"service_time", "average", "visits"}, {"wait_time", "average", "visits"}, {"visits", "rate", ""}},
}

func (f *ontapFake) serveSchema(w http.ResponseWriter, table string) {
	s, ok := ontapFakeSchema[table]
	if !ok {
		http.Error(w, `{"error":{"message":"Table \"`+table+`\" not found","code":"8585320"}}`, http.StatusNotFound)
		return
	}
	var cs []any
	for _, c := range s {
		x := map[string]any{"name": c[0], "type": c[1], "unit": "none"}
		if strings.HasSuffix(c[0], "latency") {
			x["unit"] = "microsec"
		}
		if c[2] != "" {
			x["denominator"] = nm(c[2])
		}
		cs = append(cs, x)
	}
	writeJSON(w, map[string]any{"name": table, "counter_schemas": cs})
}

// serveRows answers a table's rows with the asked counters.
func (f *ontapFake) serveRows(w http.ResponseWriter, r *http.Request, table string, now time.Time) {
	if _, ok := ontapFakeSchema[table]; !ok {
		http.Error(w, `{"error":{"message":"Table \"`+table+`\" not found","code":"8585320"}}`, http.StatusNotFound)
		return
	}
	want := map[string]bool{}
	for _, n := range strings.Split(r.URL.Query().Get("counters.name"), "|") {
		want[n] = true
	}
	cum := f.counters(table, now)
	props := f.props(table)
	var recs []any
	for _, id := range sortedKeys(cum) {
		var ps []any
		pm := props[id]
		for _, k := range sortedKeys(pm) {
			ps = append(ps, map[string]any{"name": k, "value": pm[k]})
		}
		var cs []any
		arrays := map[string]map[string]any{}
		for _, k := range sortedKeys(cum[id]) {
			v := fakeCounterValue(cum[id][k])
			if name, label, ok := strings.Cut(k, "#"); ok { // an array counter's element
				if !want[name] {
					continue
				}
				a := arrays[name]
				if a == nil {
					a = map[string]any{"name": name, "values": []any{}, "labels": []string{}}
					arrays[name] = a
					cs = append(cs, a)
				}
				a["values"] = append(a["values"].([]any), v)
				a["labels"] = append(a["labels"].([]string), label)
				continue
			}
			if want[k] {
				cs = append(cs, map[string]any{"name": k, "value": v})
			}
		}
		if table == "fcp" && want["link.speed"] {
			cs = append(cs, map[string]any{"name": "link.speed", "value": strconv.Itoa(fakeLinkSpeed)})
		}
		recs = append(recs, map[string]any{"counter_table": nm(table), "id": f.rowID(table, id, pm), "properties": ps, "counters": cs})
	}
	f.page(w, r, recs)
}

// fakeCounterValue: counters are whole numbers as ONTAP gives them, except
// small ones (CP counts, link errors at a fraction a minute), which keep their
// fraction so a 2-minute delta is the exporter's number.
func fakeCounterValue(v float64) any {
	if v >= 1e6 || v == math.Trunc(v) {
		return int64(v)
	}
	return math.Round(v*1e6) / 1e6
}

// fakeLinkSpeed: the fcp table's link.speed (Harvest divides bytes by it).
const fakeLinkSpeed = 32000000

func (f *ontapFake) rowID(table, key string, props map[string]string) string {
	switch table {
	case "lun":
		_, p, _ := strings.Cut(key, "/")
		return p + ":" + simUUID("lun/"+f.cl+key)
	case "qos_volume":
		return props["name"] + ":" + simUUID("wl/"+f.cl+key)
	}
	return key
}

// props: the properties of each row, by row key.
func (f *ontapFake) props(table string) map[string]map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rows[table]
}

// counters advances every cumulative counter to now and returns the table's.
func (f *ontapFake) counters(table string, now time.Time) map[string]map[string]float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := now.Unix()
	if f.cum == nil {
		f.cum = map[string]float64{}
		f.rows = map[string]map[string]map[string]string{}
		f.last = t - 3600 // an hour of history, so the first read is not zero
	}
	for f.last < t {
		next := min(t, (f.last/300+1)*300)
		f.step(f.last, float64(next-f.last))
		f.last = next
	}
	out := map[string]map[string]float64{}
	pre := table + "|"
	for k, v := range f.cum {
		if !strings.HasPrefix(k, pre) {
			continue
		}
		rest := k[len(pre):]
		i := strings.LastIndexByte(rest, '|')
		row, c := rest[:i], rest[i+1:]
		if out[row] == nil {
			out[row] = map[string]float64{}
		}
		out[row][c] = v
	}
	return out
}

// fcpRows lists the fcp ports (node/port).
func (f *ontapFake) fcpRows(now time.Time) map[string]map[string]float64 {
	return f.counters("fcp", now)
}

// step adds dt seconds of the rates at time ts (the exporter's numbers) to the counters.
func (f *ontapFake) step(ts int64, dt float64) {
	rates := map[string][]promLine{}
	capture := func(name string, l map[string]string, v float64) {
		rates[name] = append(rates[name], promLine{name: name, l: l, v: v})
	}
	f.e.harvestPerf(f.vols, ts, capture)
	f.e.ontapDeepPerf(f.idx, f.vols, ts, capture) // inside the node: the same function the exporter serves
	add := func(table, row, c string, v float64) { f.cum[table+"|"+row+"|"+c] += v }
	prop := func(table, row string, kv ...string) {
		if f.rows[table] == nil {
			f.rows[table] = map[string]map[string]string{}
		}
		if f.rows[table][row] != nil {
			return
		}
		m := map[string]string{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		f.rows[table][row] = m
	}
	get := func(name string) map[string]promLine {
		m := map[string]promLine{}
		for _, p := range rates[name] {
			m[lkey(p.l, "svm", "volume", "lun", "namespace", "lif", "node", "port", "aggr", "resource")] = p
		}
		return m
	}
	// LUNs, and their volumes as the sums.
	type volAcc struct{ ops, rops, wops, rlat, wlat, rb, wb float64 }
	va := map[string]*volAcc{}
	rd, wr := get("lun_read_ops"), get("lun_write_ops")
	rl, wl := get("lun_avg_read_latency"), get("lun_avg_write_latency")
	rb, wb := get("lun_read_data"), get("lun_write_data")
	rem, qf, pb := get("lun_remote_ops"), get("lun_queue_full"), get("lun_write_partial_blocks")
	for k, p := range get("lun_total_ops") {
		l := p.l
		path := "/vol/" + l["volume"] + "/" + l["lun"]
		row := l["svm"] + "/" + path
		prop("lun", row, "svm.name", l["svm"], "name", path)
		r, w := rd[k].v, wr[k].v
		add("lun", row, "read_ops", r*dt)
		add("lun", row, "write_ops", w*dt)
		add("lun", row, "read_data", rb[k].v*dt)
		add("lun", row, "write_data", wb[k].v*dt)
		add("lun", row, "remote_ops", rem[k].v*dt)
		add("lun", row, "queue_full", qf[k].v*dt)
		add("lun", row, "write_partial_blocks", pb[k].v/100*w*dt)
		add("lun", row, "average_read_latency", rl[k].v*r*dt)
		add("lun", row, "average_write_latency", wl[k].v*w*dt)
		vk := l["svm"] + "/" + l["volume"]
		a := va[vk]
		if a == nil {
			a = &volAcc{}
			va[vk] = a
		}
		a.rops += r
		a.wops += w
		a.rlat += rl[k].v * r
		a.wlat += wl[k].v * w
		a.rb += rb[k].v
		a.wb += wb[k].v
	}
	vops := get("volume_total_ops")
	for _, v := range f.vols {
		vk := v.SVM + "/" + v.Name
		prop("volume", vk, "name", v.Name, "svm.name", v.SVM, "node.name", v.Node, "parent_aggregate", v.Aggr)
		a := va[vk]
		if a == nil {
			a = &volAcc{}
		}
		// total_ops is the exporter's volume_total_ops (other ops included);
		// average_latency keeps the read/write mean over it.
		tot := a.rops + a.wops
		avg := 0.0
		if tot > 0 {
			avg = (a.rlat + a.wlat) / tot
		}
		if p, ok := vops[lkey(map[string]string{"svm": v.SVM, "volume": v.Name, "node": v.Node, "aggr": v.Aggr}, "svm", "volume", "lun", "namespace", "lif", "node", "port", "aggr", "resource")]; ok {
			tot = p.v
		}
		add("volume", vk, "total_read_ops", a.rops*dt)
		add("volume", vk, "total_write_ops", a.wops*dt)
		add("volume", vk, "total_ops", tot*dt)
		add("volume", vk, "read_latency", a.rlat*dt)
		add("volume", vk, "write_latency", a.wlat*dt)
		add("volume", vk, "average_latency", avg*tot*dt)
		add("volume", vk, "bytes_read", a.rb*dt)
		add("volume", vk, "bytes_written", a.wb*dt)
		// QoS: the workload's operations (at least 100/s so the delay centers show) and its delay centers.
		wl := f.workload(v)
		ops := max(a.rops+a.wops, 100)
		prop("qos_volume", vk, "name", wl)
		add("qos_volume", vk, "ops", ops*dt)
		add("qos_volume", vk, "latency", ops*dt*500)
	}
	for _, p := range rates["qos_detail_volume_resource_latency"] {
		l := p.l
		var vol *SimVol
		for i := range f.vols {
			if f.vols[i].SVM == l["svm"] && f.vols[i].Name == l["volume"] {
				vol = &f.vols[i]
			}
		}
		if vol == nil {
			continue
		}
		a := va[vol.SVM+"/"+vol.Name]
		ops := 100.0
		if a != nil {
			ops = max(a.rops+a.wops, 100)
		}
		res := map[string]string{"disk": "DISK_SSD_" + vol.Aggr + "_" + simUUID("ag/" + vol.Aggr)[:8], "network": "DELAY_CENTER_NETWORK", "cpu_dblade": "CPU_dblade", "cpu_nblade": "CPU_nblade"}[l["resource"]]
		if res == "" {
			res = strings.ToUpper(l["resource"])
		}
		row := vol.Node + ":" + f.workload(*vol) + "." + res
		prop("qos_detail_volume", row)
		add("qos_detail_volume", row, "service_time", p.v*ops*dt*0.8)
		add("qos_detail_volume", row, "wait_time", p.v*ops*dt*0.2)
		add("qos_detail_volume", row, "visits", ops*dt)
	}
	nsr, nsw := get("namespace_read_ops"), get("namespace_write_ops")
	nrl, nwl := get("namespace_avg_read_latency"), get("namespace_avg_write_latency")
	nrb, nwb := get("namespace_read_data"), get("namespace_write_data")
	for k, p := range nsr {
		l := p.l
		row := l["svm"] + "/" + l["path"]
		prop("namespace", row, "svm.name", l["svm"], "name", l["path"])
		r, w := p.v, nsw[k].v
		add("namespace", row, "read_ops", r*dt)
		add("namespace", row, "write_ops", w*dt)
		add("namespace", row, "read_data", nrb[k].v*dt)
		add("namespace", row, "write_data", nwb[k].v*dt)
		add("namespace", row, "average_read_latency", nrl[k].v*r*dt)
		add("namespace", row, "average_write_latency", nwl[k].v*w*dt)
	}
	lr, lw := get("fcp_lif_read_data"), get("fcp_lif_write_data")
	la, lra, lwa := get("fcp_lif_avg_latency"), get("fcp_lif_avg_read_latency"), get("fcp_lif_avg_write_latency")
	for k, p := range get("fcp_lif_total_ops") {
		l := p.l
		row := l["svm"] + "/" + l["lif"]
		prop("fcp_lif", row, "name", l["lif"], "svm.name", l["svm"], "node.name", l["node"], "port.id", l["port"])
		tot := p.v
		rshare := 0.5
		if s := lr[k].v + lw[k].v; s > 0 {
			rshare = lr[k].v / s
		}
		r, w := tot*rshare, tot*(1-rshare)
		add("fcp_lif", row, "total_ops", tot*dt)
		add("fcp_lif", row, "read_ops", r*dt)
		add("fcp_lif", row, "write_ops", w*dt)
		add("fcp_lif", row, "read_data", lr[k].v*dt)
		add("fcp_lif", row, "write_data", lw[k].v*dt)
		add("fcp_lif", row, "average_latency", la[k].v*tot*dt)
		add("fcp_lif", row, "average_read_latency", lra[k].v*r*dt)
		add("fcp_lif", row, "average_write_latency", lwa[k].v*w*dt)
	}
	tf := get("fcp_threshold_full")
	for k, p := range get("fcp_util_percent") {
		l := p.l
		row := l["node"] + "/" + l["port"]
		prop("fcp", row, "name", "port."+l["port"], "node.name", l["node"])
		add("fcp", row, "read_data", p.v*fakeLinkSpeed*dt)
		add("fcp", row, "write_data", p.v*fakeLinkSpeed*0.5*dt)
		add("fcp", row, "total_ops", 1000*dt)
		add("fcp", row, "threshold_full", tf[k].v*dt)
	}
	f.stepHeadroom(rates, dt, add, prop)
	f.stepDeep(rates, dt, add, prop)
}

// stepDeep: the inside-the-node tables (system:node, wafl, disk:constituent,
// the fcp link errors) from the exporter's ontap-deep series (faults_ontap_deep.go).
// Percents advance by value/100 of their base; delta counters by the value
// per minute (Harvest's poll).
func (f *ontapFake) stepDeep(rates map[string][]promLine, dt float64, add func(table, row, c string, v float64), prop func(table, row string, kv ...string)) {
	const us = 1e6 // cpu_elapsed_time and disk busy bases in microseconds
	for _, p := range rates["node_cpu_busy"] {
		n := p.l["node"]
		prop("system:node", n, "node.name", n, "name", n)
		add("system:node", n, "cpu_busy", p.v/100*dt*us)
		add("system:node", n, "cpu_elapsed_time", dt*us)
		prop("wafl", n, "node.name", n, "name", n)
		add("wafl", n, "cpu_elapsed_time", dt*us)
		add("wafl", n, "total_cp_msecs", dt*1000)
	}
	for _, p := range rates["node_avg_processor_busy"] {
		add("system:node", p.l["node"], "average_processor_busy_percent", p.v/100*dt*us)
	}
	for _, p := range rates["node_cpu_domain_busy"] {
		add("system:node", p.l["node"], "domain_busy#"+p.l["metric"], p.v/100*dt*us)
	}
	for _, p := range rates["wafl_cp_count"] {
		add("wafl", p.l["node"], "cp_count#"+p.l["metric"], p.v*dt/60)
	}
	for _, p := range rates["wafl_cp_phase_times"] {
		add("wafl", p.l["node"], "cp_phase_times#"+p.l["metric"], p.v/100*dt*1000)
	}
	for _, p := range rates["wafl_total_cp_util"] {
		add("wafl", p.l["node"], "total_cp_util", p.v/100*dt*us)
	}
	for name, c := range map[string]string{"fcp_invalid_crc": "invalid.crc", "fcp_invalid_transmission_word": "invalid.transmission_word",
		"fcp_link_failure": "link_failure", "fcp_loss_of_sync": "loss_of_sync", "fcp_loss_of_signal": "loss_of_signal"} {
		for _, p := range rates[name] {
			row := p.l["node"] + "/" + p.l["port"]
			prop("fcp", row, "name", "port."+p.l["port"], "node.name", p.l["node"])
			add("fcp", row, c, p.v*dt/60)
		}
	}
	// Disks: fakeDisks per aggregate, the first at the exporter's max, the
	// others at what makes the mean the exporter's aggr_disk_busy.
	mx := map[string]float64{}
	for _, p := range rates["aggr_disk_max_busy"] {
		mx[p.l["aggr"]] = p.v
	}
	for _, p := range rates["aggr_disk_busy"] {
		ag, node := p.l["aggr"], p.l["node"]
		hi := mx[ag]
		rest := (p.v*fakeDisks - hi) / (fakeDisks - 1)
		for d := 0; d < fakeDisks; d++ {
			busy := rest
			if d == 0 {
				busy = hi
			}
			row := fmt.Sprintf("%s:1.%d.%d.P3:%s", node, fnvIdx(ag, 4), d, simUUID("disk/" + f.cl + ag + fmt.Sprint(d))[:8])
			prop("disk:constituent", row, "name", fmt.Sprintf("1.%d.%d.P3", fnvIdx(ag, 4), d), "node.name", node, "raid_group", "/"+ag+"/plex0/rg0", "raid.type", "raid_dp")
			add("disk:constituent", row, "disk_busy_percent", busy/100*dt*us)
			add("disk:constituent", row, "base_for_disk_busy", dt*us)
		}
	}
}

// transferState: a relationship the exporter shows transferring
// (ontap-deep-snapmirror-transfer) is transferring; the others ended well.
func transferState(status string) string {
	if status == "transferring" {
		return status
	}
	return "success"
}

// fakeDisks: disks (partitions) per aggregate in the disk:constituent table.
const fakeDisks = 8

var emsQueryRE = regexp.MustCompile(`^[<>]=?`)

// ems answers the EMS events the exporter shows as raised (value 1), at the
// start of the current hour; a cleared LUN.offline also has its LUN.online.
func (f *ontapFake) ems(q url.Values, now time.Time) []any {
	from := time.Time{}
	if t := q.Get("time"); t != "" {
		from, _ = time.Parse(time.RFC3339, emsQueryRE.ReplaceAllString(t, ""))
	}
	names := strings.Split(q.Get("message.name"), "|")
	match := func(n string) bool {
		if q.Get("message.name") == "" {
			return true
		}
		for _, pat := range names {
			if ok, _ := path.Match(pat, n); ok {
				return true
			}
		}
		return false
	}
	hour := now.Truncate(time.Hour)
	var lines []promLine
	harvestEMS(f.idx, now.Unix(), func(name string, l map[string]string, v float64) {
		lines = append(lines, promLine{name: name, l: l, v: v})
	})
	type ev struct {
		t    time.Time
		name string
		rec  map[string]any
	}
	var evs []ev
	mk := func(t time.Time, name string, l map[string]string) {
		var params []any
		for _, k := range sortedKeys(l) {
			pn := k
			switch k {
			case "datacenter", "cluster", "message", "severity", "node":
				continue
			case "svm":
				pn = "vserver_name"
			case "volume":
				pn = "volume_name"
			}
			params = append(params, map[string]any{"name": pn, "value": l[k]})
		}
		evs = append(evs, ev{t, name, map[string]any{"time": t.UTC().Format(time.RFC3339), "node": nm(l["node"]),
			"message": map[string]any{"name": name, "severity": l["severity"]}, "parameters": params}})
	}
	for _, p := range lines {
		switch {
		case p.v >= 0.5:
			mk(hour, p.l["message"], p.l)
		case p.l["message"] == "LUN.offline":
			mk(hour, "LUN.offline", p.l)
			mk(hour.Add(10*time.Minute), "LUN.online", p.l)
		}
	}
	sort.Slice(evs, func(i, j int) bool { return evs[i].t.Before(evs[j].t) })
	var out []any
	for _, e := range evs {
		if e.t.After(from) && !e.t.After(now) && match(e.name) {
			out = append(out, e.rec)
		}
	}
	return out
}

var _ = json.Marshal

// ontapFakeHeadroomSchema: the headroom_cpu and headroom_aggregate counters
// as ONTAP describes them (ontap-metrics.md): averages over current_ops and
// optimal_point.samples, the EWMAs raw arrays.
var ontapFakeHeadroomSchema = [][3]string{{"current_utilization", "percent", "current_utilization_denominator"}, {"current_utilization_denominator", "delta", ""},
	{"current_ops", "rate", ""}, {"current_latency", "average", "current_ops"},
	{"optimal_point.utilization", "average", "optimal_point.samples"}, {"optimal_point.latency", "average", "optimal_point.samples"},
	{"optimal_point.confidence_factor", "average", "optimal_point.samples"}, {"optimal_point.samples", "delta", ""},
	{"ewma.hourly", "raw", ""}, {"ewma.daily", "raw", ""}}

// stepHeadroom: the headroom tables from the exporter's headroom series
// (faults_ontap_headroom.go). One optimal-point sample a minute.
func (f *ontapFake) stepHeadroom(rates map[string][]promLine, dt float64, add func(table, row, c string, v float64), prop func(table, row string, kv ...string)) {
	const ops = 1000.0 // current_ops: the base of current_latency
	for _, fam := range []string{"cpu", "aggr"} {
		table, pre := "headroom_cpu", "headroom_cpu_"
		row := func(l map[string]string) string { return l["node"] }
		if fam == "aggr" {
			table, pre = "headroom_aggregate", "headroom_aggr_"
			row = func(l map[string]string) string {
				return "DISK_SSD_" + l["aggr"] + "_" + simUUID("ag/" + l["aggr"])[:8]
			}
		}
		for _, p := range rates[pre+"current_utilization"] {
			r := row(p.l)
			prop(table, r, "name", r, "node.name", p.l["node"])
			add(table, r, "current_utilization", p.v/100*dt*1e6)
			add(table, r, "current_utilization_denominator", dt*1e6)
			add(table, r, "current_ops", ops*dt)
			add(table, r, "optimal_point.samples", dt/60)
		}
		for name, c := range map[string]string{"current_latency": "current_latency", "optimal_point_utilization": "optimal_point.utilization",
			"optimal_point_latency": "optimal_point.latency", "optimal_point_confidence_factor": "optimal_point.confidence_factor"} {
			for _, p := range rates[pre+name] {
				base := dt / 60
				if c == "current_latency" {
					base = ops * dt
				}
				add(table, row(p.l), c, p.v*base)
			}
		}
		for name, c := range map[string]string{"ewma_hourly": "ewma.hourly", "ewma_daily": "ewma.daily"} {
			for _, p := range rates[pre+name] {
				f.cum[table+"|"+row(p.l)+"|"+c+"#"+p.l["metric"]] = p.v
			}
		}
	}
}
