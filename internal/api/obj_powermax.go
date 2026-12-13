package api

// PowerMax object pages: storage group, SRP, FE director, FE port
// (docs/objects.md). Numbers from the Unisphere collector; inventory
// (devices, masking, logins) from the topology snapshot.

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/events"
	"github.com/peleg2312/sanset/internal/topology"
)

func init() {
	regObj("pmax-sg", dellObj(objPmaxSG))
	regObj("pmax-srp", dellObj(objPmaxSRP))
	regObj("pmax-director", dellObj(objPmaxDirector))
	regObj("pmax-port", dellObj(objPmaxPort))
}

const pmaxPlat = "powermax"

// pmaxSRPs are the array's SRPs that have capacity numbers.
func (s *Server) pmaxSRPs(ctx context.Context, a string) []string {
	m := s.instantBy(ctx, "max by (srp) (last_over_time(sanset_powermax_srp_capacity_bytes{array="+promQ(a)+"}[3h]))", "srp")
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// pmaxUp is the breadcrumb array › SRP (when the array has one).
// pmaxUp is the way up from an object of array a: the array ("PowerMax"
// with its serial, not "PowerMax PowerMax <serial>"). Ports, directors and
// masking sit on the array itself; only a storage group (pmaxUpSRP) has its
// pool above it.
func (s *Server) pmaxUp(ctx context.Context, a string) []ObjLink {
	return []ObjLink{{Kind: "PowerMax", Name: a, Href: arrHref(pmaxPlat, a)}}
}

// pmaxUpSRP is pmaxUp with the array's pool, where it has one.
func (s *Server) pmaxUpSRP(ctx context.Context, a string) []ObjLink {
	up := s.pmaxUp(ctx, a)
	if srps := s.pmaxSRPs(ctx, a); len(srps) == 1 {
		up = append(up, ObjLink{Kind: "SRP", Name: srps[0], Href: objHref("pmax-srp", "array", a, "srp", srps[0])})
	}
	return up
}

func objPmaxSG(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	a, sg := q.Get("array"), q.Get("sg")
	if a == "" || sg == "" {
		return nil, objBad("array and sg are needed")
	}
	devs, err := t.Rows(ctx, `SELECT v.dev_id, COALESCE(v.name,'') AS name, COALESCE(l.naa, v.naa, '') AS naa, COALESCE(v.size_bytes,0) AS size,
 COALESCE(v.alloc_bytes,-1) AS alloc, COALESCE(l.host_count,0) AS hosts, COALESCE(l.datastore_count,0) AS ds, COALESCE(l.rdm_vm_count,0) AS rdm
 FROM pmax_volumes v JOIN pmax_vol_sgs g ON g.volume = v.id LEFT JOIN luns l ON l.id = v.lun_id WHERE v.array = ? AND g.sg = ? ORDER BY v.dev_id`, a, sg)
	if err != nil {
		return nil, err
	}
	sel := "{array=" + promQ(a) + ",id=" + promQ(sg) + "}"
	if len(devs) == 0 {
		if _, ok := s.instant1(ctx, "max(last_over_time(sanset_powermax_storage_group_host_ios"+sel+"[1h]))"); !ok {
			return nil, errObjNotFound
		}
	}
	lsel := "{array=" + promQ(a) + ",sg=" + promQ(sg) + "}"
	var limIOPS, limMBs float64
	var hasLimIOPS, hasLimMBs bool
	var norms *latNorms
	var up []ObjLink
	parallel(
		func() {
			limIOPS, hasLimIOPS = s.instant1(ctx, "max(last_over_time(sanset_powermax_sg_host_io_limit_iops"+lsel+"[3h]))")
		},
		func() {
			limMBs, hasLimMBs = s.instant1(ctx, "max(last_over_time(sanset_powermax_sg_host_io_limit_mbs"+lsel+"[3h]))")
		},
		func() { norms = s.latNormsOf(ctx) },
		func() { up = s.pmaxUpSRP(ctx, a) },
	)
	th := lim()
	specs := []metricSpec{
		{Key: "wrt", Label: "Write response time", Unit: "ms", Group: "latency", Total: true, Q: "max(sanset_powermax_storage_group_write_response_time" + sel + ")", Warn: th.SlowMs, Bad: 4 * th.SlowMs,
			NormalOf: func(context.Context) (float64, string, bool) { v, ok := norms.get("sg", a, sg); return v, "", ok }},
		{Key: "rrt", Label: "Read response time", Unit: "ms", Group: "latency", Total: true, Q: "max(sanset_powermax_storage_group_read_response_time" + sel + ")", Warn: th.SlowMs, Bad: 4 * th.SlowMs},
		{Key: "ios", Label: "IOPS", Unit: "iops", Group: "iops", Q: "max(sanset_powermax_storage_group_host_ios" + sel + ")", Limit: limIOPS, LimitLabel: "host I/O limit"},
		{Key: "mbs", Label: "Throughput", Unit: "MB/s", Group: "mbps", Total: true, Q: "max(sanset_powermax_storage_group_host_mbs" + sel + ")", Limit: limMBs, LimitLabel: "host I/O limit"},
		{Key: "over", Label: "Time over its host I/O limit", Unit: "%", Group: "qos", Q: "max(sanset_powermax_storage_group_host_io_limit_percent_time_exceeded" + sel + ")",
			Warn: th.IOLimitWarn, Bad: th.IOLimitBad, Note: "PowerMax delays I/O on purpose while the group is over its limit"},
		{Key: "reads", Label: "Reads per second", Unit: "iops", Group: "iops", Total: true, Q: "max(sanset_powermax_storage_group_host_reads" + sel + ")"},
		{Key: "writes", Label: "Writes per second", Unit: "iops", Group: "iops", Total: true, Q: "max(sanset_powermax_storage_group_host_writes" + sel + ")"},
		{Key: "hit", Label: "Read cache hits", Unit: "%", Group: "Cache", Q: "max(sanset_powermax_storage_group_read_hit_percent" + sel + ")", Lower: true, Warn: 50, Bad: 20},
		{Key: "paced", Label: "Write pacing delay", Unit: "ms", Group: "latency", Q: "max(sanset_powermax_storage_group_write_paced_delay" + sel + ")", Warn: 1, Bad: 5, Note: "SRDF/A or write pending pacing slows the group's writes"},
	}
	p := &ObjPage{Kind: "pmax-sg", KindLabel: "PowerMax storage group", Name: sg, Sub: fmt.Sprintf("On %s · %d devices", arrayName(a), len(devs))}
	p.Up = up
	metricsWait := s.objMetricsGo(ctx, specs, rng)
	// Its devices' numbers, read beside the tiles (the array's devices when
	// the group is big: thousands of series).
	var dW, dR, dIO, dMB map[string]float64
	var dION, dMBN map[string]float64 // 7-day medians (gd_pmax.go: vs normal, sorted by change)
	devsWait := objGo(func() {
		if len(devs) == 0 || s.Metrics == nil {
			return
		}
		// Up to 600 devices are asked for by id; a bigger group reads the
		// array's devices and keeps its own (the per-device pull is the
		// array's busiest anyway), so its busiest still come first.
		dsel := "{array=" + promQ(a) + "}"
		if len(devs) <= 600 {
			ids := make([]string, 0, len(devs))
			for _, d := range devs {
				ids = append(ids, rowStr(d, "dev_id"))
			}
			dsel = "{array=" + promQ(a) + ",device=~" + metricRE(ids) + "}"
		}
		parallel(
			func() {
				dW = s.instantBy(ctx, "max by (device) (avg_over_time(sanset_powermax_device_write_response_time"+dsel+"[15m]))", "device")
			},
			func() {
				dIO = s.instantBy(ctx, "max by (device) (avg_over_time(sanset_powermax_device_io_rate"+dsel+"[15m]))", "device")
			},
			func() {
				dR = s.instantBy(ctx, "max by (device) (avg_over_time(sanset_powermax_device_read_response_time"+dsel+"[15m]))", "device")
			},
			func() {
				dMB = s.instantBy(ctx, "max by (device) (avg_over_time(sanset_powermax_device_host_mbs"+dsel+"[15m]))", "device")
			},
			func() {
				dION = s.instantBy(ctx, "max by (device) (quantile_over_time(0.5, sanset_powermax_device_io_rate"+dsel+"[7d]))", "device")
			},
			func() {
				dMBN = s.instantBy(ctx, "max by (device) (quantile_over_time(0.5, sanset_powermax_device_host_mbs"+dsel+"[7d]))", "device")
			},
		)
	})
	p.Actions = []ObjLink{{Name: "Its LUNs in the LUN list", Href: "/luns?" + url.Values{"group": {a + "/" + sg}}.Encode()}, {Name: "Array page", Href: arrHref(pmaxPlat, a)}}

	// Facts: size, limit, replication, snapshots.
	var size, alloc float64
	naas := []string{}
	for _, d := range devs {
		size += rowFloat(d, "size")
		if x := rowFloat(d, "alloc"); x > 0 {
			alloc += x
		}
		if n := rowStr(d, "naa"); n != "" {
			naas = append(naas, n)
		}
	}
	p.Facts = append(p.Facts, ObjFact{Label: "Devices", Value: fmt.Sprint(len(devs))}, ObjFact{Label: "Size", Value: objBytes(size)})
	if alloc > 0 {
		p.Facts = append(p.Facts, ObjFact{Label: "Allocated in the SRP", Value: fmt.Sprintf("%s (%s)", objBytes(alloc), ratioPct(alloc/max(size, 1)))})
	}
	limTxt := "value not read"
	limTitle := "Set on the storage group in Unisphere; SANset reads it hourly where Unisphere's storage group list gives it"
	if !hasLimIOPS && !hasLimMBs {
		// The group can still be over a limit SANset could not read: say how often, not "none".
		if v, ok := s.instant1(ctx, "max(avg_over_time(sanset_powermax_storage_group_host_io_limit_percent_time_exceeded"+sel+"[1h]))"); ok && v > 0 {
			limTxt = fmt.Sprintf("value not read; over it %s of the last hour", pctText(&v))
		}
		limTitle = "Unisphere's storage group list gave no limit value for this group; the time over the limit comes from its performance counters"
	}
	switch {
	case hasLimIOPS && hasLimMBs:
		limTxt = fmt.Sprintf("%s IOPS and %.0f MB/s", humanNum(limIOPS), limMBs)
	case hasLimIOPS:
		limTxt = humanNum(limIOPS) + " IOPS"
	case hasLimMBs:
		limTxt = fmt.Sprintf("%.0f MB/s", limMBs)
	}
	p.Facts = append(p.Facts, ObjFact{Label: "Host I/O limit", Value: limTxt, Title: limTitle})
	level := s.pmaxSLOs(ctx, a)[sg]
	if level != "" {
		p.Facts = append(p.Facts, ObjFact{Label: "Service level", Value: pmaxSLOText(level), Title: "Set on the storage group; the expected time is Dell's published target for the level (about, without SCM drives)"})
	}
	p.Metrics = metricsWait()
	// Slow now by the array page's rule and THE normal (normal.go), and
	// against its service level (UX audit F90): the words of the array
	// page's health line, so both pages say the same.
	if l, ok := s.pmaxSGLatLine(ctx, a, sg, norms); ok {
		p.Problems = append(p.Problems, l)
	} else if rt, ok := pmaxGroupRT(p.Metrics); ok && level != "" {
		if l := pmaxSLOLine(sg, level, rt); l != nil {
			p.Problems = append(p.Problems, *l)
		}
	}
	if v, ok := s.instant1(ctx, "max(last_over_time(sanset_powermax_sg_snapshots"+lsel+"[3h]))"); ok {
		p.Facts = append(p.Facts, ObjFact{Label: "SnapVX snapshots", Value: fmt.Sprintf("%.0f", v)})
	}
	if v, ok := s.instant1(ctx, "max(last_over_time(sanset_powermax_sg_drr"+lsel+"[3h]))"); ok {
		p.Facts = append(p.Facts, ObjFact{Label: "Data reduction", Value: fmt.Sprintf("%.1f:1", v)})
	}
	if s.Metrics != nil {
		if rep, err := s.instant(ctx, "max by (state, mode, remote_array, rdf_group) (last_over_time(sanset_powermax_srdf_state"+lsel+"[3h]))",
			func(l map[string]string) string {
				return l["mode"] + "\x00" + l["state"] + "\x00" + l["remote_array"] + "\x00" + l["rdf_group"]
			}); err == nil {
			for k := range rep {
				f := strings.Split(k, "\x00")
				tone := ""
				if regexp.MustCompile(`(?i)suspended|failed|partitioned|split|invalid`).MatchString(f[1]) {
					tone = "crit"
					p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("SRDF group %s%s is %s", f[3], remoteText(f[2]), f[1]), Href: "/replication", LinkText: "Replication"})
				}
				p.Facts = append(p.Facts, ObjFact{Label: "SRDF " + f[0], Value: srdfFactText(f[1], f[3], f[2]), Tone: tone})
			}
		}
		if v, ok := s.instant1(ctx, "max(last_over_time(sanset_powermax_srdf_lag_seconds"+lsel+"[1h]))"); ok {
			p.Facts = append(p.Facts, ObjFact{Label: "SRDF/A lag", Value: fmt.Sprintf("%.0f s", v)})
		}
	}

	// Other groups its devices are in (parent/child cascades, shared devices).
	others, _ := t.Rows(ctx, `SELECT g2.sg, count(*) AS n FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume
 JOIN pmax_vol_sgs g2 ON g2.volume = g.volume AND g2.sg != g.sg WHERE v.array = ? AND g.sg = ? GROUP BY g2.sg ORDER BY n DESC`, a, sg)
	groups := []string{sg}
	if len(others) > 0 {
		var names []string
		for _, o := range others {
			groups = append(groups, rowStr(o, "sg"))
			names = append(names, rowStr(o, "sg"))
		}
		p.Facts = append(p.Facts, ObjFact{Label: "Its devices are also in", Value: strings.Join(names, ", "), Href: objHref("pmax-sg", "array", a, "sg", names[0]),
			Title: "Parent or child groups (cascaded), or groups sharing devices"})
	}

	// Devices with their own numbers where the per-device pull is on.
	tb := ObjTable{Key: "devices", Title: "Its devices", Open: len(devs) <= 40, Cols: []ObjCol{{Key: "dev", Label: "Device"}, {Key: "name", Label: "Name"},
		{Key: "size", Label: "Size", Unit: "bytes"}, {Key: "hosts", Label: "Hosts", Unit: "count"}, {Key: "ds", Label: "Datastores", Unit: "count"}, {Key: "rdm", Label: "RDM VMs", Unit: "count"},
		{Key: "wrt", Label: "Write ms", Unit: "ms"}, {Key: "rrt", Label: "Read ms", Unit: "ms"}, {Key: "io", Label: "IOPS", Unit: "iops"}, {Key: "mbs", Label: "MB/s", Unit: "MB/s"},
		{Key: "iox", Label: "IOPS vs normal", Unit: "x", Agg: "max", Title: "IOPS now (15 minutes) against the device's median of 7 days"},
		{Key: "mbx", Label: "MB/s vs normal", Unit: "x", Agg: "max", Title: "MB/s now (15 minutes) against the device's median of 7 days"}}}
	devsWait()
	for _, d := range devs {
		id := rowStr(d, "dev_id")
		name := cText(id)
		if n := rowStr(d, "naa"); n != "" {
			name.Href = lunHref(n)
		}
		w, wok := dW[id]
		io, iok := dIO[id]
		r, rok := dR[id]
		mb, mok := dMB[id]
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{name, cText(rowStr(d, "name")), cNum(rowFloat(d, "size")), cNum(rowFloat(d, "hosts")),
			cNum(rowFloat(d, "ds")), cNum(rowFloat(d, "rdm")), optNum(w, wok, toneOver(w, th.SlowMs, 4*th.SlowMs)), optNum(r, rok, toneOver(r, th.SlowMs, 4*th.SlowMs)),
			optNum(io, iok, ""), optNum(mb, mok, ""), devXCell(dIO, dION, id, devRiseIOPS), devXCell(dMB, dMBN, id, devRiseMBs)}})
	}
	mine := 0
	for _, d := range devs {
		if _, ok := dIO[rowStr(d, "dev_id")]; ok {
			mine++
		}
	}
	if mine > 0 {
		tb.Note = "Last 15 minutes, the device that changed most against its normal first (IOPS or MB/s), then busiest; devices with no numbers last. Read cache hits are counted per group by Unisphere, not per device: the group's figure is above."
		tb.Rows = objTop(tb.Rows, 8, 0)     // by IOPS, no-data rows last
		tb.Rows = byChange(tb.Rows, 10, 11) // then the one that changed most first (a MB/s outlier is not on page 2)
	} else {
		tb.Note = "Per-device numbers are off (Settings > Sources > Per-device numbers); the group's numbers are above."
	}
	tb.Total = len(tb.Rows)
	objTotals(&tb)

	vms, _ := vmsOnDevices(ctx, t, naas)
	sgIO, sgOK := metricNow(p.Metrics, "ios")
	vt := s.objTopVMsOn(ctx, t, vms, naas, sgIO, sgOK, "")
	if c := vmCulprit(vt); c != nil {
		p.Problems = append(p.Problems, *c)
	}
	p.Tables = append(p.Tables, vt, tb)
	if ds := objDatastores(ctx, t, naas); len(ds.Rows) > 0 {
		p.Tables = append(p.Tables, ds)
	}

	// Masking: views on it (or its parent), their port groups' ports with busy % and switch port.
	ph, gargs := sqlIn(groups)
	views, _ := t.Rows(ctx, `SELECT name, sg, pg, ig FROM pmax_mviews WHERE array = ? AND sg IN (`+ph+`) ORDER BY name`, append([]any{a}, gargs...)...)
	if len(views) > 0 {
		mt := ObjTable{Key: "masking", Title: "Masking views", Cols: []ObjCol{{Key: "mv", Label: "Masking view"}, {Key: "sg", Label: "Storage group"}, {Key: "pg", Label: "Port group"}, {Key: "ig", Label: "Initiator group"}}}
		pgs := map[string]bool{}
		for _, v := range views {
			mt.Rows = append(mt.Rows, ObjRow{Cells: []ObjCell{cLink(rowStr(v, "name"), pmaxMViewHref(a, rowStr(v, "name"))), cLink(rowStr(v, "sg"), objHref("pmax-sg", "array", a, "sg", rowStr(v, "sg"))), cText(rowStr(v, "pg")), cLink(rowStr(v, "ig"), pmaxIGHref(a, rowStr(v, "ig")))}})
			pgs[rowStr(v, "pg")] = true
		}
		mt.Total = len(mt.Rows)
		p.Tables = append(p.Tables, s.pmaxPortsTable(ctx, t, a, keysOf(pgs), "Front-end ports serving it"), mt)
	} else if pt := s.pmaxPortsTable(ctx, t, a, nil, "The array's front-end ports"); len(pt.Rows) > 0 {
		pt.Note = "No masking view for this group was read, so these are all the array's front-end ports, busiest first."
		p.Tables = append(p.Tables, pt)
	}
	// Hosts that see its devices.
	hrows, _ := t.Rows(ctx, `SELECT hl.host_id AS id, count(*) AS n FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume JOIN host_luns hl ON hl.lun_id = v.lun_id
 WHERE v.array = ? AND g.sg = ? GROUP BY hl.host_id`, a, sg)
	per := map[int64]int{}
	for _, r := range hrows {
		per[rowInt(r, "id")] = int(rowInt(r, "n"))
	}
	if len(per) > 0 {
		p.Tables = append(p.Tables, objHostsTable(ctx, t, "ESXi hosts that see it", "Its devices seen", per))
	}

	// The verdict, in the words of the cause.
	over, overOK := metricNow(p.Metrics, "over")
	switch {
	case overOK && over >= th.IOLimitWarn:
		v := ObjVerdict{Tone: "crit", Title: fmt.Sprintf("%s is over its host I/O limit %.0f%% of the time: PowerMax holds its I/O back on purpose.", sg, over)}
		if over < th.IOLimitBad {
			v.Tone = "warn"
		}
		if hasLimIOPS {
			v.Title = fmt.Sprintf("%s is at its host I/O limit of %s IOPS (over it %.0f%% of the time): PowerMax holds its I/O back on purpose.", sg, humanNum(limIOPS), over)
		}
		v.Lines = append(v.Lines, ObjLine{Tone: "info", Text: "It is a setting, not a fault: raise or remove the limit in Unisphere if the load is expected, or find what drives the load."})
		if c := vmCulprit(vt); c != nil {
			v.Lines = append(v.Lines, *c)
		}
		p.Verdict = v
	}
	p.Notes = append(p.Notes, "Which SRP a group draws from is not read; with one SRP on the array it is that one.")
	if !hasLimIOPS && !hasLimMBs {
		p.Notes = append(p.Notes, "The host I/O limit value: this Unisphere's storage group list does not give it (only the time over it). Unisphere > Storage Groups shows it.")
	}
	return p, nil
}

