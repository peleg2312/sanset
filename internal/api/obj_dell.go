package api

// Shared helpers of the PowerMax, PowerFlex and VAST object pages
// (obj_powermax.go, obj_powerflex.go, obj_vast.go).

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// arrHref is an array page's address.
func arrHref(platform, name string) string {
	return "/arrays/" + url.PathEscape(name) + "?platform=" + url.QueryEscape(platform)
}

// lunHref is a LUN page's address.
func lunHref(naa string) string { return "/luns/" + url.PathEscape(naa) }

// sqlIn is "?,?,?" for n values and the values as args.
func sqlIn(vals []string) (string, []any) {
	args := make([]any, len(vals))
	for i, v := range vals {
		args[i] = v
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(vals)), ","), args
}

// objCapPool is the capacity page's pool (used, total, days left), nil when not known.
func (s *Server) objCapPool(platform, array, pool string) *Pool {
	if s.Metrics == nil {
		return nil
	}
	capr, err := s.capCache.getFresh("90d", func() (*capacityResp, error) {
		c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return s.loadCapacity(c, "90d", 90, time.Now()), nil
	})
	if err != nil || capr == nil {
		return nil
	}
	for i := range capr.Pools {
		p := &capr.Pools[i]
		if p.Platform == platform && p.Array == array && (pool == "" || p.Name == pool) {
			return p
		}
	}
	return nil
}

// capFacts are a pool's capacity facts and problems.
func capFacts(p *Pool) ([]ObjFact, []ObjLine) {
	if p == nil || p.Total <= 0 {
		return nil, nil
	}
	used := p.Used / p.Total
	tone := ""
	var probs []ObjLine
	switch {
	case used >= 0.9:
		tone = "crit"
		probs = append(probs, ObjLine{Tone: "crit", Text: fmt.Sprintf("%s used of %s (%s full)", objBytes(p.Used), objBytes(p.Total), ratioPct(used))})
	case used >= 0.8:
		tone = "warn"
		probs = append(probs, ObjLine{Tone: "warn", Text: fmt.Sprintf("%s full", ratioPct(used))})
	}
	f := []ObjFact{
		{Label: "Used", Value: fmt.Sprintf("%s of %s (%s)", objBytes(p.Used), objBytes(p.Total), ratioPct(used)), Tone: tone},
		{Label: "Free", Value: objBytes(max(0, p.Total-p.Used))},
	}
	if p.Subscribed > 0 {
		f = append(f, ObjFact{Label: "Subscribed", Value: fmt.Sprintf("%s (%s of its size)", objBytes(p.Subscribed), ratioPct(p.Subscribed/p.Total)), Title: "Thin devices' full size against the pool's usable size"})
	}
	switch g := p.GrowthPerDay; {
	case g >= 1<<30 || g <= -(1<<30):
		f = append(f, ObjFact{Label: "Growth", Value: objBytes(g) + " a day (90 days)"})
	case g != 0:
		f = append(f, ObjFact{Label: "Growth", Value: "flat (90 days)"})
	}
	switch {
	case p.DaysLeft != nil:
		dt := ""
		if *p.DaysLeft < 90 {
			dt = "warn"
			if *p.DaysLeft < 30 {
				dt = "crit"
			}
			probs = append(probs, ObjLine{Tone: dt, Text: fmt.Sprintf("Full in about %.0f days at its 90-day growth", *p.DaysLeft), Href: "/capacity", LinkText: "Capacity"})
		}
		f = append(f, ObjFact{Label: "Full in", Value: fmt.Sprintf("%.0f days", *p.DaysLeft), Tone: dt})
	case p.New:
		f = append(f, ObjFact{Label: "Full in", Value: "no trend yet (under 7 days of history)"})
	default:
		f = append(f, ObjFact{Label: "Full in", Value: "not growing"})
	}
	if n := p.oldNote(); n != "" {
		f = append(f, ObjFact{Label: "Numbers", Value: n, Tone: "warn"})
	}
	return f, probs
}

