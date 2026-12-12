package api

// "Is anything broken on the box?" for NetApp (docs/netapp-health.md): spare
// disks per node and disk type, broken and reconstructing disks, aggregate
// state and RAID state, and each node's HA partner, from Harvest's label
// series (or SANset's direct ONTAP REST reader, which writes the same names).
// Five instant queries to VictoriaMetrics, estate-wide, kept 15 minutes: no
// call to any array. Unknown is "not read", never "fine".
//
//	disk_labels   Rest Disk template: disk, node, owner_node, container_type
//	              (aggregate, shared, spare, broken, unassigned, ...), type
//	              (SSD, FSAS, ...). Stock Harvest exports no state and no
//	              aggregate; SANset's direct reader adds state and aggr.
//	aggr_labels   aggr, node, state (online, offline, restricted); raid_type
//	              and raid_status only from the direct reader or a site template.
//	node_labels   node, ha_partner, model, serial (Rest Node template).
//	health_ha_alerts  Harvest's Health plugin: one series per node whose
//	              takeover is not possible (takeover_possible, partner,
//	              state_description).

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	naBoxTTL = 15 * time.Minute

	qNADisks    = `count by (cluster, node, owner_node, container_type, type, state) (last_over_time(disk_labels[2h]))`
	qNABadDisks = `max by (cluster, node, owner_node, disk, container_type, state, aggr, shelf, shelf_bay) (last_over_time(disk_labels{container_type=~"broken|maintenance"}[2h]) or last_over_time(disk_labels{state=~"broken|reconstructing|maintenance|copy|pending"}[2h]))`
	qNAAggrs    = `max by (cluster, aggr, node, state, raid_type, raid_status) (last_over_time(aggr_labels[2h]))`
	qNANodes    = `max by (cluster, node, ha_partner, model, serial, state) (last_over_time(node_labels[2h]))`
	qNAHA       = `max by (cluster, node, partner, takeover_possible, state_description) (last_over_time(health_ha_alerts[2h]))`
)

// naDisk is one disk not doing its normal job (broken, reconstructing, ...).
type naDisk struct {
	Cluster, Node, Disk, Kind, Aggr, Shelf, Bay string
}

// naAggr is one aggregate's state. RAIDStatus "" is not read.
type naAggr struct {
	Cluster, Aggr, Node, State, RAIDType, RAIDStatus string
}

// naNode is one node with its HA partner and what Harvest's Health plugin says.
type naNode struct {
	Cluster, Node, Partner, Model, Serial, State string
	NoTakeover                                   string // why a takeover is not possible now ("" none reported)
}

// naSpareRow is one node and disk type: spares and disks in use.
type naSpareRow struct {
	Cluster, Node, Type string
	Spares, InUse       int
	Shared              bool // in-use disks are partitioned (ADP): spare partitions are not in disk_labels
}

// naBox is the estate's NetApp component state.
type naBox struct {
	DisksRead map[string]bool // cluster -> disk_labels seen
	StateRead map[string]bool // cluster -> disk state label seen (direct reader or a site template)
	AggrsRead map[string]bool // cluster -> aggr_labels with a state
	RAIDRead  map[string]bool // cluster -> aggr raid_status or disk state known
	Spares    []naSpareRow
	Bad       []naDisk
	Aggrs     map[string][]naAggr // cluster -> aggregates
	Nodes     map[string][]naNode // cluster -> nodes
	Errors    []string
}

// NABoxLine is one finding about a cluster's components.
type NABoxLine struct {
	Tone, Text, Href string
	Kind             string // spares, disk, aggr, raid, ha
	Node, Aggr       string `json:",omitempty"`
}

// NABoxState is one cluster's component state for its pages: problems and
// what was not read.
type NABoxState struct {
	Lines   []NABoxLine
	NotRead []string // "disk state", "RAID state", "spare disks", ...
	Spares  []naSpareRow
	Aggrs   []naAggr
	Nodes   []naNode
	Bad     []naDisk
}

func (s *Server) naBox(ctx context.Context) *naBox {
	if s.Metrics == nil {
		return nil
	}
	b, err := s.naBoxCache.getTTL("", naBoxTTL, func() (*naBox, error) {
		c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return s.loadNABox(c), nil
	})
	if err != nil {
		return nil
	}
	return b
}