// metricNow is the now value of the metric with this key.
func metricNow(ms []ObjMetric, key string) (float64, bool) {
	for _, m := range ms {
		if m.Key == key && m.Now != nil {
			return *m.Now, true
		}
	}
	return 0, false
}

// pmaxPortsTable lists FE ports of port groups (all ports of the array when pgs is nil, filtered by match).
func (s *Server) pmaxPortsTable(ctx context.Context, t *topology.Snapshot, a string, pgs []string, title string) ObjTable {
	tb := ObjTable{Key: "ports", Title: title, Cols: []ObjCol{{Key: "port", Label: "Port"}, {Key: "dir", Label: "Director"}, {Key: "busy", Label: "% busy", Unit: "%"},
		{Key: "dbusy", Label: "Director % busy", Unit: "%"}, {Key: "sw", Label: "MDS switch port"}, {Key: "fab", Label: "Fabric"}}}
	var rows []map[string]any
	if len(pgs) > 0 {
		ph, args := sqlIn(pgs)
		rows, _ = t.Rows(ctx, `SELECT DISTINCT p.port, COALESCE(p.wwpn, pp.wwpn, '') AS wwpn, COALESCE(l.switch,'') AS sw, COALESCE(l.port,'') AS swport, COALESCE(l.fabric,'') AS fabric
 FROM pmax_pg_ports p LEFT JOIN pmax_ports pp ON pp.array = p.array AND pp.port = p.port LEFT JOIN fabric_logins l ON l.wwpn = COALESCE(p.wwpn, pp.wwpn)
 WHERE p.array = ? AND p.pg IN (`+ph+`) ORDER BY p.port`, append([]any{a}, args...)...)
	} else {
		rows, _ = t.Rows(ctx, `SELECT DISTINCT p.port, p.wwpn, COALESCE(l.switch,'') AS sw, COALESCE(l.port,'') AS swport, COALESCE(l.fabric,'') AS fabric
 FROM pmax_ports p LEFT JOIN fabric_logins l ON l.wwpn = p.wwpn WHERE p.array = ? ORDER BY p.port`, a)
	}
	asel := "{array=" + promQ(a) + "}"
	busy := s.instantBy(ctx, "max by (id) (avg_over_time(sanset_powermax_fe_port_percent_busy"+asel+"[15m]))", "id")
	dbusy := s.instantBy(ctx, "max by (id) (avg_over_time(sanset_powermax_fe_director_percent_busy"+asel+"[15m]))", "id")
	th := lim()
	for _, r := range rows {
		port := rowStr(r, "port")
		dir := pmaxDir(port)
		b, bok := busy[port]
		db, dok := dbusy[dir]
		sw := ObjCell{}
		if x := rowStr(r, "sw"); x != "" {
			sw = cLink(x+" "+rowStr(r, "swport"), "/fabric/"+url.PathEscape(x)+"?"+url.Values{"port": {rowStr(r, "swport")}}.Encode())
		}
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cLink(port, objHref("pmax-port", "array", a, "port", port)), cLink(dir, objHref("pmax-director", "array", a, "director", dir)),
			optNum(b, bok, toneOver(b, th.FEBusyWarn, th.FEBusyBad)), optNum(db, dok, toneOver(db, th.DirBusyWarn, th.DirBusyBad)), sw, cText(rowStr(r, "fabric"))}})
	}
	tb.Rows = objTop(tb.Rows, 2, 0)
	tb.Total = len(tb.Rows)
	return tb
}

