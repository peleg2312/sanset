package api

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// Array state causes (docs/diagnosis.md): what state an array is in, rather
// than how busy it is, explains a slow VM.
//
//	na-takeover         the LUN's node serves its taken-over HA partner too (or the LUN's
//	                    own node is taken over and its partner serves it alone):
//	                    node_labels{state, ha_partner} (Harvest Node template or SANset's
//	                    ONTAP reader) and Harvest's node_new_status, as takeover.go reads them
//	na-aggr-full        the LUN's aggregate 90 % full while writes wait in WAFL:
//	                    aggr_space_used / aggr_space_total (Harvest Aggregate template)
//	pmax-srp-full       the PowerMax SRP 95 % full, so the array allocates space while each
//	                    write waits: sanset_powermax_srp_used_bytes / _capacity_bytes
//	pf-sdc-disconnected the VM's host's PowerFlex SDC disconnected from the MDM: pflex_sdcs.state
//	                    (topology, hourly Sdc list)
//
// Every read is filtered to the VM's own nodes, aggregates, arrays and host.

// Limits (research: docs/diagnosis.md "Research behind the causes").
const (
	naAggrFullWarn, naAggrFullBad = 85.0, 90.0 // aggregate space used, % (NetApp KB: performance impact due to low aggregate free space)
	srpFullWarn, srpFullBad       = 90.0, 95.0 // SRP space used, % (Dell KB 000190439: synchronous allocation from 95 %)
)

// naDownStates: node_labels states of a node whose HA partner serves its
// disks (takeover.go reads the same).
var naDownStates = []string{"taken_over", "waiting_for_giveback", "down"}

// arrState is what the array state reads return.
type arrState struct {
	haState             map[string]float64 // cluster \x00 node \x00 ha_partner \x00 state -> 1
	haStatus            map[string]float64 // cluster/node -> Harvest node_new_status (1 up)
	aggrUsed, aggrTotal map[string]float64 // cluster/aggr -> bytes
	sdcs                []pfSDCRow         // the VM's host's SDCs on its PowerFlex systems
	// recon: disks reconstructing, cluster \x00 aggr \x00 disk -> 1 (the
	// NetApp box's read, netapp_box.go; filtered to the VM's aggregates).
	recon map[string]float64
}

// pfSDCRow is the VM's host's PowerFlex client on one system.
type pfSDCRow struct {
	system, name, state string
	vols                int // the VM's volumes on that system
}

// naArrQueries reads the HA state of the LUNs' nodes and their partners and
// the space of their aggregates (after naDeepQueries, on the same sub).
func naArrQueries(sub *queries, p *platformData, cl string, nodes, aggrs []string) {
	x := &p.arr
	hk := func(l map[string]string) string {
		return strings.Join([]string{l["cluster"], l["node"], l["ha_partner"], strings.ToLower(l["state"])}, "\x00")
	}
	haQ := func(ns []string) string {
		return "max by (cluster, node, ha_partner, state) (last_over_time(node_labels{" + cl + ",node=~" + metricRE(ns) + "}[20m]))"
	}
	own := uniq(append([]string(nil), nodes...))
	sub.run(haQ(own), hk, &x.haState)
	if len(aggrs) > 0 {
		as := fmt.Sprintf("{%s,aggr=~%s}", cl, metricRE(uniq(append([]string(nil), aggrs...))))
		ak := func(l map[string]string) string { return naKeyStr(l["cluster"], l["aggr"]) }
		sub.run("max by (cluster, aggr) (last_over_time(aggr_space_used"+as+"[2h]))", ak, &x.aggrUsed)
		sub.run("max by (cluster, aggr) (last_over_time(aggr_space_total"+as+"[2h]))", ak, &x.aggrTotal)
		sub.run(qNABadDisks, func(l map[string]string) string {
			if l["state"] != "reconstructing" || l["aggr"] == "" {
				return ""
			}
			return strings.Join([]string{l["cluster"], l["aggr"], l["disk"]}, "\x00")
		}, &x.recon)
	}
	sub.wg.Wait()
	// The partners: their own state, and Harvest's status of every node.
	var more []string
	for k := range x.haState {
		if f := strings.Split(k, "\x00"); len(f) == 4 && f[2] != "" && !slices.Contains(own, f[2]) {
			more = append(more, f[2])
		}
	}
	more = uniq(more)
	var part map[string]float64
	if len(more) > 0 {
		sub.run(haQ(more), hk, &part)
	}
	all := uniq(append(append([]string(nil), own...), more...))
	sub.run("max by (cluster, node) (last_over_time(node_new_status{"+cl+",node=~"+metricRE(all)+"}[20m]))",
		func(l map[string]string) string { return naKeyStr(l["cluster"], l["node"]) }, &x.haStatus)
	sub.wg.Wait()
	if x.haState == nil && len(part) > 0 {
		x.haState = map[string]float64{}
	}
	for k, v := range part {
		x.haState[k] = v
	}
}

