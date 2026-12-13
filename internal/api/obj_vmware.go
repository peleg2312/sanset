package api

// VMware object pages (docs/objects.md): a datastore, a vCenter and a
// vSphere cluster. A datastore shows the array's numbers for its device and
// its VMs' numbers on one chart, so "the datastore says 20 ms, the VMs 1 ms"
// is either explained (array time vs guest time, average vs worst VM) or
// visibly wrong.

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

func init() {
	regObj("datastore", objDatastore)
	regObj("vcenter", objVCenter)
	regObj("vm-cluster", objVMCluster)
}

// storageObjLink is the page of the array object behind a device: NetApp
// volume, PowerMax storage group or PowerFlex volume, else its array.
func storageObjLink(d *topology.LUNDetail) (ObjLink, bool) {
	switch {
	case d.NetApp != nil:
		n := d.NetApp
		return ObjLink{Kind: "NetApp volume", Name: n.Volume, Href: objHref("netapp-volume", "cluster", n.Cluster, "svm", n.SVM, "volume", n.Volume)}, true
	case d.PowerMax != nil && len(d.PowerMax.StorageGroups) > 0:
		return ObjLink{Kind: "Storage group", Name: d.PowerMax.StorageGroups[0], Href: objHref("pmax-sg", "array", d.PowerMax.Array, "sg", d.PowerMax.StorageGroups[0])}, true
	case d.PowerFlex != nil:
		return ObjLink{Kind: "PowerFlex volume", Name: d.PowerFlex.Name, Href: objHref("pflex-volume", "system", d.PowerFlex.System, "volume", d.PowerFlex.Name)}, true
	}
	return ObjLink{}, false
}

// arrayOf names the array behind a device and its page.
func devArrayOf(d *topology.LUNDetail) (name, platform string) {
	switch {
	case d.NetApp != nil:
		return d.NetApp.Cluster, "netapp"
	case d.PowerMax != nil:
		return d.PowerMax.Array, "powermax"
	case d.PowerFlex != nil:
		return d.PowerFlex.System, "powerflex"
	case d.VAST != nil:
		return d.VAST.Cluster, "vast"
	}
	return "", ""
}

func arrayHrefOf(name string) string { return "/arrays/" + url.PathEscape(name) }

// deviceSpecs are the array's numbers for one device: latency (the device's
// own where it has them, else its storage group / volume), IOPS and MB/s.
func deviceSpecs(d *topology.LUNDetail, what string) []metricSpec {
	var out []metricSpec
	o, ok := deviceLatObj(d)
	if dev, dok := deviceOwnObj(d); dok {
		o, ok = dev, true
	}
	if ok {
		src := o.Label
		out = append(out,
			metricSpec{Key: "dev_w", Label: fmt.Sprintf("Array write latency (%s)", src), Unit: "ms", Group: "latency", Q: o.write, Warn: lim().SlowMs, Note: "measured by the array: from the I/O arriving to the answer"},
			metricSpec{Key: "dev_r", Label: fmt.Sprintf("Array read latency (%s)", src), Unit: "ms", Group: "latency", Q: o.read})
	}
	if sp, ok := loadSpecOf(d, false); ok {
		w := func(m string) string { return "max(" + m + sp.sel + ")" }
		scope := what
		if sp.Scope == "group" {
			scope = "its storage group " + sp.Object
		}
		if sp.iops != nil {
			out = append(out, metricSpec{Key: "dev_iops", Label: "Array IOPS (" + scope + ")", Unit: "iops", Group: "iops", Q: sp.iops(w)})
		}
		// MB/s from the source's own unit, scaled here (no arithmetic in the query: one form for every reader).
		switch {
		case d.PowerMax != nil && sp.Scope == "group":
			out = append(out, metricSpec{Key: "dev_mbps", Label: "Array MB/s (" + scope + ")", Unit: "MB/s", Group: "mbps", Q: w("sanset_powermax_storage_group_host_mbs")})
		case d.PowerMax != nil:
			out = append(out, metricSpec{Key: "dev_mbps", Label: "Array MB/s (" + scope + ")", Unit: "MB/s", Group: "mbps", Q: w("sanset_powermax_device_host_mbs")})
		case d.PowerFlex != nil:
			out = append(out, metricSpec{Key: "dev_mbps", Label: "Array MB/s (" + scope + ")", Unit: "MB/s", Group: "mbps", Scale: 1e-6,
				Q: "sum(sanset_powerflex_volume_read_bytes_per_second" + sp.sel + ") + sum(sanset_powerflex_volume_write_bytes_per_second" + sp.sel + ")"})
		case d.NetApp != nil:
			out = append(out, metricSpec{Key: "dev_mbps", Label: "Array MB/s (" + scope + ")", Unit: "MB/s", Group: "mbps", Scale: 1e-6,
				Q: "sum(max by (" + naLUNBy + ") (lun_read_data" + sp.sel + ")) + sum(max by (" + naLUNBy + ") (lun_write_data" + sp.sel + "))"})
		}
	}
	return out
}