// pmaxDir is the director of a port id: "FA-1D:4" -> "FA-1D".
func pmaxDir(port string) string {
	if i := strings.IndexByte(port, ':'); i >= 0 {
		return port[:i]
	}
	return port
}

// pmaxGroupsTable is the array's storage groups with IOPS, write response time and size, busiest first.
func (s *Server) pmaxGroupsTable(ctx context.Context, t *topology.Snapshot, a string, only map[string]bool, title string) ObjTable {
	tb := ObjTable{Key: "groups", Title: title, Open: true, Cols: []ObjCol{{Key: "sg", Label: "Storage group"}, {Key: "io", Label: "IOPS", Unit: "iops"},
		{Key: "x", Label: "vs its normal", Unit: "x"}, {Key: "wrt", Label: "Write ms", Unit: "ms"}, {Key: "lim", Label: "% time over I/O limit", Unit: "%"}, {Key: "devs", Label: "Devices", Unit: "count"},
		{Key: "size", Label: "Provisioned", Unit: "bytes", Title: "The full size of its devices as hosts see them (thin: not space used). Adds up to the SRP's subscribed capacity."},
		{Key: "alloc", Label: "Allocated", Unit: "bytes", Title: "Space its devices take in the SRP now"},
		{Key: "slo", Label: "Service level"},
		{Key: "wio", Label: "Writes/s", Unit: "iops", Title: "Host writes per second, 15 minutes"},
		{Key: "wiox", Label: "Writes vs normal", Unit: "x", Agg: "max", Title: "Writes per second now against the group's median of 7 days"},
		{Key: "wmb", Label: "Write MB/s", Unit: "MB/s", Title: "MB written per second, 15 minutes"},
		{Key: "wmbx", Label: "Write MB/s vs normal", Unit: "x", Agg: "max", Title: "Write MB/s now against the group's median of 7 days: the group filling the cache with writes"}}}
	slos := s.pmaxSLOs(ctx, a)
	rows, _ := t.Rows(ctx, `SELECT g.sg, count(*) AS n, COALESCE(sum(v.size_bytes),0) AS size, sum(CASE WHEN v.alloc_bytes >= 0 THEN v.alloc_bytes END) AS alloc
 FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume WHERE v.array = ? GROUP BY g.sg`, a)
	asel := "{array=" + promQ(a) + "}"
	io := s.instantBy(ctx, "max by (id) (avg_over_time(sanset_powermax_storage_group_host_ios"+asel+"[15m]))", "id")
	ion := s.instantBy(ctx, "max by (id) (quantile_over_time(0.5, sanset_powermax_storage_group_host_ios"+asel+"[7d]))", "id")
	wrt := s.instantBy(ctx, "max by (id) (avg_over_time(sanset_powermax_storage_group_write_response_time"+asel+"[15m]))", "id")
	over := s.instantBy(ctx, "max by (id) (avg_over_time(sanset_powermax_storage_group_host_io_limit_percent_time_exceeded"+asel+"[15m]))", "id")
	var wio, wion, wmb, wmbn, mbs, mbsn map[string]float64 // writes and write MB/s against their normal (gd_pmax.go)
	parallel(
		func() {
			wio = s.instantBy(ctx, "max by (id) (avg_over_time(sanset_powermax_storage_group_host_writes"+asel+"[15m]))", "id")
		},
		func() {
			wion = s.instantBy(ctx, "max by (id) (quantile_over_time(0.5, sanset_powermax_storage_group_host_writes"+asel+"[7d]))", "id")
		},
		func() {
			wmb = s.instantBy(ctx, "max by (id) (avg_over_time(sanset_powermax_storage_group_mb_written"+asel+"[15m]))", "id")
		},
		func() {
			wmbn = s.instantBy(ctx, "max by (id) (quantile_over_time(0.5, sanset_powermax_storage_group_mb_written"+asel+"[7d]))", "id")
		},
		func() {
			mbs = s.instantBy(ctx, "max by (id) (avg_over_time(sanset_powermax_storage_group_host_mbs"+asel+"[15m]))", "id")
		},
		func() {
			mbsn = s.instantBy(ctx, "max by (id) (quantile_over_time(0.5, sanset_powermax_storage_group_host_mbs"+asel+"[7d]))", "id")
		},
	)
	// Unisphere releases that send no MBWritten: the group's MB/s times its share of writes (an estimate).
	wmbEst := pmaxWriteMBEst(wmb, mbs, wio, io)
	wmbnEst := pmaxWriteMBEst(wmbn, mbsn, wion, ion)
	if len(wmbEst) > len(wmb) {
		tb.Cols[objColIdx(tb.Cols, "wmb")].Title += "; where Unisphere sends no MBWritten, the group's MB/s times its share of writes (est.)"
	}
	wmb, wmbn = wmbEst, wmbnEst
	th := lim()
	seen := map[string]bool{}
	add := func(sg string, n, size float64, alloc ObjCell, inv bool) {
		if only != nil && !only[sg] {
			return
		}
		seen[sg] = true
		v, ok := io[sg]
		x := ObjCell{}
		if nv := ion[sg]; ok && nv >= 1 {
			x = cNum(v / nv)
			if v/nv >= th.IOPSJump && v-nv >= 500 {
				x.Tone = "warn"
			}
		}
		w, wok := wrt[sg]
		o, ook := over[sg]
		devs, sz := ObjCell{}, ObjCell{}
		if inv {
			devs, sz = cNum(n), cNum(size)
		}
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cLink(sg, objHref("pmax-sg", "array", a, "sg", sg)), optNum(v, ok, ""), x,
			sloCell(w, wok, slos[sg], toneOver(w, th.SlowMs, 4*th.SlowMs)), optNum(o, ook && o > 0, toneOver(o, th.IOLimitWarn, th.IOLimitBad)), devs, sz, alloc, cText(slos[sg]),
			optNum(wio[sg], hasKey(wio, sg), ""), devXCell(wio, wion, sg, devRiseIOPS), optNum(wmb[sg], hasKey(wmb, sg), ""), devXCell(wmb, wmbn, sg, devRiseMBs)}})
	}
	for _, r := range rows {
		al := ObjCell{}
		if r["alloc"] != nil {
			al = cNum(rowFloat(r, "alloc"))
		}
		add(rowStr(r, "sg"), rowFloat(r, "n"), rowFloat(r, "size"), al, true)
	}
	for sg := range io { // groups with numbers but no devices in the inventory
		if !seen[sg] {
			add(sg, 0, 0, ObjCell{}, false)
		}
	}
	tb.Rows = objTop(tb.Rows, 1, 0)
	tb.Total = len(tb.Rows)
	objTotals(&tb)
	pmaxGroupsDistinct(ctx, t, a, only, &tb)
	return tb
}

