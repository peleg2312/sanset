package ontaprest

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// SourceLabel marks every series this reader writes, so the query layer
// tells them from Harvest's (metrics/netappdirect.go).
const SourceLabel = "sanset_source"

// emitter builds Harvest-shaped samples of one cluster.
type emitter struct {
	cluster, dc, instance string
	at                    time.Time
	out                   []metrics.Sample
}

func (e *emitter) add(name string, v float64, kv ...string) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return
	}
	ls := make([]metrics.Label, 0, len(kv)/2+4)
	ls = append(ls, metrics.L("cluster", e.cluster), metrics.L("datacenter", e.dc), metrics.L(SourceLabel, Source), metrics.L("instance", e.instance))
	for i := 0; i+1 < len(kv); i += 2 {
		ls = append(ls, metrics.L(kv[i], kv[i+1]))
	}
	e.out = append(e.out, metrics.NewSample(name, v, e.at, ls...))
}

func f64(p *float64) (float64, bool) {
	if p == nil {
		return 0, false
	}
	return *p, true
}

// inventorySamples are the label and size series Harvest's Rest collector
// exports for the inventory (state: re-emitted until the next read).
func inventorySamples(inv *Inventory, dc, instance, prefer string, at time.Time) []metrics.Sample {
	e := &emitter{cluster: inv.Cluster, dc: dc, instance: instance, at: at}
	// The marker the query layer reads to know this cluster is read directly
	// (metrics/netappdirect.go), with the preference when Harvest has it too.
	e.add("sanset_ontap_direct_info", 1, "version", inv.Version, "prefer", cmpOr(prefer, "direct"), "kinds", cmpOr(inv.Kinds, KindsFull))
	for _, n := range inv.Nodes {
		partner := ""
		if len(n.HA.Partners) > 0 {
			partner = n.HA.Partners[0].Name
		}
		e.add("node_labels", 1, "node", n.Name, "version", n.Version.Full, "model", n.Model, "serial", n.SerialNumber, "state", n.State, "ha_partner", partner)
	}
	raidStatus := aggrRAIDStatus(inv.Disks)
	for _, a := range inv.Aggrs {
		node := cmpOr(a.HomeNode.Name, a.Node.Name)
		if v, ok := f64(a.Space.BlockStorage.Used); ok {
			e.add("aggr_space_used", v, "node", node, "aggr", a.Name)
		}
		if v, ok := f64(a.Space.BlockStorage.Size); ok {
			e.add("aggr_space_total", v, "node", node, "aggr", a.Name)
		}
		if v, ok := f64(a.Space.BlockStorage.Available); ok {
			e.add("aggr_space_available", v, "node", node, "aggr", a.Name)
		}
		e.add("aggr_labels", 1, "node", node, "aggr", a.Name, "state", a.State, "type", a.BlockStorage.Primary.DiskType,
			"raid_type", a.BlockStorage.Primary.RaidType, "raid_status", raidStatus[a.Name])
	}
	diskLabelSamples(e, inv.Disks)
	for _, v := range inv.Volumes {
		if v.Style == "flexgroup_constituent" {
			continue
		}
		aggr := ""
		if len(v.Aggregates) > 0 {
			aggr = v.Aggregates[0].Name
		}
		style := cmpOr(v.Style, "flexvol")
		node := inv.volNode[[2]string{v.SVM.Name, v.Name}]
		vl := []string{"svm", v.SVM.Name, "volume", v.Name, "aggr", aggr, "node", node, "style", style}
		num := func(name string, p *float64) {
			if x, ok := f64(p); ok {
				e.add(name, x, vl...)
			}
		}
		num("volume_size", v.Space.Size)
		num("volume_size_used", v.Space.Used)
		num("volume_size_total", v.Space.AfsTotal)
		num("volume_size_available", v.Space.Available)
		num("volume_snapshot_reserve_percent", v.Space.Snapshot.ReservePercent)
		num("volume_snapshots_size_used", v.Space.Snapshot.Used)
		num("volume_overwrite_reserve_total", v.Space.OverwriteReserve)
		num("volume_autosize_maximum_size", v.Autosize.Maximum)
		num("volume_snapshot_count", v.SnapshotCount)
		autodel := ""
		if v.Space.Snapshot.AutodeleteOn != nil {
			autodel = strconv.FormatBool(*v.Space.Snapshot.AutodeleteOn)
		}
		ll := append(append([]string{}, vl...), "type", v.Type, "autosize_mode", v.Autosize.Mode, "snapshot_policy", v.SnapshotPolicy.Name,
			"snapshot_autodelete", autodel, "antiRansomwareState", v.AntiRansomware.State, "state", v.State, "space_guarantee", v.Guarantee.Type)
		e.add("volume_labels", 1, ll...)
	}
	for _, l := range inv.LUNs {
		vol, qt, name := lunParts(l.Name)
		vol = cmpOr(l.Location.Volume.Name, vol)
		qt = cmpOr(l.Location.Qtree.Name, qt)
		name = cmpOr(l.Location.LogicalUnit, name)
		node := inv.volNode[[2]string{l.SVM.Name, vol}]
		lb := []string{"svm", l.SVM.Name, "volume", vol, "lun", name, "node", node, "qtree", qt}
		if x, ok := f64(l.Space.Size); ok {
			e.add("lun_size", x, lb...)
		}
		if x, ok := f64(l.Space.Used); ok {
			e.add("lun_size_used", x, lb...)
		}
		reserve := ""
		if l.Space.Guarantee.Requested != nil {
			reserve = strconv.FormatBool(*l.Space.Guarantee.Requested)
		}
		e.add("lun_labels", 1, append(lb, "serial_hex", serialHex(l.Serial), "state", l.Status.State, "space_reserve", reserve)...)
	}
	for _, m := range inv.LunMaps {
		nodes := make([]string, 0, len(m.ReportingNodes))
		for _, n := range m.ReportingNodes {
			nodes = append(nodes, n.Name)
		}
		e.add("lun_map_labels", 1, "svm", m.SVM.Name, "lun", m.LUN.Name, "igroup", m.Igroup.Name, "reporting_nodes", strings.Join(nodes, ","))
	}
	for _, g := range inv.Igroups {
		ini := make([]string, 0, len(g.Initiators))
		for _, i := range g.Initiators {
			ini = append(ini, i.Name)
		}
		e.add("igroup_labels", 1, "svm", g.SVM.Name, "igroup", g.Name, "protocol", g.Protocol, "os_type", g.OSType,
			"initiator", strings.Join(ini, ","), "connection_state", g.Connectivity.State)
	}
	for _, f := range inv.LIFs {
		e.add("fc_lif_labels", 1, "svm", f.SVM.Name, "lif", f.Name, "wwpn", f.WWPN, "home_node", f.Location.HomeNode.Name,
			"home_port", f.Location.HomePort.Name, "node", cmpOr(f.Location.Node.Name, f.Location.HomeNode.Name),
			"port", cmpOr(f.Location.Port.Name, f.Location.HomePort.Name), "state", f.State)
	}
	for _, n := range inv.Namespaces {
		vol := n.Location.Volume.Name
		if vol == "" {
			vol, _, _ = lunParts(n.Name)
		}
		node := cmpOr(n.Location.Node.Name, inv.volNode[[2]string{n.SVM.Name, vol}])
		ro := ""
		if n.Status.ReadOnly != nil {
			ro = strconv.FormatBool(*n.Status.ReadOnly)
		}
		l := []string{"svm", n.SVM.Name, "volume", vol, "path", n.Name, "uuid", n.UUID, "node", node, "nsid", nsid(n.SubsystemMap.NSID),
			"subsystem", n.SubsystemMap.Subsystem.Name, "os_type", n.OSType, "state", n.Status.State, "is_read_only", ro}
		if x, ok := f64(n.Space.Size); ok {
			e.add("namespace_size", x, l...)
		}
		if x, ok := f64(n.Space.Used); ok {
			e.add("namespace_size_used", x, l...)
		}
		e.add("namespace_labels", 1, l...)
	}
	for _, m := range inv.Mirrors {
		ssvm, svol := splitPath(m.Source.Path)
		dsvm, dvol := splitPath(m.Destination.Path)
		healthy := ""
		if m.Healthy != nil {
			healthy = strconv.FormatBool(*m.Healthy)
		}
		var why []string
		for _, u := range m.UnhealthyReason {
			why = append(why, u.Message)
		}
		status := "idle"
		if s := strings.ToLower(m.Transfer.State); s == "transferring" || s == "queued" || s == "finalizing" || s == "preparing" {
			status = s
		}
		ptype := m.Policy.Type
		if ptype == "async" {
			ptype = "async_mirror" // the private CLI's word, as Harvest exports it
		} else if ptype == "sync" {
			ptype = "sync_mirror"
		}
		e.add("snapmirror_labels", 1, "relationship_id", m.UUID, "source_cluster", cmpOr(m.Source.Cluster.Name, inv.Cluster),
			"source_vserver", cmpOr(m.Source.SVM.Name, ssvm), "source_volume", svol, "destination_vserver", cmpOr(m.Destination.SVM.Name, dsvm),
			"destination_volume", dvol, "schedule", m.Schedule.Name, "policy_type", ptype, "relationship_status", status,
			"healthy", healthy, "unhealthy_reason", strings.Join(why, "; "))
		ml := []string{"relationship_id", m.UUID, "destination_vserver", cmpOr(m.Destination.SVM.Name, dsvm), "destination_volume", dvol}
		if lag, ok := isoDuration(m.LagTime); ok {
			e.add("snapmirror_lag_time", lag, ml...)
		}
		if b, ok := f64(m.Transfer.BytesTransferred); ok {
			e.add("snapmirror_last_transfer_size", b, ml...)
		}
		if t, err := time.Parse(time.RFC3339, m.Transfer.EndTime); err == nil {
			e.add("snapmirror_last_transfer_end_timestamp", float64(t.Unix()), ml...)
		}
	}
	return e.out
}

