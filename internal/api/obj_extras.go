package api

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"sort"

	"github.com/peleg2312/sanset/internal/topology"
)

// Storage-admin extras on object pages, from series SANset already stores
// (Harvest volume_*): how fast a volume grows and when it is full, the room
// autosize still has, IOPS per TB; on an aggregate, its biggest and
// fastest-growing volumes. Added after the builder ran, like the member charts.

var objExtras = map[string]func(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, p *ObjPage){
	"netapp-volume": naVolumeExtras,
	"netapp-aggr":   naAggrExtras,
}

func (s *Server) objAddExtras(ctx context.Context, t *topology.Snapshot, kind string, q url.Values, p *ObjPage) {
	if f := objExtras[kind]; f != nil && s.Metrics != nil {
		f(ctx, s, t, q, p)
	}
}

// growthPerDay is (now - 7 days ago) / 7 from two reads; ok when both exist.
func (s *Server) growthPerDay(ctx context.Context, sel, by string) (now, perDay map[string]float64) {
	var ago map[string]float64
	parallel(
		func() { now = s.instantBy(ctx, "max by ("+by+") (last_over_time(volume_size_used"+sel+"[2h]))", by) },
		func() {
			ago = s.instantBy(ctx, "max by ("+by+") (last_over_time(volume_size_used"+sel+"[2h] offset 7d))", by)
		},
	)
	perDay = map[string]float64{}
	for k, v := range now {
		if a, ok := ago[k]; ok {
			perDay[k] = (v - a) / 7
		}
	}
	return now, perDay
}

func naVolumeExtras(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, p *ObjPage) {
	sel := "{cluster=" + promQ(q.Get("cluster")) + ",volume=" + promQ(p.Name) + "}"
	var size, auto float64
	var hasSize, hasAuto bool
	var used, per map[string]float64
	parallel(
		func() { size, hasSize = s.objOne(ctx, "max(last_over_time(volume_size"+sel+"[2h]))") },
		func() { auto, hasAuto = s.objOne(ctx, "max(last_over_time(volume_autosize_maximum_size"+sel+"[2h]))") },
		func() { used, per = s.growthPerDay(ctx, sel, "volume") },
	)
	u, hasUsed := used[p.Name]
	g, hasG := per[p.Name]
	if hasG {
		f := ObjFact{Label: "Grows per day", Value: humanBytes(int64(g)) + " (last 7 days)", Title: "Used space now against 7 days ago, divided by 7"}
		if g <= 0 {
			f.Value = "not growing (last 7 days)"
		}
		p.Facts = append(p.Facts, f)
		if g > 0 && hasSize && hasUsed && size > u {
			limit := size
			if hasAuto && auto > size {
				limit = auto
			}
			days := (limit - u) / g
			f := ObjFact{Label: "Full in", Value: fmt.Sprintf("%.0f days at this rate", days), Title: "Free space (up to the autosize maximum when autosize is on) divided by the growth per day"}
			switch {
			case days < 30:
				f.Tone = "crit"
				p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: fmt.Sprintf("%s is full in about %.0f days at its growth of %s a day", p.Name, days, humanBytes(int64(g)))})
			case days < 90:
				f.Tone = "warn"
			}
			p.Facts = append(p.Facts, f)
		}
	}
	if hasAuto && hasSize && auto > 0 {
		f := ObjFact{Label: "Autosize room", Value: humanBytes(int64(math.Max(0, auto-size))) + " more (max " + humanBytes(int64(auto)) + ")", Title: "How far ONTAP may still grow the volume on its own"}
		if auto <= size {
			f.Value, f.Tone = "none: at its autosize maximum", "warn"
		}
		p.Facts = append(p.Facts, f)
	}
	if m := metricOf(p.Metrics, "iops"); m != nil && m.Now != nil && hasUsed && u > 0 {
		p.Facts = append(p.Facts, ObjFact{Label: "IOPS per TB used", Value: fmt.Sprintf("%.0f", *m.Now/(u/(1<<40))), Title: "Its IOPS now divided by its used space: high means a hot, dense volume"})
	}
}

func naAggrExtras(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, p *ObjPage) {
	cluster := q.Get("cluster")
	names, _ := objTableMembers(p, "volumes")
	if len(names) == 0 {
		return
	}
	sel := "{cluster=" + promQ(cluster) + ",volume=~" + metricRE(uniq(names)) + "}"
	var size map[string]float64
	var used, per map[string]float64
	parallel(
		func() { size = s.instantBy(ctx, "max by (volume) (last_over_time(volume_size"+sel+"[2h]))", "volume") },
		func() { used, per = s.growthPerDay(ctx, sel, "volume") },
	)
	if len(used) == 0 {
		return
	}
	svm := map[string]string{}
	if rows, err := t.Rows(ctx, `SELECT svm, name FROM ontap_volumes WHERE cluster = ? AND aggr = ?`, cluster, p.Name); err == nil {
		for _, r := range rows {
			svm[rowStr(r, "name")] = rowStr(r, "svm")
		}
	}
	type v struct {
		name           string
		used, size, gr float64
		hasG           bool
	}
	var vs []v
	for n, u := range used {
		g, ok := per[n]
		vs = append(vs, v{n, u, size[n], g, ok})
	}
	sort.Slice(vs, func(i, j int) bool {
		if vs[i].gr != vs[j].gr {
			return vs[i].gr > vs[j].gr
		}
		return vs[i].used > vs[j].used
	})
	tb := ObjTable{Key: "growth", Title: "Its volumes by growth, then size", Tab: "members", Total: len(vs), Open: true,
		Note: "Growth is used space now against 7 days ago; full in counts to the volume's own size.",
		Cols: []ObjCol{{Key: "vol", Label: "Volume"}, {Key: "used", Label: "Used", Unit: "bytes"}, {Key: "size", Label: "Size", Unit: "bytes"},
			{Key: "g", Label: "Grows per day", Unit: "bytes"}, {Key: "full", Label: "Full in", Unit: "days"}}}
	for _, x := range vs {
		row := ObjRow{Cells: []ObjCell{cLink(x.name, naVolHref(cluster, svm[x.name], x.name)), cNum(x.used), {}, {}, {}}}
		if x.size > 0 {
			row.Cells[2] = cNum(x.size)
		}
		if x.hasG {
			row.Cells[3] = cNum(x.gr)
			if x.gr > 0 && x.size > x.used {
				d := (x.size - x.used) / x.gr
				c := cNum(d)
				switch {
				case d < 30:
					c.Tone, row.Tone = "crit", "crit"
				case d < 90:
					c.Tone = "warn"
				}
				row.Cells[4] = c
			}
		}
		tb.Rows = append(tb.Rows, row)
	}
	if len(tb.Rows) > 50 {
		tb.Rows = tb.Rows[:50]
	}
	p.Tables = append(p.Tables, tb)
}
