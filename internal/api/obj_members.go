package api

import (
	"context"
	"math"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/ontap"
	"github.com/peleg2312/sanset/internal/topology"
)

// Per-member graphs on object pages: one line per LUN of a volume, per
// device of a storage group, per volume of a pool, per port of a director,
// per VM of a LUN. Each chart is one query grouped by the member, so a
// page with 300 LUNs still costs three queries. The busiest members get a
// line; the rest are counted (Others).

// ObjSeriesLine is one member's history on a member chart.
type ObjSeriesLine struct {
	Name           string
	Href           string `json:",omitempty"`
	Points         [][2]float64
	Now, Avg, Peak float64
}

// ObjSeriesSet is one member chart: a metric with a line per member.
type ObjSeriesSet struct {
	Key, Title, Unit string
	Tab              string `json:",omitempty"` // the page tab it is drawn on (graphs by default)
	Note             string `json:",omitempty"`
	Lines            []ObjSeriesLine
	Others           int `json:",omitempty"` // members with data not drawn (quieter than the drawn ones)
}

// memberSpec is one member chart to read. Each query answers one series per
// member (or several, folded by max: two pollers); the queries are then
// added up per member in Go (read + write), or taken by max when Max.
type memberSpec struct {
	Key, Title, Unit, Note string
	Qs                     []string
	Scale                  float64
	Name                   func(map[string]string) string
	Href                   func(name string) string
	Max                    bool
	Top                    int
}

// memberLabel names a member by one label.
func memberLabel(l string) func(map[string]string) string {
	return func(m map[string]string) string { return m[l] }
}

// objMemberSets reads every spec over rng and keeps the busiest lines.
func (s *Server) objMemberSets(ctx context.Context, specs []memberSpec, rng time.Duration) []ObjSeriesSet {
	if s.Metrics == nil || len(specs) == 0 {
		return nil
	}
	end := evalAt(ctx)
	step := max(rng/240, time.Minute).Truncate(time.Minute)
	out := make([]ObjSeriesSet, len(specs))
	var fns []func()
	for i, sp := range specs {
		fns = append(fns, func() { out[i] = s.memberSet(ctx, sp, end, rng, step) })
	}
	parallel(fns...)
	var res []ObjSeriesSet
	for _, x := range out {
		if len(x.Lines) > 0 {
			res = append(res, x)
		}
	}
	return res
}

func (s *Server) memberSet(ctx context.Context, sp memberSpec, end time.Time, rng, step time.Duration) ObjSeriesSet {
	set := ObjSeriesSet{Key: sp.Key, Title: sp.Title, Unit: sp.Unit, Note: sp.Note}
	sc := sp.Scale
	if sc == 0 {
		sc = 1
	}
	parts := make([]map[string]map[float64]float64, len(sp.Qs))
	var fns []func()
	for i, q := range sp.Qs {
		fns = append(fns, func() {
			ser, err := s.Metrics.QueryRange(ctx, q, end.Add(-rng), end, step)
			if err != nil {
				return
			}
			by := map[string]map[float64]float64{}
			for _, x := range ser {
				n := sp.Name(x.Labels)
				if n == "" {
					continue
				}
				if by[n] == nil {
					by[n] = map[float64]float64{}
				}
				for _, p := range x.Points {
					if math.IsNaN(p[1]) || math.IsInf(p[1], 0) {
						continue
					}
					if v, ok := by[n][p[0]]; !ok || p[1] > v {
						by[n][p[0]] = p[1]
					}
				}
			}
			parts[i] = by
		})
	}
	parallel(fns...)
	all := map[string]map[float64]float64{}
	for _, by := range parts {
		for n, pts := range by {
			if all[n] == nil {
				all[n] = map[float64]float64{}
			}
			for t, v := range pts {
				if old, ok := all[n][t]; ok && sp.Max {
					all[n][t] = math.Max(old, v)
				} else {
					all[n][t] += v
				}
			}
		}
	}
	lines := make([]ObjSeriesLine, 0, len(all))
	for n, pts := range all {
		l := memberLine(n, pts, sc)
		if len(l.Points) == 0 {
			continue
		}
		if sp.Href != nil {
			l.Href = sp.Href(n)
		}
		lines = append(lines, l)
	}
	// Rank by max(Now, Avg): a member that jumped in the last minutes (an
	// incident, a game) must not fall under steady busy members, while the
	// legend shows its current value. Avg breaks ties.
	rank := func(l ObjSeriesLine) float64 { return math.Max(l.Now, l.Avg) }
	sort.Slice(lines, func(i, j int) bool {
		if ri, rj := rank(lines[i]), rank(lines[j]); ri != rj {
			return ri > rj
		}
		if lines[i].Avg != lines[j].Avg {
			return lines[i].Avg > lines[j].Avg
		}
		return lines[i].Name < lines[j].Name
	})
	top := sp.Top
	if top <= 0 {
		top = 20
	}
	if len(lines) > top {
		set.Others = len(lines) - top
		lines = lines[:top]
	}
	set.Lines = lines
	return set
}