// pmaxGroupsDistinct puts each device once in the groups table's totals:
// a device in a parent and a child group (cascaded) or in two groups is one
// device and one size, so Devices, Provisioned and Allocated add up to the
// SRP's subscribed and used capacity, not the sum of the rows.
func pmaxGroupsDistinct(ctx context.Context, t *topology.Snapshot, a string, only map[string]bool, tb *ObjTable) {
	if tb.Totals == nil {
		return
	}
	in, args := "", []any{a}
	if only != nil {
		ph, xs := sqlIn(keysOf(only))
		in, args = " WHERE sg IN ("+ph+")", append(args, xs...)
	}
	r, err := t.Rows(ctx, `SELECT count(*) AS n, COALESCE(sum(size_bytes),0) AS size, sum(CASE WHEN alloc_bytes >= 0 THEN alloc_bytes END) AS alloc
 FROM pmax_volumes WHERE array = ? AND id IN (SELECT volume FROM pmax_vol_sgs`+in+`)`, args...)
	if err != nil || len(r) == 0 {
		return
	}
	set := func(key string, v float64, hint string) {
		if i := objColIdx(tb.Cols, key); i >= 0 {
			tb.Totals[i] = ObjCell{Num: fp(v), Hint: hint}
			tb.Cols[i].Agg = "sum"
		}
	}
	var rowDevs float64
	if i := objColIdx(tb.Cols, "devs"); i >= 0 {
		for _, x := range tb.Rows {
			if x.Cells[i].Num != nil {
				rowDevs += *x.Cells[i].Num
			}
		}
	}
	if rowDevs > rowFloat(r[0], "n") {
		// Some devices are in two groups (a parent holds its children's): the
		// groups' IOPS overlap too, so their sum is not the array's.
		if j := objColIdx(tb.Cols, "io"); j >= 0 {
			tb.Totals[j] = ObjCell{Hint: "Not added up: some groups share devices (parent and child), so their IOPS overlap"}
		}
	}
	set("devs", rowFloat(r[0], "n"), "Each device once: a device in two groups (parent and child) is counted once")
	set("size", rowFloat(r[0], "size"), "Each device once: compare with the SRP's subscribed capacity")
	if r[0]["alloc"] != nil {
		set("alloc", rowFloat(r[0], "alloc"), "Each device once: compare with the SRP's used capacity")
	}
}