// objFold reads q (one series per VM) over rng and folds the VMs at each
// time: the median and the worst. The answer is two metrics.
func (s *Server) objFold(ctx context.Context, q string, rng time.Duration, key, label, unit, group string) []ObjMetric {
	if s.Metrics == nil {
		return nil
	}
	end := evalAt(ctx)
	step := max(rng/240, time.Minute).Truncate(time.Minute)
	ser, err := s.Metrics.QueryRange(ctx, q, end.Add(-rng), end, step)
	if err != nil || len(ser) == 0 {
		return nil
	}
	by := map[float64][]float64{}
	for _, x := range ser {
		for _, p := range x.Points {
			if !math.IsNaN(p[1]) && !math.IsInf(p[1], 0) {
				by[p[0]] = append(by[p[0]], p[1])
			}
		}
	}
	ts := make([]float64, 0, len(by))
	for t := range by {
		ts = append(ts, t)
	}
	sort.Float64s(ts)
	med, worst := ObjMetric{Key: key + "_med", Label: label + ", median VM", Unit: unit, Group: group, Note: "the middle VM: half the VMs on it are slower"},
		ObjMetric{Key: key + "_max", Label: label + ", slowest VM", Unit: unit, Group: group}
	for _, t := range ts {
		v := by[t]
		sort.Float64s(v)
		med.Points = append(med.Points, [2]float64{t, v[len(v)/2]})
		worst.Points = append(worst.Points, [2]float64{t, v[len(v)-1]})
	}
	out := []ObjMetric{}
	for _, m := range []*ObjMetric{&med, &worst} {
		if len(m.Points) == 0 {
			continue
		}
		var sum float64
		peak, at := math.Inf(-1), 0.0
		for _, p := range m.Points {
			sum += p[1]
			if p[1] > peak {
				peak, at = p[1], p[0]
			}
		}
		m.Now, m.Avg, m.Peak, m.PeakAt = fp(m.Points[len(m.Points)-1][1]), fp(sum/float64(len(m.Points))), fp(peak), int64(at)
		m.Tone = "ok"
		if *m.Now >= lim().SlowMs && unit == "ms" {
			m.Tone = "warn"
		}
		out = append(out, *m)
	}
	return out
}

// vmTotalSpecs are the Totals row of a set of VMs (sel names them): read and
// write IOPS and MB/s summed, read and write latency weighted by each VM's
// read or write IOPS (Aria or vCenter, the VMs' whole load: datastores and RDMs).
func vmTotalSpecs(sel string) []metricSpec {
	by := func(m string) string { return "max by (vc, vm) (sanset_vm_" + m + sel + ")" }
	th := lim()
	return []metricSpec{
		{Key: "t_riops", Label: "Read IOPS", Unit: "iops", Group: "iops", Total: true, Q: "sum(" + by("read_iops") + ")"},
		{Key: "t_wiops", Label: "Write IOPS", Unit: "iops", Group: "iops", Total: true, Q: "sum(" + by("write_iops") + ")"},
		{Key: "t_rmbps", Label: "Read MB/s", Unit: "MB/s", Group: "mbps", Total: true, Q: "sum(" + by("read_kbps") + ")", Scale: 1.0 / 1024},
		{Key: "t_wmbps", Label: "Write MB/s", Unit: "MB/s", Group: "mbps", Total: true, Q: "sum(" + by("write_kbps") + ")", Scale: 1.0 / 1024},
		{Key: "t_rlat", Label: "Read latency", Unit: "ms", Group: "latency", Total: true, Warn: th.SlowMs, Bad: 4 * th.SlowMs,
			Q: wavgQ(by("read_latency_ms"), by("read_iops"))},
		{Key: "t_wlat", Label: "Write latency", Unit: "ms", Group: "latency", Total: true, Warn: th.SlowMs, Bad: 4 * th.SlowMs,
			Q: wavgQ(by("write_latency_ms"), by("write_iops"))},
	}
}

// vmSel is a selector for these VMs of one or more vCenters (at most 600 names).
func objVMSel(vms []objVM) string {
	vcs, names := map[string]bool{}, map[string]bool{}
	for _, v := range vms {
		vcs[v.VC], names[v.Name] = true, true
	}
	if len(names) > 600 {
		return "{vc=~" + metricRE(keysOf(vcs)) + "}"
	}
	return "{vc=~" + metricRE(keysOf(vcs)) + ",vm=~" + metricRE(keysOf(names)) + "}"
}