// objDatastores lists the datastores on the devices, linked to their pages.
func objDatastores(ctx context.Context, t *topology.Snapshot, naas []string) ObjTable {
	tb := ObjTable{Key: "datastores", Title: "Datastores on it", Cols: []ObjCol{{Key: "ds", Label: "Datastore"}, {Key: "vc", Label: "vCenter"},
		{Key: "cl", Label: "Datastore cluster"}, {Key: "size", Label: "Size", Unit: "bytes"}, {Key: "vms", Label: "VMs", Unit: "count"}}}
	if len(naas) == 0 {
		return tb
	}
	ph, args := sqlIn(naas)
	rows, err := t.Rows(ctx, `SELECT c.name AS vc, d.name AS ds, COALESCE(d.ds_cluster,'') AS cl, COALESCE(d.size_bytes,0) AS size,
 (SELECT count(*) FROM vm_datastores vd WHERE vd.ds_id = d.id) AS vms
 FROM datastores d JOIN vcenters c ON c.id = d.vc_id WHERE d.id IN (SELECT ds_id FROM ds_devices WHERE naa IN (`+ph+`)) ORDER BY vms DESC, d.name`, args...)
	if err != nil {
		return tb
	}
	for _, r := range rows {
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{
			cLink(rowStr(r, "ds"), objHref("datastore", "vc", rowStr(r, "vc"), "name", rowStr(r, "ds"))),
			cText(rowStr(r, "vc")), cText(rowStr(r, "cl")), cNum(rowFloat(r, "size")), cNum(rowFloat(r, "vms"))}})
	}
	tb.Total = len(tb.Rows)
	return tb
}

// objHostsOf lists ESXi hosts by id with a count column.
func objHostsTable(ctx context.Context, t *topology.Snapshot, title, countLabel string, per map[int64]int) ObjTable {
	tb := ObjTable{Key: "hosts", Title: title, Cols: []ObjCol{{Key: "host", Label: "ESXi host"}, {Key: "cl", Label: "Cluster"}, {Key: "vc", Label: "vCenter"}, {Key: "n", Label: countLabel, Unit: "count"}}}
	if len(per) == 0 {
		return tb
	}
	ids := make([]string, 0, len(per))
	for id := range per {
		ids = append(ids, fmt.Sprint(id))
	}
	ph, args := sqlIn(ids)
	rows, err := t.Rows(ctx, `SELECT h.id, h.name, COALESCE(h.cluster,'') AS cl, c.name AS vc FROM hosts h JOIN vcenters c ON c.id = h.vc_id WHERE h.id IN (`+ph+`)`, args...)
	if err != nil {
		return tb
	}
	for _, r := range rows {
		tb.Rows = append(tb.Rows, ObjRow{Cells: []ObjCell{cLink(rowStr(r, "name"), hostHref(rowStr(r, "vc"), rowStr(r, "name"))),
			cText(rowStr(r, "cl")), cText(rowStr(r, "vc")), cNum(float64(per[rowInt(r, "id")]))}})
	}
	tb.Rows = objTop(tb.Rows, 3, 0)
	tb.Total = len(tb.Rows)
	return tb
}