func objPmaxSRP(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	a, srp := q.Get("array"), q.Get("srp")
	if a == "" {
		return nil, objBad("array is needed")
	}
	srps := s.pmaxSRPs(ctx, a)
	if srp == "" && len(srps) > 0 {
		srp = srps[0]
	}
	if srp == "" {
		srp = "SRP_1"
	}
	sel := "{array=" + promQ(a) + ",srp=" + promQ(srp) + "}"
	psel := "{array=" + promQ(a) + ",id=" + promQ(srp) + "}"
	specs := []metricSpec{
		{Key: "usedb", Label: "Used space", Unit: "bytes", Group: "space", Q: "max(sanset_powermax_srp_used_bytes" + sel + ")", NoNormal: true},
		{Key: "rt", Label: "Response time", Unit: "ms", Group: "latency", Q: "max(sanset_powermax_srp_response_time" + psel + ")", Warn: lim().SlowMs, Bad: 4 * lim().SlowMs},
		{Key: "wp", Label: "Cache write pending", Unit: "%", Group: "Cache", Q: "max(sanset_powermax_array_percent_cache_wp{array=" + promQ(a) + "})", Warn: 60, Bad: 80, Note: "array-wide"},
		{Key: "t_ios", Label: "IOPS", Unit: "iops", Group: "iops", Total: true, Q: "max(sanset_powermax_srp_host_ios" + psel + ")"},
		{Key: "t_mbs", Label: "MB/s", Unit: "MB/s", Group: "mbps", Total: true, Q: "max(sanset_powermax_srp_host_mbs" + psel + ")"},
	}
	if len(srps) <= 1 {
		// One SRP holds every group: its read and write side are the array's groups', weighted by their I/O.
		specs = append(specs, pmaxGroupTotals("{array="+promQ(a)+"}", false)...)
	}
	p := &ObjPage{Kind: "pmax-srp", KindLabel: "PowerMax storage resource pool", Name: srp, Sub: "On " + arrayName(a)}
	p.Up = []ObjLink{{Kind: "PowerMax", Name: arrayName(a), Href: arrHref(pmaxPlat, a)}}
	p.Metrics = s.objMetrics(ctx, specs, rng)
	if len(p.Metrics) == 0 && len(srps) == 0 {
		inv, _ := t.Rows(ctx, `SELECT 1 FROM pmax_volumes WHERE array = ? LIMIT 1`, a)
		if len(inv) == 0 {
			return nil, errObjNotFound
		}
	}
	cp := s.objCapPool(pmaxPlat, a, srp)
	f, probs := capFacts(cp)
	p.Facts, p.Problems = append(p.Facts, f...), append(p.Problems, probs...)
	p.Capacity = objCapacityOf(cp)
	if c := p.Capacity; c != nil {
		for i := range p.Metrics { // the Space chart's limit line: the pool's size
			if p.Metrics[i].Key == "usedb" && p.Metrics[i].Limit == nil {
				p.Metrics[i].Limit, p.Metrics[i].LimitLabel = fp(c.Size), "size"
			}
		}
	}
	if len(srps) > 1 {
		var other []string
		for _, x := range srps {
			if x != srp {
				other = append(other, x)
			}
		}
		p.Facts = append(p.Facts, ObjFact{Label: "Other SRPs on the array", Value: strings.Join(other, ", "), Href: objHref("pmax-srp", "array", a, "srp", other[0])})
	}
	tb := s.pmaxGroupsTable(ctx, t, a, nil, "Storage groups, busiest first")
	if len(srps) > 1 {
		tb.Note = "Every group on the array: which SRP a group draws from is not read."
	}
	// Its storage groups' problems roll up (UX audit F80): one slow group
	// makes the pool worth a look, as it makes the array's health poor.
	if l, _, ok := memberLatLine(a, s.pmaxGroupLats(ctx, a, nil, nil), "storage groups"); ok {
		if len(srps) > 1 {
			l.Text += " (groups of every SRP on the array: which SRP a group draws from is not read)"
		}
		p.Problems = append(p.Problems, l)
	}
	if line, ok := srpReconcile(cp, tb, len(srps)); ok {
		p.Facts = append(p.Facts, line)
	}
	bySize := tb
	bySize.Key, bySize.Title, bySize.Open = "bysize", "Storage groups, biggest first", false
	bySize.Rows = objTop(append([]ObjRow(nil), tb.Rows...), 6, 0)
	if len(tb.Rows) > 200 {
		tb.Rows, bySize.Rows = tb.Rows[:200], bySize.Rows[:200]
	}
	p.Tables = append(p.Tables, tb, bySize)
	p.Actions = []ObjLink{{Name: "Capacity", Href: capHref(p.Capacity)}, {Name: "Array page", Href: arrHref(pmaxPlat, a)}}
	return p, nil
}