func objDatastore(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	vc, name := q.Get("vc"), q.Get("name")
	if name == "" {
		return nil, objBad("name is required")
	}
	rows, err := t.Rows(ctx, `SELECT d.id, c.name AS vc, d.name, d.naa, COALESCE(d.ds_cluster,'') AS dsc, COALESCE(d.size_bytes,0) AS size, COALESCE(d.url,'') AS url, d.not_san
  FROM datastores d JOIN vcenters c ON c.id = d.vc_id WHERE d.name = ? AND (? = '' OR c.name = ?) ORDER BY c.name LIMIT 2`, name, vc, vc)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errObjNotFound
	}
	r := rows[0]
	vc = rowStr(r, "vc")
	id := rowInt(r, "id")
	p := &ObjPage{Kind: "datastore", KindLabel: "Datastore", Name: name}
	devs, err := t.Rows(ctx, `SELECT naa FROM ds_devices WHERE ds_id = ? ORDER BY naa = ? DESC, naa`, id, rowStr(r, "naa"))
	if err != nil {
		return nil, err
	}
	var naas []string
	for _, d := range devs {
		naas = append(naas, rowStr(d, "naa"))
	}
	if len(naas) == 0 && rowStr(r, "naa") != "" {
		naas = []string{rowStr(r, "naa")}
	}
	// Its compute cluster: where the hosts that mount it are.
	cl, _ := t.Rows(ctx, `SELECT h.cluster, count(*) AS n FROM host_luns hl JOIN luns l ON l.id = hl.lun_id JOIN hosts h ON h.id = hl.host_id
  WHERE l.naa = ? GROUP BY h.cluster ORDER BY n DESC`, rowStr(r, "naa"))
	p.Up = []ObjLink{{Kind: "vCenter", Name: vc, Href: objHref("vcenter", "name", vc)}}
	if len(cl) > 0 && rowStr(cl[0], "cluster") != "" {
		c := rowStr(cl[0], "cluster")
		p.Up = append(p.Up, ObjLink{Kind: "Cluster", Name: c, Href: objHref("vm-cluster", "vc", vc, "cluster", c)})
	}
	if dsc := rowStr(r, "dsc"); dsc != "" {
		p.Up = append(p.Up, ObjLink{Kind: "Datastore cluster", Name: dsc, Href: dsClusterHref(vc, dsc)})
	}
	kind := "VMFS"
	if ns := rowStr(r, "not_san"); ns != "" {
		kind = "NFS"
		if strings.Contains(strings.ToLower(ns), "vsan") {
			kind = "vSAN"
		}
	} else if len(naas) == 0 {
		kind = "not on a SAN device (NFS, vSAN or vVols)"
	}
	p.Facts = append(p.Facts, ObjFact{Label: "Type", Value: kind}, ObjFact{Label: "vCenter", Value: vc, Href: objHref("vcenter", "name", vc)})
	size := rowFloat(r, "size")
	live := s.dsSpaceLive(ctx, vc, name) // vCenter's free space now, the series the VM's diagnosis reads
	if live != nil && live.capacity > 0 {
		size = live.capacity
	}
	if size > 0 {
		p.Facts = append(p.Facts, ObjFact{Label: "Size", Value: objBytes(size)})
	}
	dsSpaceFacts(ctx, t, p, id, size, rowStr(r, "naa"), live)
	var head *topology.LUNDetail
	for i, naa := range naas {
		d, err := t.LUN(ctx, naa)
		lbl := "Device"
		if len(naas) > 1 {
			lbl = fmt.Sprintf("Extent %d", i+1)
		}
		p.Facts = append(p.Facts, ObjFact{Label: lbl, Value: naa, Href: "/luns/" + url.PathEscape(naa)})
		if err != nil || d == nil {
			continue
		}
		if head == nil {
			head = d
		}
		if a, pl := devArrayOf(d); a != "" {
			p.Facts = append(p.Facts, ObjFact{Label: "Array (" + pl + ")", Value: a, Href: arrayHrefOf(a)})
		}
		if l, ok := storageObjLink(d); ok {
			p.Facts = append(p.Facts, ObjFact{Label: l.Kind, Value: l.Name, Href: l.Href})
			if i == 0 {
				p.Up = append(p.Up, l)
			}
		}
		if d.NetApp != nil && d.NetApp.Aggr != "" {
			p.Facts = append(p.Facts, ObjFact{Label: "Aggregate", Value: d.NetApp.Aggr, Href: objHref("netapp-aggr", "cluster", d.NetApp.Cluster, "aggr", d.NetApp.Aggr)})
		}
	}
	if len(naas) > 0 {
		p.Actions = append(p.Actions, ObjLink{Name: "Open its LUN", Href: "/luns/" + url.PathEscape(naas[0])})
	}
	p.Actions = append(p.Actions, ObjLink{Name: "VMs in the list", Href: "/vms?q=" + url.QueryEscape(name) + "&vc=" + url.QueryEscape(vc)})
	if u := rowStr(r, "url"); u != "" {
		p.Facts = append(p.Facts, ObjFact{Label: "vSphere Client", Value: "open", Href: u})
	}

	// VMs on it: every VM with a disk here (home or not), not only the VMs whose home it is.
	vmRows, err := t.Rows(ctx, `SELECT c.name AS vc, v.name AS vm, v.host_name AS host FROM vm_datastores vd JOIN vms v ON v.id = vd.vm_id JOIN vcenters c ON c.id = v.vc_id WHERE vd.ds_id = ?`, id)
	if err != nil {
		return nil, err
	}
	var vms []objVM
	for _, x := range vmRows {
		vms = append(vms, objVM{VC: rowStr(x, "vc"), Name: rowStr(x, "vm"), Host: rowStr(x, "host"), Via: name})
	}
	p.Sub = fmt.Sprintf("%d VMs on it", len(vms))

	// Numbers: the array's for its device, the VMs' from Aria, on one chart.
	var specs []metricSpec
	if head != nil {
		specs = deviceSpecs(head, "its device")
	}
	var fold []ObjMetric
	parallel(
		func() { p.Metrics = s.objMetrics(ctx, specs, rng) },
		func() {
			if len(vms) > 0 {
				fold = s.objFold(ctx, "max by (vc, vm) (sanset_vm_write_latency_ms"+objVMSel(vms)+")", rng, "vm_w", "VMs' write latency (Aria)", "ms", "latency")
			}
		},
	)
	p.Metrics = append(p.Metrics, fold...)
	p.Verdict = dsVerdict(p, len(vms))
	dio, dok := metricNow(p.Metrics, "dev_iops")
	tb := s.objTopVMsOn(ctx, t, vms, naas, dio, dok, "Every VM with a disk on this datastore. IOPS on it is an estimate: the VM's whole load split over its devices. VM IOPS and MB/s are each VM's whole load (Aria or vCenter), all its disks; write latency is what the VM feels (guest to array and back).")
	tb.Title = "VMs on this datastore, busiest first"
	objDropCol(&tb, "via") // every row would repeat this datastore's own name
	p.Tables = append(p.Tables, tb)

	// Hosts that mount it.
	if len(naas) > 0 {
		hs, err := t.Rows(ctx, `SELECT c.name AS vc, h.name, COALESCE(h.cluster,'') AS cluster,
  (SELECT count(*) FROM vms v JOIN vm_datastores vd ON vd.vm_id = v.id WHERE v.host_id = h.id AND vd.ds_id = ?) AS vms
  FROM host_luns hl JOIN luns l ON l.id = hl.lun_id JOIN hosts h ON h.id = hl.host_id JOIN vcenters c ON c.id = h.vc_id
  WHERE l.naa = ? ORDER BY vms DESC, h.name`, id, naas[0])
		if err == nil {
			ht := ObjTable{Key: "hosts", Title: "ESXi hosts that see it", Total: len(hs),
				Cols: []ObjCol{{Key: "host", Label: "Host"}, {Key: "cluster", Label: "Cluster"}, {Key: "vms", Label: "Its VMs on this datastore", Unit: "count"}}}
			for _, h := range hs {
				ht.Rows = append(ht.Rows, ObjRow{Cells: []ObjCell{cLink(rowStr(h, "name"), hostHref(rowStr(h, "vc"), rowStr(h, "name"))),
					cLink(rowStr(h, "cluster"), objHref("vm-cluster", "vc", rowStr(h, "vc"), "cluster", rowStr(h, "cluster"))), cNum(rowFloat(h, "vms"))}})
			}
			p.Tables = append(p.Tables, ht)
		}
	}
	p.Notes = []string{
		"Array latency is measured inside the array; a VM's latency is measured by ESXi for the whole trip (host queue, HBA, fabric, array). A VM can be slower than the array, never much faster.",
		"A slow datastore with fast VMs usually means the slow I/O belongs to one or two VMs or to a non-VM load (a backup, a clone): see the busiest VMs above.",
		"Aria and vCenter give each VM's whole load, not per disk: a VM with disks on other datastores too counts all of them.",
	}
	return p, nil
}