// naTakeover is one HA pair in a takeover: serving runs both nodes' work.
type naTakeover struct {
	cluster, serving, down, state string
	ownDown                       bool // the LUN's own node is the one taken over
}

// naTakeovers lists the takeovers that touch the VM's LUN nodes, keyed by
// cluster/LUN node. A node is down when node_labels says taken over,
// waiting for giveback or down, or Harvest's node_new_status is 0.
func (x *arrState) naTakeovers(na []naLun) map[string]naTakeover {
	partner, state := map[string]string{}, map[string]string{}
	for k := range x.haState {
		f := strings.Split(k, "\x00")
		if len(f) != 4 {
			continue
		}
		nk := naKeyStr(f[0], f[1])
		if f[2] != "" {
			partner[nk] = f[2]
		}
		if slices.Contains(naDownStates, f[3]) {
			state[nk] = f[3]
		}
	}
	downOf := func(cluster, node string) string {
		nk := naKeyStr(cluster, node)
		if st := state[nk]; st != "" {
			return st
		}
		if v, ok := x.haStatus[nk]; ok && v < 0.5 {
			return "down"
		}
		return ""
	}
	out := map[string]naTakeover{}
	for _, l := range na {
		nk := naKeyStr(l.cluster, l.node)
		if _, done := out[nk]; done {
			continue
		}
		p := partner[nk]
		if st := downOf(l.cluster, l.node); st != "" {
			out[nk] = naTakeover{cluster: l.cluster, serving: p, down: l.node, state: st, ownDown: true}
		} else if p != "" {
			if st := downOf(l.cluster, p); st != "" {
				out[nk] = naTakeover{cluster: l.cluster, serving: l.node, down: p, state: st}
			}
		}
	}
	return out
}

// naHAWords: a down state in words ("is taken over").
func naHAWords(st string) string {
	switch st {
	case "waiting_for_giveback":
		return "is taken over, waiting for giveback"
	case "down":
		return "is down"
	}
	return "is taken over"
}