// capHref is a pool's forecast on the Capacity page, or the Capacity page.
func capHref(c *ObjCapacity) string {
	if c != nil && c.Href != "" {
		return c.Href
	}
	return "/capacity"
}

// pmaxGroupTotals are a set of storage groups' read and write response time,
// each weighted by the group's reads or writes per second (sel picks the
// groups' series, by array and id), and with all, their IOPS and MB/s summed.
func pmaxGroupTotals(sel string, all bool) []metricSpec {
	by := func(m string) string { return "max by (array, id) (sanset_powermax_storage_group_" + m + sel + ")" }
	th := lim()
	out := []metricSpec{
		{Key: "t_rrt", Label: "Read response time", Unit: "ms", Group: "latency", Total: true, Warn: th.SlowMs, Bad: 4 * th.SlowMs,
			Q: wavgQ(by("read_response_time"), by("host_reads"))},
		{Key: "t_wrt", Label: "Write response time", Unit: "ms", Group: "latency", Total: true, Warn: th.SlowMs, Bad: 4 * th.SlowMs,
			Q: wavgQ(by("write_response_time"), by("host_writes"))},
	}
	if all {
		out = append([]metricSpec{
			{Key: "t_reads", Label: "Reads per second", Unit: "iops", Group: "iops", Total: true, Q: "sum(" + by("host_reads") + ")"},
			{Key: "t_writes", Label: "Writes per second", Unit: "iops", Group: "iops", Total: true, Q: "sum(" + by("host_writes") + ")"},
			{Key: "t_mbs", Label: "MB/s", Unit: "MB/s", Group: "mbps", Total: true, Q: "sum(" + by("host_mbs") + ")"},
		}, out...)
	}
	return out
}

func objPmaxDirector(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	a, dir := q.Get("array"), q.Get("director")
	if a == "" || dir == "" {
		return nil, objBad("array and director are needed")
	}
	sel := "{array=" + promQ(a) + ",id=" + promQ(dir) + "}"
	th := lim()
	specs := []metricSpec{
		{Key: "busy", Label: "% busy", Unit: "%", Group: "busy", Q: "max(sanset_powermax_fe_director_percent_busy" + sel + ")", Warn: th.DirBusyWarn, Bad: th.DirBusyBad, Limit: 100, LimitLabel: "full"},
		{Key: "queue", Label: "Queue depth used", Unit: "%", Group: "busy", Q: "max(sanset_powermax_fe_director_queue_depth_utilization" + sel + ")", Warn: th.QueueWarn, Bad: th.QueueBad},
		{Key: "bebusy", Label: "Back-end % busy", Unit: "%", Group: "busy", Q: "max(sanset_powermax_be_director_percent_busy" + sel + ")", Warn: 70, Bad: 85},
		{Key: "rdfbusy", Label: "SRDF % busy", Unit: "%", Group: "busy", Q: "max(sanset_powermax_rdf_director_percent_busy" + sel + ")", Warn: 70, Bad: 85},
		{Key: "t_ios", Label: "IOPS", Unit: "iops", Group: "iops", Total: true, Q: "max(sanset_powermax_fe_director_host_ios" + sel + ")"},
		{Key: "t_mbs", Label: "MB/s", Unit: "MB/s", Group: "mbps", Total: true, Q: "max(sanset_powermax_fe_director_host_mbs" + sel + ")"},
		// Its ports' response time, weighted by each port's I/O (a director has no response time of its own).
		{Key: "t_rt", Label: "Response time (its ports)", Unit: "ms", Group: "latency", Total: true, Warn: 2, Bad: 5,
			Q: wavgQ("max by (array, id) (sanset_powermax_fe_port_response_time{array="+promQ(a)+",id=~"+promQ(regexp.QuoteMeta(dir)+":.*")+"})",
				"max by (array, id) (sanset_powermax_fe_port_host_ios{array="+promQ(a)+",id=~"+promQ(regexp.QuoteMeta(dir)+":.*")+"})")},
	}
	p := &ObjPage{Kind: "pmax-director", KindLabel: "PowerMax director", Name: dir, Sub: "On " + arrayName(a)}
	p.Up = s.pmaxUp(ctx, a)
	p.Metrics = s.objMetrics(ctx, specs, rng)
	ports, _ := t.Rows(ctx, `SELECT DISTINCT port FROM pmax_ports WHERE array = ? AND (port = ? OR port LIKE ?) UNION SELECT DISTINCT port FROM pmax_pg_ports WHERE array = ? AND (port = ? OR port LIKE ?)`,
		a, dir, dir+":%", a, dir, dir+":%")
	if len(p.Metrics) == 0 && len(ports) == 0 {
		return nil, errObjNotFound
	}
	// Its ports: all port groups that hold one of them.
	var pnames []string
	for _, r := range ports {
		pnames = append(pnames, rowStr(r, "port"))
	}
	pgs := map[string]bool{}
	if len(pnames) > 0 {
		ph, args := sqlIn(pnames)
		rows, _ := t.Rows(ctx, `SELECT DISTINCT pg FROM pmax_pg_ports WHERE array = ? AND port IN (`+ph+`)`, append([]any{a}, args...)...)
		for _, r := range rows {
			pgs[rowStr(r, "pg")] = true
		}
	}
	pt := s.pmaxDirPorts(ctx, t, a, pnames)
	p.Tables = append(p.Tables, pt)
	if len(pgs) > 0 {
		only := pmaxGroupsOfPGs(ctx, t, a, keysOf(pgs))
		if dt, ok := s.pmaxBusiestDevices(ctx, t, a, only, "its ports"); ok {
			p.Tables = append(p.Tables, dt)
		}
		gt := s.pmaxGroupsTable(ctx, t, a, only, "Storage groups served through it, busiest first")
		objWholeNotShare(&gt, "group totals over all their ports", "io")
		gt.Note = "Groups masked through a port group that holds one of its ports. IOPS is each group's whole load over all its ports, not its share of this director."
		pmaxDirShare(ctx, t, a, dir, &gt) // who fills this director: each group's IOPS spread over its ports (gd_pmax.go)
		if v, ok := metricNow(p.Metrics, "t_ios"); ok {
			dirShareCap(&gt, v) // never more than the director's own IOPS (gd_pmax.go)
		}
		p.Tables = append(p.Tables, gt)
		if l, ok := s.servedLatLine(ctx, a, only, p.Metrics, "director"); ok {
			p.Problems = append(p.Problems, l)
		}
	}
	p.Actions = []ObjLink{{Name: "Array front end", Href: arrayTabHref(a, "frontend")}}
	return p, nil
}