func (s *Server) loadNABox(ctx context.Context) *naBox {
	var (
		mu                      sync.Mutex
		errs                    []string
		disks, bad, aggr, nodes []Series
		ha                      []Series
		dErr, bErr, aErr, nErr  error
		hErr                    error
	)
	now := time.Now()
	read := func(q string, out *[]Series, e *error) func() {
		return func() {
			x, err := s.Metrics.QueryRange(ctx, q, now, now, time.Minute)
			mu.Lock()
			*out, *e = x, err
			mu.Unlock()
		}
	}
	parallel(read(qNADisks, &disks, &dErr), read(qNABadDisks, &bad, &bErr), read(qNAAggrs, &aggr, &aErr),
		read(qNANodes, &nodes, &nErr), read(qNAHA, &ha, &hErr))
	for _, e := range []struct {
		what string
		err  error
	}{{"disk_labels", dErr}, {"broken disks", bErr}, {"aggr_labels", aErr}, {"node_labels", nErr}, {"health_ha_alerts", hErr}} {
		if e.err != nil {
			errs = append(errs, e.what+": "+e.err.Error())
		}
	}
	return naBoxFrom(disks, bad, aggr, nodes, ha, errs)
}

// naBoxFrom builds the state from the five answers. Pure, for tests.
func naBoxFrom(disks, bad, aggrs, nodes, ha []Series, errs []string) *naBox {
	b := &naBox{DisksRead: map[string]bool{}, StateRead: map[string]bool{}, AggrsRead: map[string]bool{}, RAIDRead: map[string]bool{},
		Aggrs: map[string][]naAggr{}, Nodes: map[string][]naNode{}, Errors: errs}
	type nk struct{ c, n, t string }
	sp := map[nk]*naSpareRow{}
	for _, x := range disks {
		l := x.Labels
		c := l["cluster"]
		if c == "" {
			continue
		}
		b.DisksRead[c] = true
		if l["state"] != "" {
			b.StateRead[c] = true
		}
		node := orStr(l["node"], l["owner_node"])
		if node == "" {
			continue
		}
		n := 1
		if len(x.Points) > 0 {
			n = int(x.Points[len(x.Points)-1][1])
		}
		k := nk{c, node, orStr(l["type"], "disk")}
		r := sp[k]
		if r == nil {
			r = &naSpareRow{Cluster: c, Node: node, Type: k.t}
			sp[k] = r
		}
		switch strings.ToLower(l["container_type"]) {
		case "spare":
			r.Spares += n
		case "aggregate", "shared", "remote", "mediator":
			r.InUse += n
			if strings.EqualFold(l["container_type"], "shared") {
				r.Shared = true
			}
		}
	}
	for _, r := range sp {
		if r.Spares+r.InUse > 0 {
			b.Spares = append(b.Spares, *r)
		}
	}
	sort.Slice(b.Spares, func(i, j int) bool {
		a, c := b.Spares[i], b.Spares[j]
		return a.Cluster+"\x00"+a.Node+"\x00"+a.Type < c.Cluster+"\x00"+c.Node+"\x00"+c.Type
	})
	seen := map[string]bool{}
	for _, x := range bad {
		l := x.Labels
		kind := strings.ToLower(orStr(l["state"], l["container_type"]))
		if strings.EqualFold(l["container_type"], "broken") {
			kind = "broken"
		}
		d := naDisk{Cluster: l["cluster"], Node: orStr(l["node"], l["owner_node"]), Disk: l["disk"], Kind: kind, Aggr: l["aggr"], Shelf: l["shelf"], Bay: l["shelf_bay"]}
		k := d.Cluster + "\x00" + d.Disk + "\x00" + d.Kind
		if d.Cluster == "" || d.Disk == "" || seen[k] {
			continue
		}
		seen[k] = true
		b.Bad = append(b.Bad, d)
	}
	sort.Slice(b.Bad, func(i, j int) bool {
		return b.Bad[i].Cluster+b.Bad[i].Disk < b.Bad[j].Cluster+b.Bad[j].Disk
	})
	recon := map[string]bool{} // cluster\x00aggr with a disk reconstructing
	for _, d := range b.Bad {
		if d.Kind == "reconstructing" && d.Aggr != "" {
			recon[d.Cluster+"\x00"+d.Aggr] = true
		}
	}
	ak := map[string]bool{}
	for _, x := range aggrs {
		l := x.Labels
		a := naAggr{Cluster: l["cluster"], Aggr: l["aggr"], Node: l["node"], State: strings.ToLower(l["state"]), RAIDType: l["raid_type"],
			RAIDStatus: strings.ToLower(l["raid_status"])}
		if a.Cluster == "" || a.Aggr == "" || ak[a.Cluster+"\x00"+a.Aggr] {
			continue
		}
		ak[a.Cluster+"\x00"+a.Aggr] = true
		if a.State != "" {
			b.AggrsRead[a.Cluster] = true
		}
		switch {
		case recon[a.Cluster+"\x00"+a.Aggr] && !strings.Contains(a.RAIDStatus, "reconstruct"):
			a.RAIDStatus = "reconstructing"
		case a.RAIDStatus == "" && b.StateRead[a.Cluster]:
			a.RAIDStatus = "normal" // every disk's state is read and none of its disks reconstructs
		}
		if a.RAIDStatus != "" {
			b.RAIDRead[a.Cluster] = true
		}
		b.Aggrs[a.Cluster] = append(b.Aggrs[a.Cluster], a)
	}
	noTO := map[string]string{}
	for _, x := range ha {
		l := x.Labels
		if strings.EqualFold(l["takeover_possible"], "true") {
			continue
		}
		noTO[l["cluster"]+"\x00"+l["node"]] = orStr(l["state_description"], "ONTAP says a takeover is not possible")
	}
	nn := map[string]bool{}
	for _, x := range nodes {
		l := x.Labels
		n := naNode{Cluster: l["cluster"], Node: l["node"], Partner: l["ha_partner"], Model: l["model"], Serial: l["serial"], State: l["state"]}
		if n.Cluster == "" || n.Node == "" || nn[n.Cluster+"\x00"+n.Node] {
			continue
		}
		nn[n.Cluster+"\x00"+n.Node] = true
		n.NoTakeover = noTO[n.Cluster+"\x00"+n.Node]
		b.Nodes[n.Cluster] = append(b.Nodes[n.Cluster], n)
	}
	for c := range b.Aggrs {
		sort.Slice(b.Aggrs[c], func(i, j int) bool { return b.Aggrs[c][i].Aggr < b.Aggrs[c][j].Aggr })
	}
	for c := range b.Nodes {
		sort.Slice(b.Nodes[c], func(i, j int) bool { return b.Nodes[c][i].Node < b.Nodes[c][j].Node })
	}
	return b
}