// nsid: ONTAP REST gives "00000001h" (hex); Harvest's label is that text.
// A plain number stays as it is.
func nsid(s string) string {
	t := strings.TrimSuffix(strings.ToLower(s), "h")
	if t != s && t != "" {
		if n, err := strconv.ParseUint(t, 16, 32); err == nil {
			return strconv.FormatUint(n, 10)
		}
	}
	return s
}

// splitPath splits "svm:volume" (a SnapMirror endpoint).
func splitPath(p string) (svm, vol string) {
	if i := strings.Index(p, ":"); i >= 0 {
		return p[:i], p[i+1:]
	}
	return "", p
}

// perfInput is one cycle's cooked numbers per table, by row id, with rows.
type perfInput struct {
	vals map[string]map[string]map[string]float64 // table -> row id -> counter -> value
	rows map[string]map[string]*row
	at   map[string]time.Time
}

// perfSamples are the RestPerf series Harvest exports, from cooked rows.
func perfSamples(inv *Inventory, in perfInput, dc, instance string) []metrics.Sample {
	var out []metrics.Sample
	emit := func(table string, f func(e *emitter, r *row, v map[string]float64)) {
		e := &emitter{cluster: inv.Cluster, dc: dc, instance: instance, at: in.at[table]}
		ids := sortedKeys(in.vals[table])
		for _, id := range ids {
			r := in.rows[table][id]
			if r == nil || r.Partial {
				continue
			}
			f(e, r, in.vals[table][id])
		}
		out = append(out, e.out...)
	}
	put := func(e *emitter, name string, v map[string]float64, k string, lb []string) {
		if x, ok := v[k]; ok {
			e.add(name, x, lb...)
		}
	}
	emit("lun", func(e *emitter, r *row, v map[string]float64) {
		vol, _, name := lunParts(lunPathOf(r))
		if vol == "" {
			vol = r.Props["volume"]
		}
		svm := r.Props["svm.name"]
		lb := []string{"svm", svm, "volume", vol, "lun", name, "node", inv.volNode[[2]string{svm, vol}]}
		put(e, "lun_avg_read_latency", v, "average_read_latency", lb)
		put(e, "lun_avg_write_latency", v, "average_write_latency", lb)
		put(e, "lun_read_ops", v, "read_ops", lb)
		put(e, "lun_write_ops", v, "write_ops", lb)
		put(e, "lun_read_data", v, "read_data", lb)
		put(e, "lun_write_data", v, "write_data", lb)
		put(e, "lun_remote_ops", v, "remote_ops", lb)
		put(e, "lun_queue_full", v, "queue_full", lb)
		put(e, "lun_write_partial_blocks", v, "write_partial_blocks", lb)
		r1, ok1 := v["read_ops"]
		w1, ok2 := v["write_ops"]
		if ok1 && ok2 {
			e.add("lun_total_ops", r1+w1, lb...)
		}
		if rd, ok := v["read_data"]; ok {
			if wd, ok := v["write_data"]; ok {
				e.add("lun_total_data", rd+wd, lb...)
			}
		}
	})
	emit("namespace", func(e *emitter, r *row, v map[string]float64) {
		path := cmpOr(r.Props["name"], r.ID)
		vol, _, name := lunParts(path)
		if vol == "" {
			vol = r.Props["volume"]
		}
		lb := []string{"svm", r.Props["svm.name"], "volume", vol, "namespace", name, "path", path}
		put(e, "namespace_avg_read_latency", v, "average_read_latency", lb)
		put(e, "namespace_avg_write_latency", v, "average_write_latency", lb)
		put(e, "namespace_read_ops", v, "read_ops", lb)
		put(e, "namespace_write_ops", v, "write_ops", lb)
		put(e, "namespace_read_data", v, "read_data", lb)
		put(e, "namespace_write_data", v, "write_data", lb)
	})
	volAggr := map[[2]string]string{}
	for _, v := range inv.Volumes {
		if len(v.Aggregates) > 0 {
			volAggr[[2]string{v.SVM.Name, v.Name}] = v.Aggregates[0].Name
		}
	}
	emit("volume", func(e *emitter, r *row, v map[string]float64) {
		svm, vol := r.Props["svm.name"], cmpOr(r.Props["name"], r.Props["volume"])
		if vol == "" || constituentRE.MatchString(vol) {
			return // FlexGroup constituents: Harvest leaves them out too
		}
		k := [2]string{svm, vol}
		lb := []string{"svm", svm, "volume", vol, "node", cmpOr(inv.volNode[k], r.Props["node.name"]), "aggr", cmpOr(volAggr[k], r.Props["parent_aggregate"]), "style", "flexvol"}
		put(e, "volume_total_ops", v, "total_ops", lb)
		put(e, "volume_read_ops", v, "total_read_ops", lb)
		put(e, "volume_write_ops", v, "total_write_ops", lb)
		put(e, "volume_read_latency", v, "read_latency", lb)
		put(e, "volume_write_latency", v, "write_latency", lb)
		put(e, "volume_avg_latency", v, "average_latency", lb)
		put(e, "volume_read_data", v, "bytes_read", lb)
		put(e, "volume_write_data", v, "bytes_written", lb)
		// statistics fallback names
		put(e, "volume_read_ops", v, "read_ops", lb)
		put(e, "volume_write_ops", v, "write_ops", lb)
		put(e, "volume_read_latency", v, "average_read_latency", lb)
		put(e, "volume_write_latency", v, "average_write_latency", lb)
		put(e, "volume_read_data", v, "read_data", lb)
		put(e, "volume_write_data", v, "write_data", lb)
	})
	emit("fcp_lif", func(e *emitter, r *row, v map[string]float64) {
		port := strings.TrimPrefix(cmpOr(r.Props["port.id"], r.Props["port"]), "port.")
		lb := []string{"svm", r.Props["svm.name"], "lif", cmpOr(r.Props["name"], r.ID), "node", r.Props["node.name"], "port", port}
		put(e, "fcp_lif_avg_latency", v, "average_latency", lb)
		put(e, "fcp_lif_avg_read_latency", v, "average_read_latency", lb)
		put(e, "fcp_lif_avg_write_latency", v, "average_write_latency", lb)
		put(e, "fcp_lif_read_data", v, "read_data", lb)
		put(e, "fcp_lif_write_data", v, "write_data", lb)
		put(e, "fcp_lif_read_ops", v, "read_ops", lb)
		put(e, "fcp_lif_write_ops", v, "write_ops", lb)
		put(e, "fcp_lif_total_ops", v, "total_ops", lb)
	})
	emit("fcp", func(e *emitter, r *row, v map[string]float64) {
		port := strings.TrimPrefix(cmpOr(r.Props["name"], r.ID), "port.")
		lb := []string{"node", r.Props["node.name"], "port", port}
		put(e, "fcp_read_data", v, "read_data", lb)
		put(e, "fcp_write_data", v, "write_data", lb)
		put(e, "fcp_threshold_full", v, "threshold_full", lb)
		put(e, "fcp_total_ops", v, "total_ops", lb)
		// Link errors (Harvest fcp.yaml; delta per minute, cook).
		put(e, "fcp_invalid_crc", v, "invalid.crc", lb)
		put(e, "fcp_invalid_transmission_word", v, "invalid.transmission_word", lb)
		put(e, "fcp_link_failure", v, "link_failure", lb)
		put(e, "fcp_loss_of_sync", v, "loss_of_sync", lb)
		put(e, "fcp_loss_of_signal", v, "loss_of_signal", lb)
		// Harvest's Fcp plugin: read and write percent are the bytes over
		// link.speed; util is the larger.
		speed, err := strconv.ParseFloat(strings.TrimSpace(r.Strs["link.speed"]), 64)
		if s, ok := r.Vals["link.speed"]; ok && err != nil {
			speed, err = s, nil
		}
		if err != nil || speed <= 0 {
			return
		}
		rd, ok1 := v["read_data"]
		wr, ok2 := v["write_data"]
		if ok1 {
			e.add("fcp_read_percent", rd/speed, lb...)
		}
		if ok2 {
			e.add("fcp_write_percent", wr/speed, lb...)
		}
		if ok1 || ok2 {
			e.add("fcp_util_percent", math.Max(rd, wr)/speed, lb...)
		}
	})
	emit("system:node", func(e *emitter, r *row, v map[string]float64) {
		lb := []string{"node", cmpOr(r.Props["node.name"], r.Props["name"])}
		put(e, "node_cpu_busy", v, "cpu_busy", lb)
		put(e, "node_avg_processor_busy", v, "average_processor_busy_percent", lb)
		arrayPut(e, "node_cpu_domain_busy", v, "domain_busy", lb)
	})
	emit("wafl", func(e *emitter, r *row, v map[string]float64) {
		lb := []string{"node", cmpOr(r.Props["node.name"], r.Props["name"])}
		arrayPut(e, "wafl_cp_count", v, "cp_count", lb)
		arrayPut(e, "wafl_cp_phase_times", v, "cp_phase_times", lb)
		put(e, "wafl_total_cp_util", v, "total_cp_util", lb)
	})
	out = append(out, diskSamples(inv, in, dc, instance)...)
	emit("headroom_aggregate", func(e *emitter, r *row, v map[string]float64) {
		name := cmpOr(r.Props["name"], r.ID)
		aggr := name
		// DISK_SSD_<aggr>_<uuid>: Harvest's Headroom plugin takes the middle.
		if p := strings.Split(name, "_"); len(p) >= 3 {
			aggr = strings.Join(p[2:len(p)-1], "_")
		}
		lb := []string{"node", r.Props["node.name"], "aggr", aggr}
		if p := strings.Split(name, "_"); len(p) >= 3 {
			lb = append(lb, "disk_type", p[1])
		}
		headroomPut(e, "headroom_aggr_", v, lb)
	})
	emit("headroom_cpu", func(e *emitter, r *row, v map[string]float64) {
		lb := []string{"node", cmpOr(r.Props["node.name"], r.Props["name"])}
		headroomPut(e, "headroom_cpu_", v, lb)
	})
	return out
}

