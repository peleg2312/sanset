package api

import (
	"context"
	"fmt"
	"sort"

	"github.com/peleg2312/sanset/internal/topology"
)

// naAggrExtras adds to an aggregate page: its state and RAID state, the
// space its volumes were given (subscribed, overcommit, thick volumes), its
// data reduction, and its LUN volumes that fill.
func (s *Server) naAggrExtras(ctx context.Context, t *topology.Snapshot, p *ObjPage, cluster, aggr string) {
	if s.Metrics == nil {
		return
	}
	f, pr := naAggrBoxFacts(s.naBox(ctx), cluster, aggr)
	p.Facts = append(p.Facts, f...)
	p.Problems = append(p.Problems, pr...)
	vf := s.naVolFillFor(t)
	if vf == nil {
		return
	}
	k := cluster + "\x00" + aggr
	size := 0.0
	if p.Capacity != nil {
		size = p.Capacity.Size
	}
	p.Facts = append(p.Facts, naAggrThinFacts(vf.Aggrs[k], vf.Reduction, k, size)...)
	n := 0
	for _, v := range vf.Rows {
		if v.Cluster != cluster || v.Aggr != aggr {
			continue
		}
		n++
		if n <= 3 {
			p.Problems = append(p.Problems, ObjLine{Tone: v.Tone, Text: fmt.Sprintf("LUN volume %s will fill: %s", v.Volume, v.Why),
				Href: naVolHref(v.Cluster, v.SVM, v.Volume), LinkText: "Open the volume"})
		}
	}
	if n > 3 {
		p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("%d more LUN volumes on it will fill", n-3),
			Href: "/capacity?kind=volume&array=" + cluster + "&q=" + aggr, LinkText: "List them"})
	}
	sort.SliceStable(p.Problems, func(i, j int) bool { return toneRank(p.Problems[i].Tone) < toneRank(p.Problems[j].Tone) })
}

// naAggrThinFacts: subscribed, overcommit, thick volumes and data reduction. Pure.
func naAggrThinFacts(a *naAggrSpace, red map[string]float64, key string, size float64) []ObjFact {
	var out []ObjFact
	if a == nil {
		out = append(out, ObjFact{Label: "Subscribed", Value: "not read", Title: "No volume_size with this aggregate in volume_labels"})
	} else {
		v := objBytes(a.Subscribed) + fmt.Sprintf(" in %d volumes", a.Volumes)
		tone := ""
		if size > 0 {
			pct := a.Subscribed / size * 100
			v = fmt.Sprintf("%s (%.0f%% of its size)", v, pct)
			if pct > 100 {
				tone = "warn"
			}
		}
		out = append(out, ObjFact{Label: "Subscribed", Value: v, Tone: tone, Title: "Every volume's size on it; over 100% is thin overcommit: the volumes can ask for more than the aggregate holds"})
		if a.GuarRead {
			out = append(out, ObjFact{Label: "Thick volumes", Value: fmt.Sprintf("%d, %s", a.Thick, objBytes(a.Guaranteed)), Title: "Space guarantee volume (reserved up front)"})
		} else {
			out = append(out, ObjFact{Label: "Thick volumes", Value: "not read", Title: "Stock Harvest exports no space guarantee: add space_guarantee to volume_labels, or read the cluster directly"})
		}
	}
	if r, ok := red[key]; ok {
		out = append(out, ObjFact{Label: "Data reduction", Value: fmt.Sprintf("%.2f:1", r), Title: "Logical over physical used, without snapshots (aggr_logical_used_wo_snapshots / aggr_physical_used_wo_snapshots)"})
	} else {
		out = append(out, ObjFact{Label: "Data reduction", Value: "not read"})
	}
	return out
}