func arrayTabHref(a, tab string) string {
	return "/arrays/" + url.PathEscape(a) + "?" + url.Values{"platform": {pmaxPlat}, "tab": {tab}}.Encode()
}

// pmaxDirPorts lists ports by name with busy %, numbers and the switch port they land on.
func (s *Server) pmaxDirPorts(ctx context.Context, t *topology.Snapshot, a string, ports []string) ObjTable {
	tb := ObjTable{Key: "ports", Title: "Its ports", Open: true, Cols: []ObjCol{{Key: "port", Label: "Port"}, {Key: "busy", Label: "% busy", Unit: "%"},
		{Key: "mbs", Label: "MB/s", Unit: "MB/s"}, {Key: "rt", Label: "Response ms", Unit: "ms"}, {Key: "sw", Label: "MDS switch port"}, {Key: "fab", Label: "Fabric"}}}
	asel := "{array=" + promQ(a) + "}"
	busy := s.instantBy(ctx, "max by (id) (avg_over_time(sanset_powermax_fe_port_percent_busy"+asel+"[15m]))", "id")
	mbs := s.instantBy(ctx, "max by (id) (avg_over_time(sanset_powermax_fe_port_host_mbs"+asel+"[15m]))", "id")
	rt := s.instantBy(ctx, "max by (id) (avg_over_time(sanset_powermax_fe_port_response_time"+asel+"[15m]))", "id")
	logins := map[string]map[string]any{}
	if len(ports) > 0 {
		ph, args := sqlIn(ports)
		rows, _ := t.Rows(ctx, `SELECT pp.port, COALESCE(l.switch,'') AS sw, COALESCE(l.port,'') AS swport, COALESCE(l.fabric,'') AS fabric FROM pmax_ports pp
 LEFT JOIN fabric_logins l ON l.wwpn = pp.wwpn WHERE pp.array = ? AND pp.port IN (`+ph+`)`, append([]any{a}, args...)...)
		for _, r := range rows {
			logins[rowStr(r, "port")] = r
		}
	}
	th := lim()
	for _, port := range ports {
		b, bok := busy[port]
		m, mok := mbs[port]
		r, rok := rt[port]
		sw, fab := ObjCell{}, ObjCell{}
		if l := logins[port]; l != nil && rowStr(l, "sw") != "" {
			sw = cLink(rowStr(l, "sw")+" "+rowStr(l, "swport"), "/fabric/"+url.PathEscape(rowStr(l, "sw"))+"?"+url.Values{"port": {rowStr(l, "swport")}}.Encode())
			fab = cText(rowStr(l, "fabric"))
		}
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cLink(port, objHref("pmax-port", "array", a, "port", port)), optNum(b, bok, toneOver(b, th.FEBusyWarn, th.FEBusyBad)),
			optNum(m, mok, ""), optNum(r, rok, ""), sw, fab}})
	}
	tb.Rows = objTop(tb.Rows, 1, 0)
	tb.Total = len(tb.Rows)
	return tb
}

func objPmaxPort(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	a, port := q.Get("array"), q.Get("port")
	if a == "" || port == "" {
		return nil, objBad("array and port are needed")
	}
	dir := pmaxDir(port)
	sel := "{array=" + promQ(a) + ",id=" + promQ(port) + "}"
	th := lim()
	specs := []metricSpec{
		{Key: "busy", Label: "% busy", Unit: "%", Group: "busy", Q: "max(sanset_powermax_fe_port_percent_busy" + sel + ")", Warn: th.FEBusyWarn, Bad: th.FEBusyBad, Limit: 100, LimitLabel: "full"},
		{Key: "ios", Label: "IOPS", Unit: "iops", Group: "iops", Total: true, Q: "max(sanset_powermax_fe_port_host_ios" + sel + ")"},
		{Key: "mbs", Label: "Throughput", Unit: "MB/s", Group: "mbps", Total: true, Q: "max(sanset_powermax_fe_port_host_mbs" + sel + ")"},
		{Key: "rt", Label: "Response time", Unit: "ms", Group: "latency", Total: true, Q: "max(sanset_powermax_fe_port_response_time" + sel + ")", Warn: 2, Bad: 5},
		{Key: "rrt", Label: "Read response time", Unit: "ms", Group: "latency", Total: true, Q: "max(sanset_powermax_fe_port_read_response_time" + sel + ")", Warn: 2, Bad: 5},
		{Key: "wrt", Label: "Write response time", Unit: "ms", Group: "latency", Total: true, Q: "max(sanset_powermax_fe_port_write_response_time" + sel + ")", Warn: 2, Bad: 5},
		{Key: "size", Label: "Average I/O size", Unit: "KB", Group: "I/O size", Q: "max(sanset_powermax_fe_port_avg_io_size" + sel + ")", NoNormal: true},
	}
	p := &ObjPage{Kind: "pmax-port", KindLabel: "PowerMax front-end port", Name: port, Sub: "On " + arrayName(a)}
	p.Up = append(s.pmaxUp(ctx, a), ObjLink{Kind: "Director", Name: dir, Href: objHref("pmax-director", "array", a, "director", dir)})
	p.Metrics = s.objMetrics(ctx, specs, rng)
	login, _ := t.Rows(ctx, `SELECT pp.wwpn, COALESCE(l.switch,'') AS sw, COALESCE(l.port,'') AS swport, COALESCE(l.fabric,'') AS fabric FROM pmax_ports pp
 LEFT JOIN fabric_logins l ON l.wwpn = pp.wwpn WHERE pp.array = ? AND pp.port = ?`, a, port)
	if len(p.Metrics) == 0 && len(login) == 0 {
		return nil, errObjNotFound
	}
	wwpn := ""
	for _, l := range login {
		wwpn = rowStr(l, "wwpn")
		p.Facts = append(p.Facts, ObjFact{Label: "WWPN", Value: wwpn})
		if sw := rowStr(l, "sw"); sw != "" {
			p.Facts = append(p.Facts, ObjFact{Label: "Logs in on", Value: sw + " " + rowStr(l, "swport") + " (fabric " + rowStr(l, "fabric") + ")",
				Href: "/fabric/" + url.PathEscape(sw) + "?" + url.Values{"port": {rowStr(l, "swport")}}.Encode()})
		} else {
			p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: "Not logged in to any polled MDS switch"})
		}
	}
	p.Facts = append(p.Facts, ObjFact{Label: "Director", Value: dir, Href: objHref("pmax-director", "array", a, "director", dir)})
	// Storage groups masked through it.
	pgs, _ := t.Rows(ctx, `SELECT DISTINCT pg FROM pmax_pg_ports WHERE array = ? AND port = ?`, a, port)
	if len(pgs) > 0 {
		var names []string
		for _, r := range pgs {
			names = append(names, rowStr(r, "pg"))
		}
		p.Facts = append(p.Facts, ObjFact{Label: "Port groups", Value: strings.Join(names, ", ")})
		only := pmaxGroupsOfPGs(ctx, t, a, names)
		if dt, ok := s.pmaxBusiestDevices(ctx, t, a, only, "this port"); ok {
			p.Tables = append(p.Tables, dt)
		}
		if len(only) > 0 {
			gt := s.pmaxGroupsTable(ctx, t, a, only, "Storage groups masked through it, busiest first")
			objWholeNotShare(&gt, "group totals over all their ports", "io")
			gt.Note = "IOPS is each group's whole load over all the ports it is masked through, not its share of this port."
			p.Tables = append(p.Tables, gt)
			tt, hasTT := s.portTopTalkers(ctx, t, a, only) // who drives the load, by peak (gd_pmax.go)
			if l, ok := s.portQueueFullLine(ctx, t, a, only, tt); ok {
				p.Problems = append(p.Problems, l) // the hosts' logs name this port's devices: never "the cause is not this port"
			} else if l, ok := s.servedLatLine(ctx, a, only, p.Metrics, "port"); ok {
				p.Problems = append(p.Problems, l)
			}
			if hasTT {
				p.Tables = append(p.Tables, tt)
			}
		}
	}
	// Hosts zoned with it.
	if wwpn != "" {
		rows, _ := t.Rows(ctx, `SELECT h.id, count(DISTINCT zm2.wwpn) AS n FROM zone_members zm JOIN zone_members zm2 ON zm2.zone_id = zm.zone_id AND zm2.wwpn != zm.wwpn
 JOIN hbas b ON b.wwpn = zm2.wwpn JOIN hosts h ON h.id = b.host_id WHERE zm.wwpn = ? GROUP BY h.id`, wwpn)
		per := map[int64]int{}
		for _, r := range rows {
			per[rowInt(r, "id")] = int(rowInt(r, "n"))
		}
		if len(per) > 0 {
			p.Tables = append(p.Tables, objHostsTable(ctx, t, "ESXi hosts zoned with it", "HBAs zoned", per))
		}
		if zt := objZonesTable(ctx, t, wwpn, "Zones it is in"); len(zt.Rows) > 0 {
			p.Tables = append(p.Tables, zt)
		}
	}
	p.Actions = []ObjLink{{Name: "Impact if down", Href: "/impact?" + url.Values{"kind": {"arrayport"}, "value": {a + "/" + port}}.Encode()}}
	return p, nil
}