// dsVerdict explains the array number against the VMs' numbers.
func dsVerdict(p *ObjPage, nVMs int) ObjVerdict {
	get := func(k string) *ObjMetric {
		for i := range p.Metrics {
			if p.Metrics[i].Key == k {
				return &p.Metrics[i]
			}
		}
		return nil
	}
	v := objVerdictFrom(p)
	arr, med, worst := get("dev_w"), get("vm_w_med"), get("vm_w_max")
	if arr == nil || arr.Now == nil || med == nil || med.Now == nil {
		return v
	}
	a, m := *arr.Now, *med.Now
	w := m
	if worst != nil && worst.Now != nil {
		w = *worst.Now
	}
	slow := lim().SlowMs
	var line ObjLine
	switch {
	case a >= slow && m < slow:
		line = ObjLine{Tone: "warn", Text: fmt.Sprintf("The array answers its device in %s but the median VM feels %s (slowest %s): the array's time is driven by a few VMs or by I/O that is not a VM's (backup, clone, Storage vMotion). Look at the busiest VMs below.", fmtUnit(a, "ms"), fmtUnit(m, "ms"), fmtUnit(w, "ms"))}
	case m >= slow && a < slow && m >= 2*a:
		line = ObjLine{Tone: "crit", Text: fmt.Sprintf("The VMs feel %s but the array answers in %s: the time is lost above the array (host queues, HBAs, fabric).", fmtUnit(m, "ms"), fmtUnit(a, "ms"))}
	case a >= slow:
		line = ObjLine{Tone: "crit", Text: fmt.Sprintf("The array itself is slow for this datastore (%s) and the VMs feel it (median %s).", fmtUnit(a, "ms"), fmtUnit(m, "ms"))}
	default:
		line = ObjLine{Tone: "ok", Text: fmt.Sprintf("Array %s, median VM %s, slowest VM %s: they agree.", fmtUnit(a, "ms"), fmtUnit(m, "ms"), fmtUnit(w, "ms"))}
	}
	v.Lines = append([]ObjLine{line}, v.Lines...)
	if v.Tone == "ok" && line.Tone != "ok" {
		v.Tone = line.Tone
		v.Title = "Not normal: " + strings.SplitN(line.Text, ":", 2)[0] + "."
	}
	_ = nVMs
	return v
}