// arrayPut writes each element of an array counter as name{metric=<label>}.
func arrayPut(e *emitter, name string, v map[string]float64, counter string, lb []string) {
	pre := counter + arraySep
	for _, k := range sortedKeys(v) {
		if m, ok := strings.CutPrefix(k, pre); ok {
			e.add(name, v[k], append(slices.Clone(lb), "metric", m)...)
		}
	}
}

// diskSamples: Harvest's Disk template exports no per-disk series
// (export_data: false), only its Aggregator's mean (aggr_disk_busy) and its
// Max plugin's maximum (aggr_disk_max_busy) of disk_busy_percent per
// aggregate, named from raid_group "/<aggr>/<plex>/<rg>" (LabelAgent split).
// Spares and unassigned partitions (no raid group) count nowhere.
func diskSamples(inv *Inventory, in perfInput, dc, instance string) []metrics.Sample {
	type acc struct {
		node     string
		sum, max float64
		n        int
	}
	by := map[string]*acc{}
	for id, v := range in.vals["disk:constituent"] {
		r := in.rows["disk:constituent"][id]
		b, ok := v["disk_busy_percent"]
		if r == nil || r.Partial || !ok {
			continue
		}
		p := strings.Split(r.Props["raid_group"], "/")
		if len(p) < 2 || p[1] == "" {
			continue
		}
		a := by[p[1]]
		if a == nil {
			a = &acc{node: cmpOr(inv.aggrNode[p[1]], r.Props["node.name"]), max: b}
			by[p[1]] = a
		}
		a.sum += b
		a.n++
		a.max = math.Max(a.max, b)
	}
	e := &emitter{cluster: inv.Cluster, dc: dc, instance: instance, at: in.at["disk:constituent"]}
	for _, ag := range sortedKeys(by) {
		a := by[ag]
		e.add("aggr_disk_busy", a.sum/float64(a.n), "node", a.node, "aggr", ag)
		e.add("aggr_disk_max_busy", a.max, "node", a.node, "aggr", ag)
	}
	return e.out
}