// node is one node's record, nil when node_labels has none.
func (b *naBox) node(cluster, node string) *naNode {
	if b == nil {
		return nil
	}
	for i := range b.Nodes[cluster] {
		if b.Nodes[cluster][i].Node == node {
			return &b.Nodes[cluster][i]
		}
	}
	return nil
}

// aggr is one aggregate's record, nil when aggr_labels has none.
func (b *naBox) aggr(cluster, aggr string) *naAggr {
	if b == nil {
		return nil
	}
	for i := range b.Aggrs[cluster] {
		if b.Aggrs[cluster][i].Aggr == aggr {
			return &b.Aggrs[cluster][i]
		}
	}
	return nil
}

// cluster is one cluster's state with its problem lines. Nil box: every
// part is "not read".
func (b *naBox) cluster(c string) NABoxState {
	st := NABoxState{Lines: []NABoxLine{}}
	if b == nil {
		st.NotRead = []string{"spare and broken disks", "aggregate state", "RAID state", "HA partners"}
		return st
	}
	if !b.DisksRead[c] {
		st.NotRead = append(st.NotRead, "spare and broken disks")
	}
	if !b.AggrsRead[c] {
		st.NotRead = append(st.NotRead, "aggregate state")
	}
	if !b.RAIDRead[c] {
		st.NotRead = append(st.NotRead, "RAID state")
	}
	if len(b.Nodes[c]) == 0 {
		st.NotRead = append(st.NotRead, "HA partners")
	}
	st.Aggrs, st.Nodes = b.Aggrs[c], b.Nodes[c]
	for _, d := range b.Bad {
		if d.Cluster != c {
			continue
		}
		st.Bad = append(st.Bad, d)
		where := ""
		if d.Shelf != "" {
			where = " (shelf " + d.Shelf
			if d.Bay != "" {
				where += " bay " + d.Bay
			}
			where += ")"
		}
		switch d.Kind {
		case "broken":
			st.Lines = append(st.Lines, NABoxLine{Tone: "crit", Kind: "disk", Node: d.Node, Text: fmt.Sprintf("Disk %s%s on node %s is broken: replace it", d.Disk, where, d.Node), Href: naNodeHref(c, d.Node)})
		case "reconstructing":
			t := fmt.Sprintf("Disk %s on node %s is being rebuilt", d.Disk, d.Node)
			if d.Aggr != "" {
				t = fmt.Sprintf("Aggregate %s is rebuilding onto disk %s: its volumes are slower until it ends", d.Aggr, d.Disk)
			}
			st.Lines = append(st.Lines, NABoxLine{Tone: "warn", Kind: "raid", Node: d.Node, Aggr: d.Aggr, Text: t, Href: naAggrHref(c, d.Aggr)})
		default:
			st.Lines = append(st.Lines, NABoxLine{Tone: "warn", Kind: "disk", Node: d.Node, Text: fmt.Sprintf("Disk %s on node %s is %s", d.Disk, d.Node, d.Kind), Href: naNodeHref(c, d.Node)})
		}
	}
	for _, r := range b.Spares {
		if r.Cluster != c {
			continue
		}
		st.Spares = append(st.Spares, r)
		if r.Spares == 0 && r.InUse > 0 {
			if r.Shared {
				continue // ADP: spare partitions are not in disk_labels; "0 spare disks" would be wrong
			}
			st.Lines = append(st.Lines, NABoxLine{Tone: "crit", Kind: "spares", Node: r.Node,
				Text: fmt.Sprintf("Node %s has no spare %s disk (%d in use): the next %s failure leaves its RAID groups degraded, with no rebuild", r.Node, r.Type, r.InUse, r.Type),
				Href: naNodeHref(c, r.Node)})
		}
	}
	for _, a := range b.Aggrs[c] {
		switch {
		case a.State != "" && a.State != "online":
			st.Lines = append(st.Lines, NABoxLine{Tone: "crit", Kind: "aggr", Aggr: a.Aggr, Node: a.Node,
				Text: fmt.Sprintf("Aggregate %s is %s: its volumes and LUNs are not served", a.Aggr, a.State), Href: naAggrHref(c, a.Aggr)})
		case strings.Contains(a.RAIDStatus, "degraded") || strings.Contains(a.RAIDStatus, "failed"):
			st.Lines = append(st.Lines, NABoxLine{Tone: "crit", Kind: "raid", Aggr: a.Aggr, Node: a.Node,
				Text: fmt.Sprintf("Aggregate %s RAID is %s: one more disk failure can lose it", a.Aggr, a.RAIDStatus), Href: naAggrHref(c, a.Aggr)})
		case strings.Contains(a.RAIDStatus, "reconstruct"):
			dup := false
			for _, l := range st.Lines {
				dup = dup || l.Kind == "raid" && l.Aggr == a.Aggr
			}
			if !dup {
				st.Lines = append(st.Lines, NABoxLine{Tone: "warn", Kind: "raid", Aggr: a.Aggr, Node: a.Node,
					Text: fmt.Sprintf("Aggregate %s is rebuilding a disk (RAID %s): its volumes are slower until it ends", a.Aggr, a.RAIDStatus), Href: naAggrHref(c, a.Aggr)})
			}
		}
	}
	for _, n := range b.Nodes[c] {
		if n.NoTakeover != "" {
			st.Lines = append(st.Lines, NABoxLine{Tone: "crit", Kind: "ha", Node: n.Node,
				Text: fmt.Sprintf("Node %s cannot be taken over by %s now: %s", n.Node, orStr(n.Partner, "its partner"), n.NoTakeover), Href: naNodeHref(c, n.Node)})
		}
	}
	sort.SliceStable(st.Lines, func(i, j int) bool { return toneRank(st.Lines[i].Tone) < toneRank(st.Lines[j].Tone) })
	return st
}

