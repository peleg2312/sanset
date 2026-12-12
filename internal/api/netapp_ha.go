package api

// ONTAP HA pair takeover headroom (docs/netapp-health.md). In a takeover (a
// node failure, or each step of a rolling upgrade) the partner serves both
// nodes' work. SANset adds the two nodes' CPU headroom used (Harvest's
// HeadroomCPU: current utilisation as a share of the optimal point), at the
// highest point of the last 7 days the two reached together, and warns when
// the partner would be past its optimal point. Without headroom series it
// uses CPU busy. One range query per cluster to VictoriaMetrics (7 days, 15
// minute steps), kept 15 minutes: no call to any array.

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	naHATTL     = 15 * time.Minute
	naHAWindow  = 7 * 24 * time.Hour
	naHAStep    = 15 * time.Minute
	naHAWarnPct = 85.0
	naHACritPct = 100.0
)

// NAPair is one HA pair (or a node whose partner is not known).
type NAPair struct {
	A, B         string
	PeakA, PeakB *float64 // each node's own 7-day peak
	Sum          *float64 // the two together at their highest common point
	Metric       string   // "headroom used" or "CPU busy"; "" not read
	Tone         string
	Text         string // "if A fails over, B carries ..."
	NoTakeover   string // ONTAP says a takeover is not possible now (Harvest Health)
	Ready        string // rolling upgrade readiness: "ready", "not ready", "not known"
	ReadyWhy     string
}

type naHALoad struct {
	Cluster string
	Pairs   []NAPair
	Error   string `json:",omitempty"`
}

func (s *Server) naHA(ctx context.Context, cluster string) *naHALoad {
	if s.Metrics == nil || cluster == "" {
		return nil
	}
	v, err := s.naHACache.getTTL(cluster, naHATTL, func() (*naHALoad, error) {
		c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return s.loadNAHA(c, cluster), nil
	})
	if err != nil {
		return nil
	}
	return v
}

func (s *Server) loadNAHA(ctx context.Context, cluster string) *naHALoad {
	box := s.naBox(ctx)
	out := &naHALoad{Cluster: cluster}
	sel := "{cluster=" + strconv.Quote(cluster) + "}"
	end := time.Now()
	start := end.Add(-naHAWindow)
	metric := "headroom used"
	ser, err := s.Metrics.QueryRange(ctx, "max by (node) (headroom_cpu_current_utilization"+sel+") / max by (node) (headroom_cpu_optimal_point_utilization"+sel+") * 100", start, end, naHAStep)
	if err == nil && len(ser) == 0 {
		metric = "CPU busy"
		ser, err = s.Metrics.QueryRange(ctx, "max by (node) (node_cpu_busy"+sel+" or node_avg_processor_busy"+sel+")", start, end, naHAStep)
	}
	if err != nil {
		out.Error = err.Error()
		ser = nil
	}
	pts := map[string]map[float64]float64{}
	for _, x := range ser {
		n := x.Labels["node"]
		if n == "" {
			continue
		}
		m := map[float64]float64{}
		for _, p := range x.Points {
			if !math.IsNaN(p[1]) {
				m[p[0]] = p[1]
			}
		}
		pts[n] = m
	}
	if len(pts) == 0 {
		metric = ""
	}
	var nodes []naNode
	if box != nil {
		nodes = box.Nodes[cluster]
	}
	var boxLines []NABoxLine
	if box != nil {
		boxLines = box.cluster(cluster).Lines
	}
	out.Pairs = naPairsFrom(nodes, pts, metric, boxLines)
	return out
}