// constituentRE: a FlexGroup constituent volume (<name>__0001).
var constituentRE = regexp.MustCompile(`__\d{4}$`)

// lunPathOf finds the LUN path in a lun table row: its id is
// "/vol/<volume>/<lun>:<uuid>" (or "<svm>:/vol/..."), its name property the path.
func lunPathOf(r *row) string {
	if n := r.Props["name"]; strings.HasPrefix(n, "/vol/") {
		return n
	}
	id := r.ID
	if i := strings.Index(id, "/vol/"); i >= 0 {
		id = id[i:]
		if j := strings.Index(id, ":"); j >= 0 {
			id = id[:j]
		}
		return id
	}
	if n := r.Props["name"]; n != "" {
		return "/vol/" + r.Props["volume"] + "/" + n
	}
	return id
}

// resourceName maps an ONTAP delay center to the resource label SANset's
// diagnosis reads (internal/api/diagnose_platforms.go delayCenter).
func resourceName(r string) string {
	u := strings.ToUpper(r)
	switch {
	case strings.HasPrefix(u, "DISK_"):
		return "disk"
	case u == "CPU_DBLADE" || strings.HasPrefix(u, "CPU_DBLADE"):
		return "cpu_dblade"
	case u == "CPU_NBLADE" || strings.HasPrefix(u, "CPU_NBLADE"):
		return "cpu_nblade"
	}
	return strings.ToLower(strings.TrimPrefix(u, "DELAY_CENTER_"))
}