// memberLine is one member's points in time order with now, average and peak.
func memberLine(name string, pts map[float64]float64, sc float64) ObjSeriesLine {
	l := ObjSeriesLine{Name: name, Points: make([][2]float64, 0, len(pts))}
	for t, v := range pts {
		l.Points = append(l.Points, [2]float64{t, v * sc})
	}
	if len(l.Points) == 0 {
		return l
	}
	sort.Slice(l.Points, func(i, j int) bool { return l.Points[i][0] < l.Points[j][0] })
	var sum float64
	for _, p := range l.Points {
		sum += p[1]
		l.Peak = math.Max(l.Peak, p[1])
	}
	l.Avg = sum / float64(len(l.Points))
	l.Now = l.Points[len(l.Points)-1][1]
	return l
}

// objTableMembers is the first column of a page table: each row's name and link.
func objTableMembers(p *ObjPage, key string) (names []string, href map[string]string) {
	href = map[string]string{}
	for _, tb := range p.Tables {
		if tb.Key != key {
			continue
		}
		for _, r := range tb.Rows {
			if len(r.Cells) == 0 || r.Cells[0].Text == "" {
				continue
			}
			c := r.Cells[0]
			names = append(names, c.Text)
			if c.Href != "" {
				href[c.Text] = c.Href
			}
		}
	}
	return names, href
}

func hrefFrom(m map[string]string) func(string) string {
	return func(n string) string { return m[n] }
}