// naPairsFrom pairs the nodes and adds their load. Pure, for tests.
func naPairsFrom(nodes []naNode, pts map[string]map[float64]float64, metric string, lines []NABoxLine) []NAPair {
	done := map[string]bool{}
	by := map[string]naNode{}
	for _, n := range nodes {
		by[n.Node] = n
	}
	peak := func(n string) *float64 {
		m, ok := pts[n]
		if !ok || len(m) == 0 {
			return nil
		}
		p := math.Inf(-1)
		for _, v := range m {
			p = math.Max(p, v)
		}
		return fp(p)
	}
	var out []NAPair
	for _, n := range nodes {
		if done[n.Node] {
			continue
		}
		done[n.Node] = true
		p := NAPair{A: n.Node, B: n.Partner, Metric: metric}
		if p.B != "" {
			done[p.B] = true
		}
		p.PeakA, p.PeakB = peak(p.A), peak(p.B)
		if a, b := pts[p.A], pts[p.B]; len(a) > 0 && len(b) > 0 {
			sum := math.Inf(-1)
			for t, va := range a {
				if vb, ok := b[t]; ok {
					sum = math.Max(sum, va+vb)
				}
			}
			if !math.IsInf(sum, -1) {
				p.Sum = fp(sum)
			}
		}
		if n.NoTakeover != "" {
			p.NoTakeover = n.NoTakeover
		} else if pn, ok := by[p.B]; ok && pn.NoTakeover != "" {
			p.NoTakeover = pn.NoTakeover
		}
		switch {
		case p.B == "":
			p.Text = "HA partner not read (node_labels ha_partner): the takeover load is not known."
		case p.Sum == nil:
			p.Text = fmt.Sprintf("If %s fails over, %s carries both nodes' work: their load is not read (no headroom or CPU series).", p.A, p.B)
		default:
			a, b := 0.0, 0.0
			if p.PeakA != nil {
				a = *p.PeakA
			}
			if p.PeakB != nil {
				b = *p.PeakB
			}
			p.Text = fmt.Sprintf("If either fails over, the other carries both: %s %.0f%% and %s %.0f%% at their 7-day peaks, together at most %.0f%% of one node's %s",
				p.A, a, p.B, b, *p.Sum, metric)
			switch {
			case *p.Sum > naHACritPct:
				p.Tone = "crit"
				p.Text += ": over 100%, latency climbs for every LUN of both nodes during the takeover."
			case *p.Sum > naHAWarnPct:
				p.Tone = "warn"
				p.Text += ": little room left; take over at a quiet hour."
			default:
				p.Tone = "ok"
				p.Text += ": the partner can carry it."
			}
		}
		// Rolling upgrade readiness.
		var why []string
		if p.NoTakeover != "" {
			why = append(why, "ONTAP says takeover not possible: "+p.NoTakeover)
		}
		if p.Tone == "crit" {
			why = append(why, fmt.Sprintf("the partner would run at %.0f%%", *p.Sum))
		}
		for _, l := range lines {
			if l.Tone == "crit" && (l.Node == p.A || l.Node == p.B) && l.Kind != "ha" {
				why = append(why, l.Text)
			}
		}
		switch {
		case len(why) > 0:
			p.Ready, p.ReadyWhy = "not ready", strings.Join(why, "; ")
		case p.B == "" || p.Sum == nil:
			p.Ready, p.ReadyWhy = "not known", strings.TrimSuffix(p.Text, ".")
		case p.Tone == "warn":
			p.Ready, p.ReadyWhy = "ready", fmt.Sprintf("at a quiet hour: together %.0f%% at peak", *p.Sum)
		default:
			p.Ready, p.ReadyWhy = "ready", fmt.Sprintf("together %.0f%% at peak", *p.Sum)
		}
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].A < out[j].A })
	return out
}

// pairOf is the pair holding node, nil when none.
func (h *naHALoad) pairOf(node string) *NAPair {
	if h == nil {
		return nil
	}
	for i := range h.Pairs {
		if h.Pairs[i].A == node || h.Pairs[i].B == node {
			return &h.Pairs[i]
		}
	}
	return nil
}

// naTakeoverText is the impact page's takeover load line for "cluster/node", "" when not known.
func (s *Server) naTakeoverText(ctx context.Context, value string) string {
	cluster, node, ok := strings.Cut(value, "/")
	if !ok {
		return ""
	}
	p := s.naHA(ctx, cluster).pairOf(node)
	if p == nil {
		return ""
	}
	t := p.Text
	if p.B != "" && p.Sum != nil {
		other := p.B
		if other == node {
			other = p.A
		}
		t = fmt.Sprintf("If %s is taken over, %s carries both nodes: together at most %.0f%% of its %s at the 7-day peak", node, other, *p.Sum, p.Metric)
		switch p.Tone {
		case "crit":
			t += " (over 100%: every LUN of both nodes slows)."
		case "warn":
			t += " (little room: pick a quiet hour)."
		default:
			t += " (room to spare)."
		}
	}
	if p.NoTakeover != "" {
		t += " ONTAP says a takeover is not possible now: " + p.NoTakeover + "."
	}
	return t
}