// slowVMs reads the VMs of a selector slower than the slow limit now, worst first.
func (s *Server) slowVMs(ctx context.Context, sel string, n int) ([][2]string, map[string]float64, int) {
	if s.Metrics == nil {
		return nil, nil, 0
	}
	m, err := s.instant(ctx, "max by (vc, vm) (avg_over_time(sanset_vm_write_latency_ms"+sel+"[15m]))", func(l map[string]string) string { return l["vc"] + "/" + l["vm"] })
	if err != nil {
		return nil, nil, 0
	}
	var keys []string
	for k, v := range m {
		if v >= lim().SlowMs {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return m[keys[i]] > m[keys[j]] })
	total := len(keys)
	if len(keys) > n {
		keys = keys[:n]
	}
	out := make([][2]string, 0, len(keys))
	for _, k := range keys {
		vc, vm, _ := strings.Cut(k, "/")
		out = append(out, [2]string{vc, vm})
	}
	return out, m, total
}

func slowTable(slow [][2]string, lat map[string]float64, total int) ObjTable {
	tb := ObjTable{Key: "slow", Title: "Slow VMs now", Total: max(total, len(slow)), Open: len(slow) > 0,
		Note: fmt.Sprintf("Write latency at or over %s (15-minute average), slowest first. Open a VM to see why.", fmtUnit(lim().SlowMs, "ms")),
		Cols: []ObjCol{{Key: "vm", Label: "VM"}, {Key: "lat", Label: "Write latency", Unit: "ms"}}}
	for _, x := range slow {
		v := lat[x[0]+"/"+x[1]]
		c := cNum(v)
		c.Tone = "warn"
		if v >= 4*lim().SlowMs {
			c.Tone = "crit"
		}
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cLink(x[1], vmHref(x[0], x[1])), c}})
	}
	objTotals(&tb) // slowest first: the first row is the worst of all of them
	if tb.Totals != nil && tb.Total > len(tb.Rows) {
		tb.Totals[0].Text = fmt.Sprintf("All %s slow VMs", humanCount(tb.Total))
	}
	return tb
}