// naArrHop is the "NetApp HA pair and aggregate space" step: per LUN node
// whether it or its partner is taken over, per aggregate its space used.
func (p *platformData) naArrHop() *DiagHop {
	x := &p.arr
	if len(p.na) == 0 {
		return nil
	}
	var items []DiagItem
	tos := x.naTakeovers(p.na)
	seen := map[string]bool{}
	known := map[string]bool{} // cluster/node with HA labels or status read
	for k := range x.haState {
		if f := strings.Split(k, "\x00"); len(f) == 4 {
			known[naKeyStr(f[0], f[1])] = true
		}
	}
	for k := range x.haStatus {
		known[k] = true
	}
	for _, l := range p.na {
		nk := naKeyStr(l.cluster, l.node)
		if seen[nk] || !known[nk] {
			continue
		}
		seen[nk] = true
		one, two := 1.0, 2.0
		c := Check{Label: "Nodes' work it carries (HA takeover)", Unit: "count", Now: &one, State: "ok", Note: "HA pair whole"}
		name, sub := l.node, naNodeSub(p.na, l.cluster, l.node)
		if to, ok := tos[nk]; ok {
			c.Now, c.State = &two, "bad"
			c.Note = to.down + " " + naHAWords(to.state)
			if to.ownDown {
				name = to.serving
				if name == "" {
					name = "HA partner of " + to.down
				}
				sub = "serves " + strings.TrimPrefix(naNodeSub(p.na, l.cluster, l.node), "owns ") + " for " + to.down
			}
		}
		items = append(items, DiagItem{Name: name, Sub: sub, Checks: []Check{c}})
	}
	// Aggregates of the LUNs' volumes.
	aseen := map[string]bool{}
	for _, l := range p.na {
		vk := naKeyStr(l.cluster, l.svm, l.volume)
		for ak := range p.aggrOf {
			a, ok := strings.CutPrefix(ak, vk+"/")
			k := naKeyStr(l.cluster, a)
			if !ok || a == "" || aseen[k] {
				continue
			}
			aseen[k] = true
			tot, ok := x.aggrTotal[k]
			if !ok || tot <= 0 {
				continue
			}
			c := limitCheck("Aggregate space used", "%", pctOf(x.aggrUsed[k], tot), nil, naAggrFullWarn, naAggrFullBad)
			if c.State == "bad" || c.State == "warn" {
				c.Note = "little free space: WAFL hunts for free blocks, consistency points run long"
			}
			cs := []Check{c}
			if ds := x.reconOf(l.cluster, a); len(ds) > 0 {
				// A fact, not a finding by itself: what the rebuild costs the VM shows in the
				// aggregate's disk busy (na-inside), and the disk verdicts name it (naReconText).
				cs = append(cs, Check{Label: "RAID reconstruction", Unit: "text", State: "ok", Note: "rebuilding onto disk " + strings.Join(ds, ", ")})
			}
			items = append(items, DiagItem{Name: a, Sub: "aggregate of volume " + l.volume + ", cluster " + l.cluster, Checks: cs})
		}
	}
	if len(items) == 0 {
		return nil
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return &DiagHop{Key: "na-ha", Layer: "NetApp HA pair and aggregate space", Items: items}
}

// naArrVerdict: a takeover or a full aggregate behind the slow LUN (it, c).
// Called before the inside-the-node rules: both explain what those see
// (a busy CPU, long consistency points). Reports whether one fired.
func naArrVerdict(d *Diagnosis, it *DiagItem, c *Check, find findFn, set setFn) bool {
	if !d.VM.Slow || it == nil || c == nil {
		return false
	}
	lun := fmt.Sprintf("LUN %s answers in %s%s. ", it.Name, msText(c.Now), againstNorm(c.Normal))
	hit := false
	if n, k := find("na-ha", "Nodes' work it carries", "bad"); n != nil {
		down, _, _ := strings.Cut(k.Note, " ")
		title := fmt.Sprintf("NetApp node %s runs alone: its HA partner %s", n.Name, k.Note)
		own := ""
		if strings.HasPrefix(n.Sub, "serves ") {
			own = " The LUN's own node is the one taken over, so its I/O now arrives on the partner's ports and paths."
		}
		if paths := naDeadPathsText(d); paths != "" {
			own += fmt.Sprintf(" %s on %s's LIFs, which went down with it: an effect of the takeover, not a switch or cable fault.", paths, down)
		}
		set("na-ha", "na-takeover", title,
			lun+"After a takeover one node serves both nodes' LUNs: its CPU, NVRAM and FC ports carry the work of two, so every LUN of the pair slows down. A busy CPU, consistency points or ports in the steps below are the effect, not the cause."+own,
			fmt.Sprintf("Find why %s went down (storage failover show -instance; event log show -node %s) and give back once it is healthy: storage failover giveback -ofnode %s.", down, down, down),
			"Until then, move or pause bulk work on the pair (backups, SnapMirror updates, efficiency scans), and do not patch or reboot the node left running.")
		hit = true
	}
	if a, f := find("na-ha", "Aggregate space used", "bad"); a != nil && !d.VM.SlowRead {
		top := ""
		if w, _ := find("na-where", "Time spent here", "bad"); w != nil {
			top = strings.TrimPrefix(w.Link, "#")
		}
		// Own evidence that writes wait in WAFL, not only a full aggregate.
		why := ""
		switch {
		case in(top, "suspend", "disk"):
			why = map[string]string{"suspend": "the volume's time goes to WAFL suspends (consistency points)", "disk": "the volume's time goes to the aggregate's disks"}[top]
		default:
			for _, l := range []string{"Back-to-back consistency points", "Deferred back-to-back", "Time in consistency points"} {
				if _, x := find("na-inside", l, "bad", "warn"); x != nil && why == "" {
					why = lowerFirst(l) + " " + pctText(x.Now)
				}
			}
			if _, h := find("na-node", "Aggregate "+a.Name, "bad", "warn"); h != nil && why == "" {
				why = "the aggregate is at " + pctText(h.Now) + " of its optimal point"
			}
		}
		if why != "" && (top == "" || in(top, "suspend", "disk", "data", "nvlog")) {
			set("na-ha", "na-aggr-full", fmt.Sprintf("NetApp aggregate %s is %s full: writes wait for free space", a.Name, pctText(f.Now)),
				lun+fmt.Sprintf("Aggregate %s is %s used, and %s. Past about 90%% (SANset's limit; it warns from 85%%) WAFL finds few free stripes: each consistency point reads before it writes and runs long, so writes wait for it. Busy disks or long consistency points are the effect of the missing free space.", a.Name, pctText(f.Now), why),
				fmt.Sprintf("Free space until it is under 85%%, the warning level: move a volume to another aggregate (volume move start), delete old snapshots, or add disks. See it with storage aggregate show-space -aggregate-name %s.", a.Name),
				"Keep volume autosize and snapshot autodelete from filling it again (volume autosize, volume snapshot autodelete).")
			hit = true
		}
	}
	return hit
}

// pmaxSRPSpaceQueries reads the space of every SRP on the VM's arrays.
func pmaxSRPSpaceQueries(q *queries, p *pmaxDeep, as string) {
	k := func(l map[string]string) string { return l["array"] + "/" + l["srp"] }
	q.run("max by (array, srp) (last_over_time(sanset_powermax_srp_used_bytes"+as+"[3h]))", k, &p.srpUsed)
	q.run("max by (array, srp) (last_over_time(sanset_powermax_srp_capacity_bytes"+as+"[3h]))", k, &p.srpCap)
}

// srpSpaceChecks: the array's SRP space used. The topology does not say
// which SRP a group draws from (topology/read.go), so with several SRPs
// the least full one counts: the group's is at least that full.
func (p *pmaxDeep) srpSpaceChecks(a string) []Check {
	var name string
	var pct *float64
	n := 0
	for k, tot := range p.srpCap {
		srp, ok := strings.CutPrefix(k, a+"/")
		if !ok || tot <= 0 {
			continue
		}
		u, ok := p.srpUsed[k]
		if !ok {
			continue
		}
		n++
		v := 100 * u / tot
		if pct == nil || v < *pct || v == *pct && srp < name {
			name, pct = srp, &v
		}
	}
	if pct == nil {
		return nil
	}
	*pct = math.Min(math.Round(*pct*10)/10, 100) // used over total can pass 100 between two polls: a pool is never more than full
	c := limitCheck("SRP space used", "%", pct, nil, srpFullWarn, srpFullBad)
	c.Note = name
	if n > 1 {
		c.Note = fmt.Sprintf("every SRP of the array, least full %s", name)
	}
	switch c.State {
	case "bad":
		c.Note += ": past 95% PowerMax allocates space while each new write waits"
	case "warn":
		c.Note += ": near the reserved capacity, snapshots and clones may fail"
	}
	return []Check{c}
}

// pmaxSRPFullVerdict: the group's writes are slow and its array's SRP is
// past 95 % (writes only: reads of written data need no new space).
// Called before the pool and write-pending rules, which it explains.
func pmaxSRPFullVerdict(d *Diagnosis, resp string, arraySlow *Check, find findFn, set setFn) {
	if resp != "Write response" || arraySlow == nil || !d.VM.Slow {
		return
	}
	it, c := find("pool", "SRP space used", "bad")
	if it == nil {
		return
	}
	g, _ := find("group", resp, "bad", "warn")
	srp, _, _ := strings.Cut(c.Note, ":")
	srp = strings.TrimPrefix(srp, "every SRP of the array, least full ")
	group := "The storage group"
	if g != nil {
		group = "Storage group " + g.Name
	}
	set("pool", "pmax-srp-full", fmt.Sprintf("PowerMax pool %s on %s is %s full: writes wait for new space", srp, it.Sub, pctText(c.Now)),
		fmt.Sprintf("%s writes in %s%s. Past 95%% used PowerMax stops allocating space ahead of the writes: a write to a track not yet allocated waits while the array finds space for it (Dell KB 000190439). Past the reserved capacity, SnapVX snapshots and Storage vMotion (XCOPY) inside the array can fail too. SANset compares used to usable capacity; Dell's alert uses effective used capacity.",
			group, msText(arraySlow.Now), againstNorm(arraySlow.Normal))+srpTrendWords(d, it.Sub, srp),
		"Free space: expire old SnapVX snapshots, delete devices no host uses (Reclaim page), run space reclamation (UNMAP) on the VMFS datastores (vSphere Client: datastore > Configure > Space reclamation, or PowerCLI).",
		"Stop new migrations and clones until the pool is under 90%, and plan capacity (Unisphere: Storage > Storage Resource Pools).")
}

// pfSDCsOf reads the VM's host's SDCs on the PowerFlex systems of its
// volumes from the topology (no metric: the hourly Sdc list's state).
func pfSDCsOf(ctx context.Context, t *topology.Snapshot, d *topology.VMDetail, pf []pfRef) []pfSDCRow {
	if t == nil || d == nil || d.Host == "" || len(pf) == 0 {
		return nil
	}
	vols := map[string]int{}
	for _, r := range pf {
		vols[r.system]++
	}
	rows, err := t.Rows(ctx, `SELECT x.system AS system, x.name AS name, COALESCE(x.state,'') AS state FROM pflex_sdcs x
 JOIN hosts h ON h.id = x.host_id JOIN vcenters c ON c.id = h.vc_id WHERE c.name = ? AND h.name = ? ORDER BY x.system, x.name`, d.VC, d.Host)
	if err != nil {
		return nil
	}
	var out []pfSDCRow
	for _, r := range rows {
		sys := rowStr(r, "system")
		if vols[sys] == 0 {
			continue
		}
		out = append(out, pfSDCRow{system: sys, name: rowStr(r, "name"), state: rowStr(r, "state"), vols: vols[sys]})
	}
	return out
}

// pfSDCDisconnected: the SDC state that means cut off from the MDM.
func pfSDCDisconnected(st string) bool {
	return strings.EqualFold(strings.TrimSpace(st), "disconnected")
}

// pfSDCHop is the "PowerFlex client (SDC) on the host" step.
func (p *platformData) pfSDCHop() *DiagHop {
	if len(p.arr.sdcs) == 0 {
		return nil
	}
	var items []DiagItem
	for _, s := range p.arr.sdcs {
		n, zero := float64(s.vols), 0.0
		c := Check{Label: "Volumes behind a disconnected SDC", Unit: "count", Now: &zero, State: "ok", Note: "connected to the MDM"}
		if s.state == "" {
			c.Note = "state not reported"
		}
		if pfSDCDisconnected(s.state) {
			c.Now, c.State = &n, "bad"
			c.Note = "mdmConnectionState " + s.state + ": it does I/O on its last map of the data"
		}
		items = append(items, DiagItem{Name: s.name, Sub: "SDC on host " + p.host + ", PowerFlex " + s.system,
			Link: objHref("pflex-sdc", "system", s.system, "sdc", s.name), Checks: []Check{c}})
	}
	return &DiagHop{Key: "pf-sdc", Layer: "PowerFlex client (SDC) on the host", Items: items}
}

// pfSDCVerdict: the VM's host's SDC is cut off from the MDM. Called first
// among the PowerFlex rules; reports whether it fired.
func pfSDCVerdict(d *Diagnosis, find findFn, set setFn) bool {
	if !d.VM.Slow {
		return false
	}
	s, _ := find("pf-sdc", "Volumes behind a disconnected SDC", "bad")
	if s == nil {
		return false
	}
	vol := ""
	if v, c := find("pf-volume", "Write latency", "bad", "warn"); v != nil {
		vol = fmt.Sprintf(" Volume %s answers in %s%s.", v.Name, msText(c.Now), againstNorm(c.Normal))
	}
	sys := s.Sub[strings.LastIndex(s.Sub, "PowerFlex ")+len("PowerFlex "):]
	set("pf-sdc", "pf-sdc-disconnected", fmt.Sprintf("This host's PowerFlex client (SDC %s) is cut off from the MDM", s.Name),
		"The SDC on the VM's host lost its connection to PowerFlex's metadata manager (MDM) on "+sys+". It keeps sending I/O by its last map of where the data lives; after any change in the system (an SDS rebuild, rebalance or maintenance) parts of that map are wrong, so those I/Os fail and are retried, and the next change can drop the datastore."+vol,
		fmt.Sprintf("See why SDC %s is cut off: PowerFlex Manager (or scli --query_all_sdc on the MDM) shows its state and the MDM addresses it knows; in vCenter check the host's VMkernel ports for the PowerFlex data networks reach the MDM addresses (Host > Configure > Networking).", s.Name),
		"Fix its MDM address list if it is wrong (the scini module's IoctlMdmIPStr, Dell KB 000193693: set it with PowerCLI Get-VMHostModule scini | Set-VMHostModule, then reboot the host in maintenance mode), or the network to the MDMs. Until it is connected again, vMotion the VMs to hosts whose SDC is connected and hold any PowerFlex maintenance.")
	return true
}

// srpTrendWords: when the SRP crossed 95 % and how fast it grows
// (diagnose_dell_culprit.go read it), or "".
func srpTrendWords(d *Diagnosis, arrName, srp string) string {
	if d.dell == nil {
		return ""
	}
	for k, tr := range d.dell.srp {
		a, name, _ := strings.Cut(k, "/")
		if name != srp || arrayName(a) != arrName {
			continue
		}
		out := ""
		if tr.Crossed > 0 {
			out = fmt.Sprintf(" It went past 95%% used at %s (last 7 days).", clockDay(tr.Crossed))
		}
		left := tr.Capacity - tr.Used
		if tr.JumpSince > 0 { // a fast fill: the 7-day pace says nothing about what filled it
			now := 100 * tr.Used / tr.Capacity
			out += fmt.Sprintf(" It filled fast: from %.0f%% to %.0f%% used within %s after %s (about %s)", tr.JumpFrom, now, fmtDur(tr.JumpSecs), clockAt(tr.JumpSince), objBytes((now-tr.JumpFrom)/100*tr.Capacity))
			if tr.PerDay > 0 {
				out += fmt.Sprintf(", where it usually grows about %s a day", objBytes(tr.PerDay))
			}
			out += ": something wrote or copied that much into it (a restore, clones or Storage vMotions, a snapshot that grows)."
			switch {
			case tr.JumpHeld:
				out += fmt.Sprintf(" It has held at that level since; %s is left.", objBytes(math.Max(0, left)))
			case left > 0:
				out += fmt.Sprintf(" It is still growing; %s is left.", objBytes(left))
			}
			return out
		}
		if tr.PerDay > 0 {
			out += fmt.Sprintf(" It grew about %s a day over the last 7 days", objBytes(tr.PerDay))
			if left > 0 {
				out += fmt.Sprintf("; %s is left, about %s at that rate", objBytes(left), fmtDur(left/tr.PerDay*86400))
			}
			out += "."
		}
		return out
	}
	return ""
}

// reconOf: the disks of aggregate aggr (cluster cl) that reconstruct now, sorted.
func (x *arrState) reconOf(cl, aggr string) []string {
	var out []string
	for k := range x.recon {
		if f := strings.Split(k, "\x00"); len(f) == 3 && f[0] == cl && f[1] == aggr && f[2] != "" {
			out = append(out, f[2])
		}
	}
	sort.Strings(out)
	return out
}

// naReconText: what a RAID reconstruction on aggregate aggr adds to a verdict
// about its disks. With a culprit that rose with the latency it is steady
// work beside the cause, not what changed; without one it is the likely
// reason the disks are busy. "" when the aggregate does not reconstruct.
func naReconText(d *Diagnosis, aggr string, culprit bool) string {
	for _, h := range d.Hops {
		if h.Key != "na-ha" {
			continue
		}
		for i := range h.Items {
			if h.Items[i].Name != aggr {
				continue
			}
			if c := findCheck(&h.Items[i], "RAID reconstruction"); c != nil {
				if culprit {
					return fmt.Sprintf(" Aggregate %s is also %s (RAID reconstruction): that adds disk work for every volume on it, but it does not explain the rise, which came with the load above; let it finish (storage aggregate show-status -aggregate %s).", aggr, c.Note, aggr)
				}
				return fmt.Sprintf(" Aggregate %s is %s (RAID reconstruction): the rebuild reads every disk of the RAID group, the likely reason its disks are busy; it ends by itself (storage aggregate show-status -aggregate %s shows its progress).", aggr, c.Note, aggr)
			}
		}
	}
	return ""
}