// naBoxDeductions charges component problems to the NetApp health scores
// (category components). Nil box: nothing (the note says not read).
func naBoxDeductions(b *naBox, add func(kind, name string, d HealthDeduction)) {
	if b == nil {
		return
	}
	cl := map[string]bool{}
	for c := range b.DisksRead {
		cl[c] = true
	}
	for c := range b.Aggrs {
		cl[c] = true
	}
	for c := range b.Nodes {
		cl[c] = true
	}
	for c := range cl {
		for _, l := range b.cluster(c).Lines {
			title := map[string]string{"spares": "No spare disk", "disk": "Disk not healthy", "aggr": "Aggregate not online", "raid": "RAID rebuilding or degraded", "ha": "Takeover not possible"}[l.Kind]
			add(hkNetApp, c, HealthDeduction{Category: catComp, Severity: l.Tone, Rule: "ontap_" + l.Kind, Title: title, Detail: l.Text, Link: naArrayHref(c)})
		}
	}
}

// naBoxNotes says which component parts of a cluster were not read, for the
// health score's "uncertain" note: a score of 100 must not read as "no broken disk".
func naBoxNotes(b *naBox, cluster string) []string {
	nr := b.cluster(cluster).NotRead
	if len(nr) == 0 {
		return nil
	}
	return []string{"not read: " + strings.Join(nr, ", ")}
}