func objVCenter(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	name := q.Get("name")
	rows, err := t.Rows(ctx, `SELECT id, name FROM vcenters WHERE name = ?`, name)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errObjNotFound
	}
	id := rowInt(rows[0], "id")
	p := &ObjPage{Kind: "vcenter", KindLabel: "vCenter", Name: name}
	cnt, _ := t.Rows(ctx, `SELECT (SELECT count(*) FROM hosts WHERE vc_id = ?) AS hosts, (SELECT count(*) FROM vms WHERE vc_id = ?) AS vms,
  (SELECT count(*) FROM datastores WHERE vc_id = ?) AS ds`, id, id, id)
	if len(cnt) > 0 {
		c := cnt[0]
		p.Sub = fmt.Sprintf("%d ESXi hosts, %d VMs, %d datastores", rowInt(c, "hosts"), rowInt(c, "vms"), rowInt(c, "ds"))
		p.Facts = append(p.Facts, ObjFact{Label: "ESXi hosts", Value: strconv.FormatInt(rowInt(c, "hosts"), 10), Href: "/vms?" + url.Values{"view": {"hosts"}, "vc": {name}}.Encode()},
			ObjFact{Label: "VMs", Value: strconv.FormatInt(rowInt(c, "vms"), 10), Href: "/vms?vc=" + url.QueryEscape(name)},
			ObjFact{Label: "Datastores", Value: strconv.FormatInt(rowInt(c, "ds"), 10), Href: "/luns?vc=" + url.QueryEscape(name)})
	}
	// Up: the site's VMs (or every vCenter's), so the page is not a dead end.
	p.Up = []ObjLink{{Kind: "Hosts and VMs", Name: "All vCenters", Href: "/vms"}}
	if site := siteOfObj(ctx, t, "vcenter", name); site != "" {
		p.Facts = append(p.Facts, ObjFact{Label: "Site", Value: site})
		p.Up = []ObjLink{{Kind: "Site", Name: site, Href: "/vms?site=" + url.QueryEscape(site)}}
	}
	p.Actions = []ObjLink{{Name: "Its VMs and hosts", Href: "/vms?vc=" + url.QueryEscape(name)}}
	sel := "{vc=" + strconv.Quote(name) + "}"
	var slow [][2]string
	var lat map[string]float64
	var nSlow int
	parallel(
		func() {
			p.Metrics = s.objFold(ctx, "max by (vc, vm) (sanset_vm_write_latency_ms"+sel+")", rng, "vm_w", "VMs' write latency (Aria)", "ms", "latency")
		},
		func() { slow, lat, nSlow = s.slowVMs(ctx, sel, 50) },
	)
	cls, _ := t.Rows(ctx, `SELECT COALESCE(h.cluster,'') AS cluster, count(DISTINCT h.id) AS hosts, (SELECT count(*) FROM vms v WHERE v.vc_id = ? AND v.cluster = COALESCE(h.cluster,'')) AS vms
  FROM hosts h WHERE h.vc_id = ? GROUP BY h.cluster ORDER BY h.cluster`, id, id)
	slowBy := slowByCluster(ctx, t, id, lat)
	ct := ObjTable{Key: "clusters", Title: "Clusters", Total: len(cls), Open: true,
		Cols: []ObjCol{{Key: "cluster", Label: "Cluster"}, {Key: "hosts", Label: "Hosts", Unit: "count", Agg: "sum"}, {Key: "vms", Label: "VMs", Unit: "count", Agg: "sum"},
			{Key: "slow", Label: "Slow VMs", Unit: "count", Agg: "sum", Title: "Every slow VM of the cluster (write latency at or over the slow limit, 15-minute average): adds up to the vCenter's slow count"}}}
	for _, c := range cls {
		n := slowBy[rowStr(c, "cluster")]
		sc := cNum(float64(n))
		row := ObjRow{Cells: []ObjCell{cLink(orBlank(rowStr(c, "cluster"), "(no cluster)"), objHref("vm-cluster", "vc", name, "cluster", rowStr(c, "cluster"))), cNum(rowFloat(c, "hosts")), cNum(rowFloat(c, "vms")), sc}}
		if n > 0 {
			sc.Tone = "warn"
			row.Cells[3] = sc
		}
		ct.Rows = append(ct.Rows, row)
	}
	slowList := "/vms?" + url.Values{"vc": {name}, "slow": {"1"}}.Encode()
	st := slowTable(slow, lat, nSlow)
	if st.Total > len(st.Rows) {
		st.More = slowList
	}
	p.Tables = append(p.Tables, st, ct)
	p.Tables = append(p.Tables, arraysTable(ctx, t, `h.vc_id = ?`, id))
	if len(slow) > 0 {
		// The line names all of them: it opens the list of them, not one VM.
		p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("%d VMs are slow now (write latency at or over %s)", nSlow, fmtUnit(lim().SlowMs, "ms")), Href: slowList, LinkText: "List them"})
	}
	p.Problems = append(p.Problems, issueLines(ctx, t, `vc = ?`, name)...)
	return p, nil
}

// slowByCluster counts every slow VM of a vCenter per cluster: lat holds
// every VM's write latency now (slowVMs), not only the slowest rows shown,
// so the column adds up to the vCenter's slow count.
func slowByCluster(ctx context.Context, t *topology.Snapshot, vcID int64, lat map[string]float64) map[string]int {
	out := map[string]int{}
	if len(lat) == 0 {
		return out
	}
	vr, _ := t.Rows(ctx, `SELECT c.name AS vc, v.name, COALESCE(v.cluster,'') AS cluster FROM vms v JOIN vcenters c ON c.id = v.vc_id WHERE v.vc_id = ?`, vcID)
	for _, x := range vr {
		if v, ok := lat[rowStr(x, "vc")+"/"+rowStr(x, "name")]; ok && v >= lim().SlowMs {
			out[rowStr(x, "cluster")]++
		}
	}
	return out
}

func orBlank(a, b string) string {
	if a == "" {
		return b
	}
	return a
}