// memberEnrichers add member charts to a kind's page after its builder ran.
var memberEnrichers = map[string]func(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, p *ObjPage) []memberSpec{
	"netapp-volume": func(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, p *ObjPage) []memberSpec {
		names, href := objTableMembers(p, "luns")
		if len(names) == 0 {
			return nil
		}
		ls := naLUNSel([]string{q.Get("cluster")}, []string{p.Name}, names)
		name := func(l map[string]string) string {
			n := ontap.LUNLabels(l)["lun"]
			return n[strings.LastIndex(n, "/")+1:]
		}
		by := "max by (" + naLUNBy + ") "
		plain := func(m string) string { return m + ls }
		return []memberSpec{
			{Key: "lun-lat", Title: "Write latency of each LUN", Unit: "ms", Name: name, Href: hrefFrom(href), Max: true,
				Qs: []string{by + latAlt("lun_avg_write_latency", plain) + " / 1000"}},
			{Key: "lun-iops", Title: "IOPS of each LUN", Unit: "iops", Name: name, Href: hrefFrom(href),
				Qs: []string{by + naOps(plain)}},
			{Key: "lun-mbps", Title: "Throughput of each LUN", Unit: "MB/s", Name: name, Href: hrefFrom(href), Scale: 1.0 / 1048576,
				Qs: []string{by + "(lun_read_data" + ls + ")", by + "(lun_write_data" + ls + ")"}},
		}
	},
	"netapp-aggr": func(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, p *ObjPage) []memberSpec {
		names, href := objTableMembers(p, "volumes")
		if len(names) == 0 {
			return nil
		}
		vs := "{cluster=" + promQ(q.Get("cluster")) + ",volume=~" + metricRE(names) + "}"
		by := "max by (cluster, svm, vserver, volume) "
		return []memberSpec{
			{Key: "vol-iops", Title: "IOPS of each volume", Unit: "iops", Name: memberLabel("volume"), Href: hrefFrom(href),
				Qs: []string{by + "(volume_total_ops" + vs + ")"}},
			{Key: "vol-lat", Title: "Latency of each volume", Unit: "ms", Name: memberLabel("volume"), Href: hrefFrom(href), Max: true,
				Qs: []string{by + "(volume_avg_latency" + vs + ") / 1000"}},
		}
	},
	"netapp-node": func(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, p *ObjPage) []memberSpec {
		nl := "{cluster=" + promQ(q.Get("cluster")) + ",node=" + promQ(q.Get("node")) + "}"
		_, lifs := objTableMembers(p, "lifs")
		return []memberSpec{
			{Key: "port-busy", Title: "How busy each FC port is", Unit: "%", Name: memberLabel("port"), Max: true,
				Qs: []string{"max by (port) (fcp_util_percent" + nl + ")"}},
			{Key: "lif-iops", Title: "IOPS of each LIF", Unit: "iops", Name: memberLabel("lif"), Href: hrefFrom(lifs),
				Qs: []string{"max by (svm, lif) (fcp_lif_total_ops" + nl + ")"}},
		}
	},
	"pmax-sg": func(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, p *ObjPage) []memberSpec {
		names, href := objTableMembers(p, "devices")
		if len(names) == 0 || len(names) > 600 {
			return nil
		}
		ds := "{array=" + promQ(q.Get("array")) + ",device=~" + metricRE(names) + "}"
		by := "max by (device) "
		return []memberSpec{
			{Key: "dev-lat", Title: "Write latency of each device", Unit: "ms", Name: memberLabel("device"), Href: hrefFrom(href), Max: true,
				Qs: []string{by + "(sanset_powermax_device_write_response_time" + ds + ")"}},
			{Key: "dev-iops", Title: "IOPS of each device", Unit: "iops", Name: memberLabel("device"), Href: hrefFrom(href),
				Qs: []string{by + "(sanset_powermax_device_io_rate" + ds + ")"}},
			{Key: "dev-mbps", Title: "Throughput of each device", Unit: "MB/s", Name: memberLabel("device"), Href: hrefFrom(href),
				Qs: []string{by + "(sanset_powermax_device_host_mbs" + ds + ")"}},
		}
	},
	"pmax-srp": func(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, p *ObjPage) []memberSpec {
		names, href := objTableMembers(p, "groups")
		if len(names) == 0 {
			return nil
		}
		gs := "{array=" + promQ(q.Get("array")) + ",id=~" + metricRE(names) + "}"
		return []memberSpec{
			{Key: "sg-iops", Title: "IOPS of each storage group", Unit: "iops", Name: memberLabel("id"), Href: hrefFrom(href),
				Qs: []string{"max by (id) (sanset_powermax_storage_group_host_ios" + gs + ")"}},
			{Key: "sg-lat", Title: "Write latency of each storage group", Unit: "ms", Name: memberLabel("id"), Href: hrefFrom(href), Max: true,
				Qs: []string{"max by (id) (sanset_powermax_storage_group_write_response_time" + gs + ")"}},
		}
	},
	"pmax-director": func(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, p *ObjPage) []memberSpec {
		names, href := objTableMembers(p, "ports")
		if len(names) == 0 {
			return nil
		}
		ps := "{array=" + promQ(q.Get("array")) + ",id=~" + metricRE(names) + "}"
		return append([]memberSpec{
			{Key: "port-busy", Title: "How busy each port is", Unit: "%", Name: memberLabel("id"), Href: hrefFrom(href), Max: true,
				Qs: []string{"max by (id) (sanset_powermax_fe_port_percent_busy" + ps + ")"}},
			{Key: "port-mbps", Title: "Throughput of each port", Unit: "MB/s", Name: memberLabel("id"), Href: hrefFrom(href),
				Qs: []string{"max by (id) (sanset_powermax_fe_port_host_mbs" + ps + ")"}},
		}, pmaxTopDevMembers(q, p)...)
	},
	"pmax-port": func(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, p *ObjPage) []memberSpec {
		return pmaxTopDevMembers(q, p)
	},
	"pflex-pool":   pfVolumeMembers,
	"pflex-pd":     pfVolumeMembers,
	"pflex-system": pfVolumeMembers,
	"vast-view":    vastVolumeMembers,
	"vast-cluster": vastVolumeMembers,
}