// vmCulprit names the busiest VM of a top-VMs table when it is well over its normal.
// With an "IOPS on it" column (objTopVMsOn) it names the VM's share of this
// object, and its whole load beside it, so the line never reads more IOPS
// than the object has.
func vmCulprit(tb ObjTable) *ObjLine {
	if len(tb.Rows) == 0 {
		return nil
	}
	r := tb.Rows[0]
	io, sh, xi := objColIdx(tb.Cols, "iops"), objColIdx(tb.Cols, "share"), objColIdx(tb.Cols, "x")
	if io < 0 || io >= len(r.Cells) || r.Cells[io].Num == nil {
		return nil
	}
	what := humanNum(*r.Cells[io].Num) + " IOPS"
	if sh >= 0 && r.Cells[sh].Num != nil {
		what = fmt.Sprintf("about %s IOPS on it (%s IOPS on all its disks)", humanNum(*r.Cells[sh].Num), humanNum(*r.Cells[io].Num))
	}
	l := ObjLine{Tone: "info", Href: r.Cells[0].Href, LinkText: "Open " + r.Cells[0].Text,
		Text: fmt.Sprintf("Busiest VM on it: %s, %s", r.Cells[0].Text, what)}
	if xi >= 0 && xi < len(r.Cells) && r.Cells[xi].Num != nil {
		x := r.Cells[xi]
		l.Text += fmt.Sprintf(" (×%.1f its normal)", *x.Num)
		if x.Tone == "crit" {
			l.Tone = "warn"
			l.Text = fmt.Sprintf("%s is driving it: %s, %.1f times its own normal", r.Cells[0].Text, what, *x.Num)
		}
	}
	return &l
}

// instant1 is the single value of q now (the highest when several series answer).
func (s *Server) instant1(ctx context.Context, q string) (float64, bool) {
	if s.Metrics == nil {
		return 0, false
	}
	m, err := s.instant(ctx, q, func(map[string]string) string { return "" })
	if err != nil {
		return 0, false
	}
	v, ok := m[""]
	return v, ok
}

// instantBy is s.instant keyed by one label, errors as empty.
func (s *Server) instantBy(ctx context.Context, q, label string) map[string]float64 {
	if s.Metrics == nil {
		return map[string]float64{}
	}
	// Several series under one key (a source that answers per member): the
	// highest, the same as the "max by" the queries ask for.
	out := map[string]float64{}
	ser, err := s.Metrics.QueryRange(ctx, q, evalAt(ctx), evalAt(ctx), time.Minute)
	if err != nil {
		return out
	}
	for _, x := range ser {
		if n := len(x.Points); n > 0 && !math.IsNaN(x.Points[n-1][1]) {
			k := x.Labels[label]
			if v, ok := out[k]; !ok || x.Points[n-1][1] > v {
				out[k] = x.Points[n-1][1]
			}
		}
	}
	return out
}

// sortedKeysF is the keys of m, largest value first.
func sortedKeysF(m map[string]float64) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if m[out[i]] != m[out[j]] {
			return m[out[i]] > m[out[j]]
		}
		return out[i] < out[j]
	})
	return out
}

// toneOver is crit/warn at or over bad/warn.
func toneOver(v, warn, bad float64) string {
	switch {
	case bad > 0 && v >= bad:
		return "crit"
	case warn > 0 && v >= warn:
		return "warn"
	}
	return ""
}

// optNum is a number cell when ok.
func optNum(v float64, ok bool, tone string) ObjCell {
	if !ok {
		return ObjCell{}
	}
	return ObjCell{Num: fp(v), Tone: tone}
}

// dellObj wraps a builder of these pages: facts the source left empty are
// left out rather than shown blank.
func dellObj(b objBuilder) objBuilder {
	return func(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, rng time.Duration) (*ObjPage, error) {
		p, err := b(ctx, s, t, q, rng)
		if p != nil {
			fs := p.Facts[:0]
			for _, f := range p.Facts {
				if strings.TrimSpace(f.Value) != "" {
					fs = append(fs, f)
				}
			}
			p.Facts = fs
		}
		return p, err
	}
}

// sgOfLink is the array and storage group a link names: the group page
// (/o/pmax-sg?array=&sg=) or the LUN list's group filter (/luns?group=array/sg).
func sgOfLink(link string) (array, sg string) {
	u, err := url.Parse(link)
	if err != nil {
		return "", ""
	}
	q := u.Query()
	if q.Get("sg") != "" {
		return q.Get("array"), q.Get("sg")
	}
	array, sg, _ = strings.Cut(q.Get("group"), "/")
	return array, sg
}