// arraysTable: the arrays a set of hosts reaches, by the LUNs they see.
func arraysTable(ctx context.Context, t *topology.Snapshot, hostWhere string, args ...any) ObjTable {
	tb := ObjTable{Key: "arrays", Title: "Arrays they use",
		Cols: []ObjCol{{Key: "array", Label: "Array"}, {Key: "platform", Label: "Platform"}, {Key: "luns", Label: "LUNs seen", Unit: "count"}}}
	q := `SELECT a, pl, count(DISTINCT lun) AS n FROM (
  SELECT pv.array AS a, 'PowerMax' AS pl, hl.lun_id AS lun FROM host_luns hl JOIN hosts h ON h.id = hl.host_id JOIN pmax_volumes pv ON pv.lun_id = hl.lun_id WHERE ` + hostWhere + `
  UNION ALL SELECT ol.cluster, 'NetApp', hl.lun_id FROM host_luns hl JOIN hosts h ON h.id = hl.host_id JOIN ontap_luns ol ON ol.lun_id = hl.lun_id WHERE ` + hostWhere + `
  UNION ALL SELECT pf.system, 'PowerFlex', hl.lun_id FROM host_luns hl JOIN hosts h ON h.id = hl.host_id JOIN pflex_volumes pf ON pf.lun_id = hl.lun_id WHERE ` + hostWhere + `
) GROUP BY a, pl ORDER BY n DESC`
	all := append(append(append([]any{}, args...), args...), args...)
	rows, err := t.Rows(ctx, q, all...)
	if err != nil {
		return tb
	}
	for _, r := range rows {
		pl := map[string]string{"PowerMax": "powermax", "NetApp": "ontap", "PowerFlex": "powerflex"}[rowStr(r, "pl")]
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cLink(rowStr(r, "a"), arrHref(pl, rowStr(r, "a"))), cText(rowStr(r, "pl")), cNum(rowFloat(r, "n"))}})
	}
	tb.Total = len(tb.Rows)
	return tb
}

// issueLines are the snapshot's data problems for some objects (issues table).
func issueLines(ctx context.Context, t *topology.Snapshot, where string, args ...any) []ObjLine {
	rows, err := t.Rows(ctx, `SELECT kind, count(*) AS n, min(object) AS one FROM issues WHERE `+where+` GROUP BY kind ORDER BY n DESC LIMIT 8`, args...)
	if err != nil {
		return nil
	}
	var out []ObjLine
	for _, r := range rows {
		k := strings.ReplaceAll(rowStr(r, "kind"), "_", " ")
		if k != "" {
			k = strings.ToUpper(k[:1]) + k[1:]
		}
		out = append(out, ObjLine{Tone: "warn", Text: fmt.Sprintf("%s: %d (for example %s)", k, rowInt(r, "n"), rowStr(r, "one")), Href: "/checks?open=" + url.QueryEscape(rowStr(r, "kind")), LinkText: "Setup checks"})
	}
	return out
}

// siteOfObj is an object's site (data center), or "".
func siteOfObj(ctx context.Context, t *topology.Snapshot, kind, name string) string {
	if !t.HasTable(ctx, "object_sites") {
		return ""
	}
	rows, err := t.Rows(ctx, `SELECT site FROM object_sites WHERE kind = ? AND name = ? LIMIT 1`, kind, name)
	if err != nil || len(rows) == 0 {
		return ""
	}
	return rowStr(rows[0], "site")
}