func pfVolumeMembers(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, p *ObjPage) []memberSpec {
	names, href := objTableMembers(p, "volumes")
	if len(names) == 0 {
		return nil
	}
	vs := "{system=" + promQ(q.Get("system")) + ",volume=~" + metricRE(names) + "}"
	by := "max by (volume) "
	return []memberSpec{
		{Key: "vol-lat", Title: "Write latency of each volume", Unit: "ms", Name: memberLabel("volume"), Href: hrefFrom(href), Max: true,
			Qs: []string{by + "(sanset_powerflex_volume_write_latency_ms" + vs + ")"}},
		{Key: "vol-iops", Title: "IOPS of each volume", Unit: "iops", Name: memberLabel("volume"), Href: hrefFrom(href),
			Qs: []string{by + "(sanset_powerflex_volume_read_iops" + vs + ")", by + "(sanset_powerflex_volume_write_iops" + vs + ")"}},
		{Key: "vol-mbps", Title: "Throughput of each volume", Unit: "MB/s", Name: memberLabel("volume"), Href: hrefFrom(href), Scale: 1.0 / 1048576,
			Qs: []string{by + "(sanset_powerflex_volume_read_bytes_per_second" + vs + ")", by + "(sanset_powerflex_volume_write_bytes_per_second" + vs + ")"}},
	}
}

func vastVolumeMembers(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, p *ObjPage) []memberSpec {
	names, href := objTableMembers(p, "volumes")
	if len(names) == 0 {
		return nil
	}
	vs := "{cluster=" + promQ(q.Get("cluster")) + ",volume=~" + metricRE(names) + "}"
	by := "max by (volume) "
	return []memberSpec{
		{Key: "vol-lat", Title: "Write latency of each volume", Unit: "ms", Name: memberLabel("volume"), Href: hrefFrom(href), Max: true,
			Qs: []string{by + "(sanset_vast_volume_write_latency_ms" + vs + ")"}},
		{Key: "vol-iops", Title: "IOPS of each volume", Unit: "iops", Name: memberLabel("volume"), Href: hrefFrom(href),
			Qs: []string{by + "(sanset_vast_volume_read_iops" + vs + ")", by + "(sanset_vast_volume_write_iops" + vs + ")"}},
	}
}

// vmMemberSpecs is a line per VM of the page's "vms" table (what each VM
// feels and does), for every page that lists VMs.
func vmMemberSpecs(p *ObjPage) []memberSpec {
	var vcs, vms []string
	href := map[string]string{}
	for _, tb := range p.Tables {
		if tb.Key != "vms" {
			continue
		}
		for _, r := range tb.Rows {
			if len(r.Cells) == 0 {
				continue
			}
			vc, vm, ok := vmOfHref(r.Cells[0].Href)
			if !ok {
				continue
			}
			vcs, vms = append(vcs, vc), append(vms, vm)
			href[vc+"/"+vm] = r.Cells[0].Href
		}
	}
	if len(vms) == 0 {
		return nil
	}
	if len(vms) > 400 { // the table is busiest first
		vcs, vms = vcs[:400], vms[:400]
	}
	sel := "{vc=~" + metricRE(uniq(vcs)) + ",vm=~" + metricRE(uniq(vms)) + "}"
	name := func(l map[string]string) string {
		if href[l["vc"]+"/"+l["vm"]] == "" {
			return ""
		}
		return l["vm"]
	}
	hr := func(n string) string {
		for k, h := range href {
			if strings.HasSuffix(k, "/"+n) {
				return h
			}
		}
		return ""
	}
	by := "max by (vc, vm) "
	return []memberSpec{
		{Key: "vm-lat", Title: "Write latency each VM feels", Unit: "ms", Name: name, Href: hr, Max: true, Top: 15,
			Qs: []string{by + "(sanset_vm_write_latency_ms" + sel + ")"}},
		{Key: "vm-iops", Title: "IOPS of each VM", Unit: "iops", Name: name, Href: hr, Top: 15,
			Qs: []string{by + "(sanset_vm_read_iops" + sel + ")", by + "(sanset_vm_write_iops" + sel + ")"}},
		// MB/s: a VM streaming large I/O stands out here while its IOPS look ordinary (Aria KB/s).
		{Key: "vm-mbps", Title: "Throughput of each VM", Unit: "MB/s", Name: name, Href: hr, Top: 15, Scale: 1.0 / 1024,
			Qs: []string{by + "(sanset_vm_read_kbps" + sel + ")", by + "(sanset_vm_write_kbps" + sel + ")"}},
	}
}