// naNodeExtras adds the HA partner (when node_labels gave none to the page),
// spares and takeover load to a node page.
func (s *Server) naNodeExtras(ctx context.Context, p *ObjPage, cluster, node string) {
	box := s.naBox(ctx)
	has := map[string]bool{}
	for _, f := range p.Facts {
		has[f.Label] = true
	}
	if n := box.node(cluster, node); n != nil {
		if !has["HA partner"] && n.Partner != "" {
			p.Facts = append(p.Facts, ObjFact{Label: "HA partner", Value: n.Partner, Href: naNodeHref(cluster, n.Partner)})
		}
		if !has["Model"] && n.Model != "" {
			p.Facts = append(p.Facts, ObjFact{Label: "Model", Value: n.Model})
		}
		if !has["Serial"] && n.Serial != "" {
			p.Facts = append(p.Facts, ObjFact{Label: "Serial", Value: n.Serial})
		}
	} else if !has["HA partner"] {
		p.Facts = append(p.Facts, ObjFact{Label: "HA partner", Value: "not read", Title: "No node_labels with ha_partner for this node"})
	}
	f, pr := naNodeBoxFacts(box, cluster, node)
	p.Facts = append(p.Facts, f...)
	p.Problems = append(p.Problems, pr...)
	if pair := s.naHA(ctx, cluster).pairOf(node); pair != nil {
		v, tone := "not known", ""
		if pair.Sum != nil {
			v, tone = fmt.Sprintf("%.0f%% of one node (%s, 7-day peak)", *pair.Sum, pair.Metric), pair.Tone
			if tone == "ok" {
				tone = ""
			}
		}
		p.Facts = append(p.Facts, ObjFact{Label: "Takeover load", Value: v, Tone: tone, Title: pair.Text})
		if pair.Tone == "crit" || pair.Tone == "warn" {
			p.Problems = append(p.Problems, ObjLine{Tone: pair.Tone, Text: s.naTakeoverText(ctx, cluster+"/"+node)})
		}
		if pair.NoTakeover != "" {
			p.Problems = append(p.Problems, ObjLine{Tone: "crit", Text: "ONTAP says a takeover is not possible now: " + pair.NoTakeover})
		}
	}
	sort.SliceStable(p.Problems, func(i, j int) bool { return toneRank(p.Problems[i].Tone) < toneRank(p.Problems[j].Tone) })
}

// NAArrayHealth is the NetApp part of an array page: component problems,
// what was not read, HA pairs with their takeover load and rolling upgrade
// readiness, and the LUN volumes that fill.
type NAArrayHealth struct {
	Lines   []NABoxLine
	NotRead []string `json:",omitempty"`
	Pairs   []NAPair
	Spares  []naSpareRow
	Aggrs   []naAggr
}

func (s *Server) naArrayHealth(ctx context.Context, cluster string) *NAArrayHealth {
	if s.Metrics == nil {
		return nil
	}
	st := s.naBox(ctx).cluster(cluster)
	out := &NAArrayHealth{Lines: st.Lines, NotRead: st.NotRead, Spares: st.Spares, Aggrs: st.Aggrs, Pairs: []NAPair{}}
	if h := s.naHA(ctx, cluster); h != nil {
		out.Pairs = h.Pairs
		for _, p := range h.Pairs {
			if p.Tone == "crit" || p.Tone == "warn" {
				out.Lines = append(out.Lines, NABoxLine{Tone: p.Tone, Kind: "ha", Node: p.A, Text: fmt.Sprintf("HA pair %s / %s: %s", p.A, p.B, p.Text), Href: naNodeHref(cluster, p.A)})
			}
		}
	}
	if s.Snaps != nil {
		if ref, err := s.Snaps.Acquire(); err == nil {
			out.Lines = append(out.Lines, naVolProblems(s.naVolFillFor(ref.Snap), cluster, 5)...)
			ref.Release()
		}
	}
	sort.SliceStable(out.Lines, func(i, j int) bool { return toneRank(out.Lines[i].Tone) < toneRank(out.Lines[j].Tone) })
	if out.Lines == nil {
		out.Lines = []NABoxLine{}
	}
	return out
}