func objVMCluster(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	vc, cl := q.Get("vc"), q.Get("cluster")
	rows, err := t.Rows(ctx, `SELECT h.id, c.name AS vc, h.name, (SELECT count(*) FROM vms v WHERE v.host_id = h.id) AS vms
  FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE COALESCE(h.cluster,'') = ? AND (? = '' OR c.name = ?) ORDER BY h.name`, cl, vc, vc)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errObjNotFound
	}
	vc = rowStr(rows[0], "vc")
	s.objPrefetchPairs(t)
	p := &ObjPage{Kind: "vm-cluster", KindLabel: "vSphere cluster", Name: orBlank(cl, "(no cluster)"),
		Up: []ObjLink{{Kind: "vCenter", Name: vc, Href: objHref("vcenter", "name", vc)}}}
	nVMs := 0
	for _, r := range rows {
		nVMs += int(rowInt(r, "vms"))
	}
	p.Sub = fmt.Sprintf("%d ESXi hosts, %d VMs", len(rows), nVMs)
	clusterReleaseFacts(ctx, t, p, vc, cl)
	p.Actions = []ObjLink{{Name: "Hosts in the list", Href: "/vms?view=hosts&vc=" + url.QueryEscape(vc) + "&cluster=" + url.QueryEscape(cl)},
		{Name: "Maintenance impact", Href: "/impact?kind=cluster&value=" + url.QueryEscape(vc+"/"+cl)}}
	sel := "{vc=" + strconv.Quote(vc) + "}"
	// The cluster's VMs: by name within the vCenter.
	vr, _ := t.Rows(ctx, `SELECT v.name, v.host_name FROM vms v JOIN vcenters c ON c.id = v.vc_id WHERE c.name = ? AND v.cluster = ?`, vc, cl)
	var vms []objVM
	in := map[string]bool{}
	for _, x := range vr {
		vms = append(vms, objVM{VC: vc, Name: rowStr(x, "name"), Host: rowStr(x, "host_name")})
		in[rowStr(x, "name")] = true
	}
	var slow [][2]string
	var lat map[string]float64
	if len(vms) > 0 {
		sel = objVMSel(vms)
		var tot []ObjMetric
		parallel(
			func() {
				p.Metrics = s.objFold(ctx, "max by (vc, vm) (sanset_vm_write_latency_ms"+sel+")", rng, "vm_w", "VMs' write latency (Aria)", "ms", "latency")
			},
			func() {
				if len(vms) <= 600 { // objVMSel names them; past that it is the whole vCenter
					tot = s.objMetrics(ctx, vmTotalSpecs(sel), rng)
				}
			},
			func() { slow, lat, _ = s.slowVMs(ctx, sel, 5000) })
		p.Metrics = append(tot, p.Metrics...)
		if len(vms) > 600 {
			p.Notes = append(p.Notes, fmt.Sprintf("Cluster totals are left out: its %d VMs are more than one query names (600).", len(vms)))
		}
	} else {
		slow, lat, _ = s.slowVMs(ctx, sel, 5000)
	}
	var mine [][2]string
	slowByHost := map[string]int{}
	hostOf := map[string]string{}
	for _, v := range vms {
		hostOf[v.Name] = v.Host
	}
	for _, x := range slow {
		if x[0] == vc && in[x[1]] {
			mine = append(mine, x)
			slowByHost[hostOf[x[1]]]++
		}
	}
	nMine := len(mine)
	if len(mine) > 50 {
		mine = mine[:50]
	}
	ht := ObjTable{Key: "hosts", Title: "ESXi hosts", Total: len(rows), Open: true,
		Cols: []ObjCol{{Key: "host", Label: "Host"}, {Key: "vms", Label: "VMs", Unit: "count"}, {Key: "slow", Label: "Slow VMs", Unit: "count"}}}
	for _, r := range rows {
		n := slowByHost[rowStr(r, "name")]
		sc := cNum(float64(n))
		if n > 0 {
			sc.Tone = "warn"
		}
		ht.Rows = append(ht.Rows, ObjRow{Cells: []ObjCell{cLink(rowStr(r, "name"), hostHref(vc, rowStr(r, "name"))), cNum(rowFloat(r, "vms")), sc}})
	}
	p.Tables = append(p.Tables, slowTable(mine, lat, nMine), ht)
	// Datastores the cluster's VMs use.
	ds, _ := t.Rows(ctx, `SELECT d.name, count(DISTINCT v.id) AS vms, COALESCE(d.size_bytes,0) AS size FROM vms v JOIN vcenters c ON c.id = v.vc_id
  JOIN vm_datastores vd ON vd.vm_id = v.id JOIN datastores d ON d.id = vd.ds_id WHERE c.name = ? AND v.cluster = ? GROUP BY d.id ORDER BY vms DESC`, vc, cl)
	dt := ObjTable{Key: "datastores", Title: "Datastores its VMs use", Total: len(ds),
		Cols: []ObjCol{{Key: "ds", Label: "Datastore"}, {Key: "vms", Label: "VMs of this cluster", Unit: "count"}, {Key: "size", Label: "Size", Unit: "bytes"}}}
	for _, d := range ds {
		dt.Rows = append(dt.Rows, ObjRow{Cells: []ObjCell{cLink(rowStr(d, "name"), objHref("datastore", "vc", vc, "name", rowStr(d, "name"))), cNum(rowFloat(d, "vms")), cNum(rowFloat(d, "size"))}})
	}
	p.Tables = append(p.Tables, dt, arraysTable(ctx, t, `h.vc_id = (SELECT id FROM vcenters WHERE name = ?) AND COALESCE(h.cluster,'') = ?`, vc, cl))
	if len(mine) > 0 {
		p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("%d VMs are slow now (write latency at or over %s)", nMine, fmtUnit(lim().SlowMs, "ms")), Href: vmHref(mine[0][0], mine[0][1]), LinkText: "Open the slowest, " + mine[0][1]})
	}
	// How far its hosts are from losing storage (UX audit F16): the
	// Failure pairs page's answer for this cluster.
	if lines, ok := s.clusterPairLines(ctx, t, vc, cl); ok {
		p.Problems = append(p.Problems, lines...)
	} else {
		p.Notes = append(p.Notes, "The failure-pair check (hosts one failure from losing storage) is still running: Failure pairs shows it when ready.")
	}
	return p, nil
}