// vmOfHref is the vCenter and VM name of a /vms/<vc>/<vm> address.
func vmOfHref(h string) (vc, vm string, ok bool) {
	rest, found := strings.CutPrefix(h, "/vms/")
	if !found {
		return "", "", false
	}
	a, b, found := strings.Cut(rest, "/")
	if !found {
		return "", "", false
	}
	vc, err1 := url.PathUnescape(a)
	vm, err2 := url.PathUnescape(b)
	return vc, vm, err1 == nil && err2 == nil && vc != "" && vm != ""
}

// objAddMembers adds the member charts of a built page (called by the handler).
func (s *Server) objAddMembers(ctx context.Context, t *topology.Snapshot, kind string, q url.Values, p *ObjPage, rng time.Duration) {
	s.objAddExtras(ctx, t, kind, q, p)
	var specs []memberSpec
	if f := memberEnrichers[kind]; f != nil {
		specs = f(ctx, s, t, q, p)
	}
	specs = append(specs, vmMemberSpecs(p)...)
	sets := s.objMemberSets(ctx, specs, rng)
	for i := range sets {
		switch k := sets[i].Key; {
		case strings.HasPrefix(k, "vm-"):
			sets[i].Tab = "vms"
		case strings.HasPrefix(k, "port-"), strings.HasPrefix(k, "lif-"):
			sets[i].Tab = "ports"
		default:
			sets[i].Tab = "members"
		}
	}
	p.Series = append(p.Series, sets...)
}

// objLUNVMs answers lun-vms: the VMs on one device (NAA) with a line each,
// for the LUN page (which has its own layout).
func objLUNVMs(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
	naa := q.Get("naa")
	if naa == "" {
		return nil, objBad("naa is needed")
	}
	vms, err := vmsOnDevices(ctx, t, []string{naa})
	if err != nil {
		return nil, err
	}
	p := &ObjPage{Kind: "lun-vms", KindLabel: "VMs on a LUN", Name: naa, Verdict: ObjVerdict{Tone: "info", Title: "VMs on this LUN"}}
	p.Tables = append(p.Tables, s.objTopVMsOn(ctx, t, vms, []string{naa}, 0, false, ""))
	return p, nil
}

func init() {
	regObj("lun-vms", objLUNVMs)
}

// pmaxTopDevMembers: IOPS of each of the busiest devices behind a director or
// front-end port (the "topdevs" table, obj_pmaxslo.go).
func pmaxTopDevMembers(q url.Values, p *ObjPage) []memberSpec {
	names, href := objTableMembers(p, "topdevs")
	if len(names) == 0 {
		return nil
	}
	ds := "{array=" + promQ(q.Get("array")) + ",device=~" + metricRE(names) + "}"
	return []memberSpec{{Key: "topdev-iops", Title: "IOPS of its busiest devices", Unit: "iops", Name: memberLabel("device"), Href: hrefFrom(href),
		Qs: []string{"max by (device) (sanset_powermax_device_io_rate" + ds + ")"}}}
}