// naBoxFacts are one node's facts and problems from the component state.
func naNodeBoxFacts(b *naBox, cluster, node string) (facts []ObjFact, problems []ObjLine) {
	st := b.cluster(cluster)
	var sp []string
	known := false
	for _, r := range st.Spares {
		if r.Node != node {
			continue
		}
		known = true
		if r.Shared && r.Spares == 0 {
			sp = append(sp, r.Type+": partitioned (spare partitions not read)")
			continue
		}
		sp = append(sp, fmt.Sprintf("%s: %d", r.Type, r.Spares))
	}
	switch {
	case known:
		tone := ""
		for _, l := range st.Lines {
			if l.Kind == "spares" && l.Node == node {
				tone = "crit"
			}
		}
		facts = append(facts, ObjFact{Label: "Spare disks", Value: strings.Join(sp, ", "), Tone: tone, Title: "disk_labels container_type spare, per disk type"})
	case b != nil && b.DisksRead[cluster]:
		facts = append(facts, ObjFact{Label: "Spare disks", Value: "none listed", Tone: "warn", Title: "disk_labels has disks of the cluster but none owned by this node"})
	default:
		facts = append(facts, ObjFact{Label: "Spare disks", Value: "not read", Title: "No disk_labels for this cluster: Harvest's Disk template is off"})
	}
	for _, l := range st.Lines {
		if l.Node == node && l.Kind != "aggr" && l.Kind != "raid" {
			problems = append(problems, ObjLine{Tone: l.Tone, Text: l.Text})
		}
	}
	return facts, problems
}

// naAggrBoxFacts are one aggregate's state facts and problems.
func naAggrBoxFacts(b *naBox, cluster, aggr string) (facts []ObjFact, problems []ObjLine) {
	a := b.aggr(cluster, aggr)
	state, raid := "not read", "not read"
	stTone, rTone := "", ""
	if a != nil && a.State != "" {
		state = a.State
		if state != "online" {
			stTone = "crit"
		}
	}
	if a != nil && a.RAIDStatus != "" {
		raid = a.RAIDStatus
		if a.RAIDType != "" {
			raid = a.RAIDType + ", " + raid
		}
		switch {
		case strings.Contains(a.RAIDStatus, "degraded") || strings.Contains(a.RAIDStatus, "failed"):
			rTone = "crit"
		case strings.Contains(a.RAIDStatus, "reconstruct"):
			rTone = "warn"
		}
	}
	facts = append(facts, ObjFact{Label: "State", Value: state, Tone: stTone, Title: "aggr_labels state"},
		ObjFact{Label: "RAID", Value: raid, Tone: rTone, Title: "From the disks' state (SANset's direct ONTAP reader) or aggr_labels raid_status; stock Harvest has neither: EMS events tell a rebuild"})
	for _, l := range b.cluster(cluster).Lines {
		if l.Aggr == aggr {
			problems = append(problems, ObjLine{Tone: l.Tone, Text: l.Text})
		}
	}
	return facts, problems
}

// naBoxLink is the array page's link for one cluster's component list.
func naBoxLink(cluster string) string {
	return "/arrays/" + url.PathEscape(cluster) + "?platform=ontap"
}