// qosSamples: per volume, the latency spent in each delay center:
// (service + wait time) over the workload's operations, in microseconds
// (Harvest's qos_detail_volume_resource_latency).
func qosSamples(inv *Inventory, ops map[string]float64, opsDt float64, detail map[string]map[string]float64, at time.Time, dc, instance string) []metrics.Sample {
	e := &emitter{cluster: inv.Cluster, dc: dc, instance: instance, at: at}
	wls := make([]string, 0, len(detail))
	for w := range detail {
		wls = append(wls, w)
	}
	sort.Strings(wls)
	for _, w := range wls {
		wl, ok := inv.Workloads[w]
		if !ok {
			continue
		}
		n, ok := ops[w]
		if !ok {
			continue
		}
		res := detail[w]
		for _, rs := range sortedKeys(res) {
			v := 0.0
			if n >= latencyIOReqd*opsDt && n > 0 {
				v = res[rs] / n
			}
			e.add("qos_detail_volume_resource_latency", v, "svm", wl.SVM.Name, "volume", wl.Volume, "resource", rs)
		}
	}
	return e.out
}

var _ = fmt.Sprint

// headroomPut writes a headroom row as Harvest's resource_headroom_*
// templates name it (latencies in µs, the EWMAs as name{metric=<label>}).
func headroomPut(e *emitter, pre string, v map[string]float64, lb []string) {
	put := func(e *emitter, name string, v map[string]float64, k string, lb []string) {
		if x, ok := v[k]; ok {
			e.add(name, x, lb...)
		}
	}
	put(e, pre+"current_utilization", v, "current_utilization", lb)
	put(e, pre+"current_latency", v, "current_latency", lb)
	put(e, pre+"optimal_point_utilization", v, "optimal_point.utilization", lb)
	put(e, pre+"optimal_point_latency", v, "optimal_point.latency", lb)
	put(e, pre+"optimal_point_confidence_factor", v, "optimal_point.confidence_factor", lb)
	arrayPut(e, pre+"ewma_hourly", v, "ewma.hourly", lb)
	arrayPut(e, pre+"ewma_daily", v, "ewma.daily", lb)
}