// srpReconcile sets the SRP's subscribed capacity (Unisphere) beside its
// storage groups' provisioned total (each device once, from the inventory),
// so the table's totals row and the About facts can be checked against each
// other, and says why they differ when they do (UX audit F89).
func srpReconcile(cp *Pool, tb ObjTable, nSRP int) (ObjFact, bool) {
	i := objColIdx(tb.Cols, "size")
	if cp == nil || cp.Subscribed <= 0 || i < 0 || tb.Totals == nil || tb.Totals[i].Num == nil {
		return ObjFact{}, false
	}
	prov := *tb.Totals[i].Num
	f := ObjFact{Label: "Its storage groups' devices", Value: fmt.Sprintf("%s provisioned, each device once (subscribed %s)", objBytes(prov), objBytes(cp.Subscribed)),
		Title: "The storage groups table's Provisioned total against Unisphere's subscribed capacity of the SRP"}
	if d := prov/cp.Subscribed - 1; d > 0.1 || d < -0.1 {
		f.Tone = "warn"
		why := "devices in no storage group, or an inventory older than the capacity numbers"
		if nSRP > 1 {
			why = "groups of the array's other SRPs (which SRP a group draws from is not read), devices in no storage group, or an inventory older than the capacity numbers"
		}
		f.Value += fmt.Sprintf(": %s apart. Likely %s.", ratioPct(math.Abs(d)), why)
	}
	return f, true
}

// pmaxWriteMBEst is each group's MB written a second: MBWritten where it is
// sent, else MB/s times writes over IOPS. Pure, for tests.
func pmaxWriteMBEst(wmb, mbs, w, io map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(mbs))
	for k, v := range wmb {
		out[k] = v
	}
	for k, m := range mbs {
		if _, ok := out[k]; ok {
			continue
		}
		if i := io[k]; i > 0 {
			if x, ok := w[k]; ok {
				out[k] = m * math.Min(1, x/i)
			}
		}
	}
	return out
}

// srdfFactText: "Synchronized, group 40 to PowerMax 000197900511", leaving
// out what Unisphere did not send (no ", group 40 to " with nothing after).
func srdfFactText(state, group, remote string) string {
	var parts []string
	if state != "" {
		parts = append(parts, state)
	}
	if group != "" {
		parts = append(parts, "group "+group+remoteText(remote))
	} else if remote != "" {
		parts = append(parts, strings.TrimPrefix(remoteText(remote), " "))
	}
	if len(parts) == 0 {
		return "set up (state not reported)"
	}
	return strings.Join(parts, ", ")
}

// remoteText: " to PowerMax 000197900511", or " (remote array not reported)".
func remoteText(remote string) string {
	if remote == "" {
		return " (remote array not reported)"
	}
	return " to " + arrayName(remote)
}

// portQueueFullLine: the ESXi hosts logged QUEUE FULL (D:0x28) or BUSY in
// the last hour for devices masked through this port. Its % busy is an
// average and hides the bursts that fill its command queue, so the page
// says the port answers QUEUE FULL, since when, and who drives it by peak
// (the top row of "Who drives the load"). ok false when no host logged one.
func (s *Server) portQueueFullLine(ctx context.Context, t *topology.Snapshot, a string, groups map[string]bool, talkers ObjTable) (ObjLine, bool) {
	if s.Events == nil || len(groups) == 0 {
		return ObjLine{}, false
	}
	set, err := s.eventSet(24 * time.Hour)
	if err != nil {
		return ObjLine{}, false
	}
	evs := set.Pick(events.Filter{Src: events.SrcESXi, Kinds: []string{events.KQueueFull}, Since: evalAt(ctx).Add(-time.Hour)})
	if len(evs) == 0 {
		return ObjLine{}, false
	}
	ph, args := sqlIn(keysOf(groups))
	rows, err := t.Rows(ctx, `SELECT DISTINCT lower(v.naa) AS naa FROM pmax_vol_sgs g JOIN pmax_volumes v ON v.id = g.volume
 WHERE v.array = ? AND g.sg IN (`+ph+`) AND v.naa IS NOT NULL AND v.naa != ''`, append([]any{a}, args...)...)
	if err != nil || len(rows) == 0 {
		return ObjLine{}, false
	}
	mine := map[string]bool{}
	for _, r := range rows {
		mine[rowStr(r, "naa")] = true
	}
	return queueFullLine(evs, mine, talkers)
}

// queueFullLine is portQueueFullLine's words. Pure, for tests.
func queueFullLine(evs []events.Event, mine map[string]bool, talkers ObjTable) (ObjLine, bool) {
	n := 0
	hosts := map[string]bool{}
	var first time.Time
	for _, e := range evs {
		if e.Kind != events.KQueueFull || !mine[strings.ToLower(e.NAA)] {
			continue
		}
		n++
		hosts[events.ShortHost(e.Host)] = true
		if first.IsZero() || e.Time.Before(first) {
			first = e.Time
		}
	}
	if n == 0 {
		return ObjLine{}, false
	}
	tone := "warn"
	if n >= qfBad {
		tone = "crit"
	}
	text := fmt.Sprintf("Hosts logged %d QUEUE FULL or BUSY answers (D:0x28, D:0x8) in the last hour for devices masked through this port, from %d %s, first at %s: "+
		"this port's command queue fills in bursts that its %% busy, an average, does not show", n, len(hosts), plural2(len(hosts), "host", "hosts"), first.Local().Format("15:04"))
	if len(talkers.Rows) > 0 && len(talkers.Rows[0].Cells) > 2 && talkers.Rows[0].Cells[2].Num != nil {
		top := talkers.Rows[0].Cells
		text += fmt.Sprintf(". Busiest by peak: VM %s (%s IOPS in its worst moment of the hour; Who drives the load below)", top[0].Text, humanNum(*top[2].Num))
	}
	return ObjLine{Tone: tone, Text: text + "."}, true
}