// aggrRAIDStatus is each aggregate's RAID state from its disks: "reconstructing"
// when one of its disks is, else "normal". Nil disks (not read): none, so
// aggr_labels carries no raid_status and the page says "not read".
func aggrRAIDStatus(disks []diskRec) map[string]string {
	if disks == nil {
		return nil
	}
	out := map[string]string{}
	for _, d := range disks {
		for _, a := range d.Aggregates {
			if strings.EqualFold(d.State, "reconstructing") {
				out[a.Name] = "reconstructing"
			} else if out[a.Name] == "" {
				out[a.Name] = "normal"
			}
		}
	}
	return out
}

// diskLabelSamples are Harvest's disk_labels (Rest Disk template) plus the
// disk's state and first aggregate, which stock Harvest does not export.
func diskLabelSamples(e *emitter, disks []diskRec) {
	for _, d := range disks {
		aggr := ""
		if len(d.Aggregates) > 0 {
			aggr = d.Aggregates[0].Name
		}
		bay := ""
		if d.Bay != nil {
			bay = strconv.Itoa(*d.Bay)
		}
		node := cmpOr(d.Node.Name, d.HomeNode.Name)
		e.add("disk_labels", 1, "disk", d.Name, "node", node, "owner_node", cmpOr(d.HomeNode.Name, node), "container_type", d.ContainerType,
			"type", strings.ToUpper(d.Type), "state", d.State, "aggr", aggr, "shelf", d.Shelf.UID, "shelf_bay", bay)
	}
}
