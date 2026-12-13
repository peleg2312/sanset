package api

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// The NetApp culprit: when the time goes to something the LUNs of a node,
// an aggregate or a volume share (a QoS policy on the volume, the
// aggregate's disks, the node's NVRAM and consistency points, its protocol
// CPU), the diagnosis names WHO loads it: the LUN whose own load rose
// most against its normal (IOPS, read IOPS or write MB/s, as the cause
// needs), the VM behind it and when it rose. Other ONTAP objects a verdict
// names come from here too: the down FC LIFs of the LUN's owning node, the
// busiest disk of the aggregate, the QoS policy and where it sits, and the
// VM on a datastore LUN whose writes rose with its misaligned share.
//
// Reads (one per metric, filtered to the VM's owning nodes): lun IOPS, read
// IOPS and write bytes now and their 4-week medians, disk_busy per disk of
// the VM's aggregates. Topology: the culprit LUN's VMs and the SVM's LIFs.
// No new source calls: every series is one SANset already stores.

// Rise rules for a culprit: twice its normal and this much more.
const (
	naCulX       = 2.0
	naCulIOPS    = 1000.0 // IOPS (also read IOPS)
	naCulWriteMB = 50.0   // write MB/s
)

// naLunLoad is one LUN on the owning nodes: its load now and normally.
type naLunLoad struct {
	cluster, svm, volume, lun, node string
	io, ioN, rd, rdN, wb, wbN       float64 // IOPS, read IOPS, write bytes/s; *N: 4-week median
	hasIO, hasRd, hasWB             bool
}

// naCulprit is the LUN (and VM) a shared-resource cause is laid on.
type naCulprit struct {
	cluster, svm, volume, lun, node string
	what                            string  // "IOPS", "read IOPS", "write MB/s"
	now, norm                       float64 // in what's unit (MB/s for write MB/s)
	sameVolume                      bool    // in one of the VM's own volumes
	vm, vmVC                        string  // the busiest VM on it by the same measure ("" unknown)
	vmNow                           float64
	rose                            time.Time // when its IOPS rose (zero: not seen in the last hours)
}

// naCul is what the culprit reads return.
type naCul struct {
	loads    []naLunLoad
	byIO     *naCulprit            // the biggest IOPS riser on the nodes
	byRd     *naCulprit            // the biggest read IOPS riser
	byWB     *naCulprit            // the biggest write MB/s riser
	byVolIO  map[string]*naCulprit // cluster/svm/volume -> the biggest IOPS riser in it (a volume QoS policy)
	lunVMs   map[string][]string   // cluster/svm/volume/lun -> VM names on it (the VM's own LUNs under a QoS limit)
	qos      map[string]naQoS      // cluster/svm/volume -> its QoS (volumes with throttle time only)
	disk     map[string]naDiskTop  // cluster/aggr -> its busiest disk
	lifsDown map[string][]naLIFRow
	misVM    *naMisVM // the VM on a misaligned datastore LUN whose writes rose most
}

// naDiskTop is the busiest disk of an aggregate.
type naDiskTop struct {
	disk, rg  string
	busy, avg float64 // the disk's busy %, the other disks' average
}

// naMisVM: on a LUN with misaligned writes, the VM (not the slow one) whose writes rose most.
type naMisVM struct {
	lun, vm, vmVC   string
	wiops, wiopsN   float64
	others          int // VMs on the LUN besides the slow one
	slowWIOPS, slow float64
}

// naCulQueries reads the culprit candidates (after the LUN and deep reads, on
// the same sub). nodes are the LUNs' owning nodes.
func (s *Server) naCulQueries(sub *queries, p *platformData, cl string, nodes []string) {
	if len(p.na) == 0 || len(nodes) == 0 {
		return
	}
	x := &p.cul
	ctx := sub.ctx
	ns := fmt.Sprintf("{%s,node=~%s}", cl, metricRE(uniq(append([]string(nil), nodes...))))
	by := "max by (" + naLUNBy + ", node) "
	key := func(l map[string]string) string { return naLUNKey(l) + "\x00" + l["node"] }
	var io, ioN, rd, rdN, wb, wbN map[string]float64
	sub.run(by+naOps(func(m string) string { return "avg_over_time(" + m + ns + "[15m])" }), key, &io)
	sub.run(norm28(by+naOps(func(m string) string { return "quantile_over_time(0.5, " + m + ns + "[28d])" })), key, &ioN)
	sub.run(by+"(avg_over_time(lun_read_ops"+ns+"[15m]))", key, &rd)
	sub.run(norm28(by+"(quantile_over_time(0.5, lun_read_ops"+ns+"[28d]))"), key, &rdN)
	sub.run(by+"(avg_over_time(lun_write_data"+ns+"[15m]))", key, &wb)
	sub.run(norm28(by+"(quantile_over_time(0.5, lun_write_data"+ns+"[28d]))"), key, &wbN)
	// The aggregates' disks, busiest first (naAggrDisks reads the same series).
	var dbusy map[string]float64
	var aggrs []string
	for k := range p.aggrOf {
		if a := k[strings.LastIndex(k, "/")+1:]; a != "" {
			aggrs = append(aggrs, a)
		}
	}
	if len(aggrs) > 0 {
		as := fmt.Sprintf("{%s,aggr=~%s}", cl, metricRE(uniq(aggrs)))
		sub.run("max by (cluster, aggr, disk, raid_group) (avg_over_time(disk_busy"+as+"[15m]))",
			func(l map[string]string) string {
				return naKeyStr(l["cluster"], l["aggr"]) + "\x00" + l["disk"] + "\x00" + l["raid_group"]
			}, &dbusy)
	}
	sub.wg.Wait()
	x.loads = naLoadsOf(io, ioN, rd, rdN, wb, wbN)
	x.disk = naDiskTops(dbusy)
	own := map[string]bool{}
	for _, l := range p.na {
		own[naKeyStr(l.cluster, l.svm, l.volume, l.lun)] = true
	}
	ownVol := map[string]bool{}
	for _, l := range p.na {
		ownVol[naKeyStr(l.cluster, l.svm, l.volume)] = true
	}
	x.byIO = naTopRiser(x.loads, own, ownVol, "IOPS")
	x.byRd = naTopRiser(x.loads, own, ownVol, "read IOPS")
	x.byWB = naTopRiser(x.loads, own, ownVol, "write MB/s")
	// The VM behind each, and when it rose.
	if p.t != nil {
		seen := map[*naCulprit]bool{}
		for _, c := range []*naCulprit{x.byIO, x.byRd, x.byWB} {
			if c == nil || seen[c] {
				continue
			}
			seen[c] = true
			s.naCulVM(ctx, p.t, c)
		}
	}
	// QoS of the volumes whose time goes to the throttle.
	for k, v := range p.naDelay {
		i := strings.LastIndex(k, "/")
		if i < 0 || v < 0.5 {
			continue
		}
		if code, _ := delayCenter(k[i+1:]); code != "throttle" {
			continue
		}
		f := strings.Split(k[:i], "/")
		if len(f) != 3 {
			continue
		}
		if x.qos == nil {
			x.qos = map[string]naQoS{}
		}
		vk := k[:i]
		q := s.readQoS(ctx, f[0], f[1], f[2])
		x.qos[vk] = q
		// Every VM on the VM's own LUNs there shares the limit; on a volume
		// policy so does every LUN of the volume: the one that rose used it up.
		for _, l := range p.na {
			if naKeyStr(l.cluster, l.svm, l.volume) != vk || p.t == nil {
				continue
			}
			if x.lunVMs == nil {
				x.lunVMs = map[string][]string{}
			}
			x.lunVMs[naKeyStr(vk, l.lun)] = naLUNVMNames(ctx, p.t, l.cluster, l.svm, l.volume, l.lun)
		}
		if _, onLUN := q.LUN[naOwnLUNIn(p.na, vk)]; q.Volume != "" && !onLUN {
			var in []naLunLoad
			for _, l := range x.loads {
				if naKeyStr(l.cluster, l.svm, l.volume) == vk {
					in = append(in, l)
				}
			}
			if c := naTopRiser(in, own, ownVol, "IOPS"); c != nil {
				if p.t != nil {
					s.naCulVM(ctx, p.t, c)
				}
				if x.byVolIO == nil {
					x.byVolIO = map[string]*naCulprit{}
				}
				x.byVolIO[vk] = c
			}
		}
	}
	// Down FC LIFs of the SVMs, with their home node and port.
	if p.t != nil {
		for _, l := range p.na {
			for _, lf := range naLIFs(ctx, p.t, "cluster = ? AND svm = ?", l.cluster, l.svm) {
				st := naLIFStateOf(p.lifState, lf.Cluster, lf.SVM, lf.Name)
				if st == "" {
					st = lf.State // the inventory's, when Harvest sends no live state
				}
				if lifUp(st) || orStr(lf.HomeNode, lf.Node) != l.node {
					continue
				}
				nk := naKeyStr(l.cluster, l.node)
				if x.lifsDown == nil {
					x.lifsDown = map[string][]naLIFRow{}
				}
				lf.State = st
				if !naHasLIF(x.lifsDown[nk], lf.Name) {
					x.lifsDown[nk] = append(x.lifsDown[nk], lf)
				}
			}
		}
	}
	// The VM on a misaligned LUN whose writes rose most.
	if p.t != nil && p.vmKey != "" {
		for _, l := range p.na {
			id := naKeyStr(l.cluster, l.svm, l.volume, l.lun)
			if v, ok := p.naPartial[id]; !ok || v < partialWarn {
				continue
			}
			if m := s.naMisalignedVM(ctx, p.t, l, p.vmKey); m != nil {
				x.misVM = m
				break
			}
		}
	}
}

// naOwnLUNIn is the VM's first LUN in volume vk ("" none).
func naOwnLUNIn(na []naLun, vk string) string {
	for _, l := range na {
		if naKeyStr(l.cluster, l.svm, l.volume) == vk {
			return l.lun
		}
	}
	return ""
}

// naLUNVMNames are the VMs on one NetApp LUN (datastore or RDM), by name.
func naLUNVMNames(ctx context.Context, t *topology.Snapshot, cluster, svm, volume, lun string) []string {
	rows, err := naVolumeLUNs(ctx, t, cluster, svm, volume)
	if err != nil {
		return nil
	}
	for _, r := range rows {
		if r.Name != lun || r.NAA == "" {
			continue
		}
		vms, _ := vmsOnDevices(ctx, t, []string{r.NAA})
		var out []string
		for _, v := range vms {
			out = append(out, v.Name)
		}
		sort.Strings(out)
		return out
	}
	return nil
}

// naLIFStateOf is a LIF's live state from the lifState reads ("" not read).
func naLIFStateOf(m map[string]float64, cluster, svm, lif string) string {
	st := pickLIFStates(m)
	return st[naKeyStr(cluster, svm, lif)]
}

func naHasLIF(ls []naLIFRow, name string) bool {
	for _, l := range ls {
		if l.Name == name {
			return true
		}
	}
	return false
}

// naLoadsOf joins the per-LUN reads (keys: cluster/svm/volume/lun \x00 node).
func naLoadsOf(io, ioN, rd, rdN, wb, wbN map[string]float64) []naLunLoad {
	all := map[string]*naLunLoad{}
	get := func(k string) *naLunLoad {
		if x := all[k]; x != nil {
			return x
		}
		id, node, _ := strings.Cut(k, "\x00")
		f := strings.Split(id, "/")
		if len(f) != 4 {
			return nil
		}
		x := &naLunLoad{cluster: f[0], svm: f[1], volume: f[2], lun: f[3], node: node}
		all[k] = x
		return x
	}
	for k, v := range io {
		if x := get(k); x != nil {
			x.io, x.hasIO = v, true
			x.ioN = ioN[k]
		}
	}
	for k, v := range rd {
		if x := get(k); x != nil {
			x.rd, x.hasRd = v, true
			x.rdN = rdN[k]
		}
	}
	for k, v := range wb {
		if x := get(k); x != nil {
			x.wb, x.hasWB = v, true
			x.wbN = wbN[k]
		}
	}
	out := make([]naLunLoad, 0, len(all))
	for _, x := range all {
		out = append(out, *x)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return naKeyStr(a.cluster, a.svm, a.volume, a.lun, a.node) < naKeyStr(b.cluster, b.svm, b.volume, b.lun, b.node)
	})
	return out
}

// naTopRiser is the LUN (not one of the VM's own) whose load in what rose
// most over its normal: at least twice it and naCulIOPS (naCulWriteMB) more.
// A LUN in one of the VM's own volumes wins a near tie (it shares the most).
func naTopRiser(ls []naLunLoad, own, ownVol map[string]bool, what string) *naCulprit {
	var best *naCulprit
	bestRise := 0.0
	for _, l := range ls {
		if own[naKeyStr(l.cluster, l.svm, l.volume, l.lun)] {
			continue
		}
		var now, norm, min float64
		switch what {
		case "IOPS":
			if !l.hasIO {
				continue
			}
			now, norm, min = l.io, l.ioN, naCulIOPS
		case "read IOPS":
			if !l.hasRd {
				continue
			}
			now, norm, min = l.rd, l.rdN, naCulIOPS
		case "write MB/s":
			if !l.hasWB {
				continue
			}
			now, norm, min = l.wb/(1<<20), l.wbN/(1<<20), naCulWriteMB
		}
		rise := now - norm
		if rise < min || now < naCulX*norm {
			continue
		}
		same := ownVol[naKeyStr(l.cluster, l.svm, l.volume)]
		score := rise
		if same {
			score *= 1.1
		}
		if best == nil || score > bestRise {
			best = &naCulprit{cluster: l.cluster, svm: l.svm, volume: l.volume, lun: l.lun, node: l.node, what: what, now: now, norm: norm, sameVolume: same}
			bestRise = score
		}
	}
	return best
}

// naCulVM names the busiest VM on the culprit LUN by the same measure, and
// when the LUN's IOPS rose.
func (s *Server) naCulVM(ctx context.Context, t *topology.Snapshot, c *naCulprit) {
	if rows, err := naVolumeLUNs(ctx, t, c.cluster, c.svm, c.volume); err == nil {
		for _, r := range rows {
			if r.Name != c.lun || r.NAA == "" {
				continue
			}
			vms, err := vmsOnDevices(ctx, t, []string{r.NAA})
			if err != nil || len(vms) == 0 {
				break
			}
			st := s.objVMStats(ctx, vms)
			for _, v := range vms {
				m := st[v.VC+"/"+v.Name]
				var x float64
				switch c.what {
				case "read IOPS":
					x = m["riops"]
				case "write MB/s":
					x = m["wkbps"] / 1024
				default:
					x = m["riops"] + m["wiops"]
				}
				if c.vm == "" || x > c.vmNow {
					c.vm, c.vmVC, c.vmNow = v.Name, v.VC, x
				}
			}
			break
		}
	}
	_, rose := s.naLUNNormRose(ctx, naLUNSel([]string{c.cluster}, []string{c.volume}, []string{c.lun}), 6*time.Hour)
	for _, at := range rose {
		if c.rose.IsZero() || at.Before(c.rose) {
			c.rose = at
		}
	}
}

// naMisalignedVM: on the VM's misaligned LUN l, the other VM whose write
// IOPS rose most over its 7-day median (nil: no other VM, or none rose).
func (s *Server) naMisalignedVM(ctx context.Context, t *topology.Snapshot, l naLun, slowVM string) *naMisVM {
	rows, err := naVolumeLUNs(ctx, t, l.cluster, l.svm, l.volume)
	if err != nil {
		return nil
	}
	for _, r := range rows {
		if r.Name != l.lun || r.NAA == "" {
			continue
		}
		vms, err := vmsOnDevices(ctx, t, []string{r.NAA})
		if err != nil || len(vms) < 2 {
			return nil
		}
		st := s.objVMStats(ctx, vms)
		out := &naMisVM{lun: l.lun}
		best := 0.0
		for _, v := range vms {
			k := v.VC + "/" + v.Name
			m := st[k]
			if k == slowVM {
				out.slowWIOPS, out.slow = m["wiops"], m["wiops_n"]
				continue
			}
			out.others++
			rise := m["wiops"] - m["wiops_n"]
			if rise >= 200 && m["wiops"] >= naCulX*m["wiops_n"] && rise > best {
				best = rise
				out.vm, out.vmVC, out.wiops, out.wiopsN = v.Name, v.VC, m["wiops"], m["wiops_n"]
			}
		}
		if out.vm == "" {
			return nil
		}
		return out
	}
	return nil
}

// naDiskTops is the busiest disk of each aggregate and the others' average.
func naDiskTops(busy map[string]float64) map[string]naDiskTop {
	type acc struct {
		top      naDiskTop
		sum      float64
		n        int
		has, set bool
	}
	by := map[string]*acc{}
	for k, v := range busy {
		f := strings.Split(k, "\x00")
		if len(f) != 3 || f[1] == "" {
			continue
		}
		a := by[f[0]]
		if a == nil {
			a = &acc{}
			by[f[0]] = a
		}
		a.sum += v
		a.n++
		if !a.set || v > a.top.busy || v == a.top.busy && f[1] < a.top.disk {
			a.top = naDiskTop{disk: f[1], rg: f[2], busy: v}
			a.set = true
		}
	}
	out := map[string]naDiskTop{}
	for k, a := range by {
		t := a.top
		if a.n > 1 {
			t.avg = (a.sum - t.busy) / float64(a.n-1)
		}
		out[k] = t
	}
	return out
}

// onAggr says whether LUN c's volume sits on aggregate (cluster/aggr ak), by
// the volumes the deep reads found on the VM's aggregates.
func (x *naDeep) onAggr(c *naCulprit, ak string) bool {
	for k := range x.volOps {
		f := strings.Split(k, "/")
		if len(f) == 4 && f[0] == c.cluster && f[1] == c.svm && f[2] == c.volume && naKeyStr(f[0], f[3]) == ak {
			return true
		}
	}
	return false
}

// text is the culprit in words: "LUN ds_na_16 (volume vol_x, VM na-sql-100)
// at 11.6k IOPS against 2.7k normally, since 19:55".
func (c *naCulprit) text() string {
	if c == nil {
		return ""
	}
	where := "volume " + c.volume
	if c.sameVolume {
		where = "the same volume " + c.volume
	}
	s := "LUN " + c.lun + " (in " + where
	if c.vm != "" {
		s += ", VM " + c.vm
	}
	s += ") at " + c.amount(c.now) + " against " + c.amount(c.norm) + " normally"
	if !c.rose.IsZero() {
		s += ", since " + c.rose.Local().Format("15:04")
	}
	return s
}

func (c *naCulprit) amount(v float64) string {
	if c.what == "write MB/s" {
		return fmt.Sprintf("%.0f MB/s written", v)
	}
	return humanNum(v) + " " + c.what
}

// who is the culprit's short name for a fix: "LUN ds_na_16 (VM na-sql-100)".
func (c *naCulprit) who() string {
	s := "LUN " + c.lun
	if c.vm != "" {
		s += " (VM " + c.vm + ")"
	}
	return s
}

// naCulFor picks the culprit of a cause: the riser in the measure it needs,
// limited to a node (the node's CPU and NVRAM) or an aggregate (its disks).
func (d *Diagnosis) naCulFor(what, node, aggr string) *naCulprit {
	x := d.naCul
	if x == nil {
		return nil
	}
	var c *naCulprit
	switch what {
	case "read IOPS":
		c = x.byRd
	case "write MB/s":
		c = x.byWB
	default:
		c = x.byIO
	}
	if c == nil {
		return nil
	}
	if node != "" && c.node != node {
		return nil
	}
	if aggr != "" && d.naDeep != nil && !d.naDeep.onAggr(c, naKeyStr(c.cluster, aggr)) {
		return nil
	}
	return c
}

// naItemLoc reads cluster, SVM and volume back from a "NetApp LUN" item's
// sub ("NetApp ntap-01, SVM svm_esx, volume vol_x").
func naItemLoc(it *DiagItem) (cluster, svm, volume string) {
	if it == nil {
		return
	}
	for _, f := range strings.Split(it.Sub, ", ") {
		switch {
		case strings.HasPrefix(f, "NetApp "):
			cluster = strings.TrimPrefix(f, "NetApp ")
		case strings.HasPrefix(f, "SVM "):
			svm = strings.TrimPrefix(f, "SVM ")
		case strings.HasPrefix(f, "volume "):
			volume = strings.TrimPrefix(f, "volume ")
		}
	}
	return
}

// naThrottleText is the QoS verdict with the policy named: where it sits,
// its max, who shares it and (a volume policy) the LUN that used it up.
// ok false: the policy was not read (the generic text stands).
func naThrottleText(d *Diagnosis, it *DiagItem) (title, detail string, next []string, ok bool) {
	if d.naCul == nil || it == nil {
		return
	}
	cl, svm, vol := naItemLoc(it)
	vk := naKeyStr(cl, svm, vol)
	q, has := d.naCul.qos[vk]
	if !has {
		return
	}
	pg, on := q.LUN[it.Name], "LUN "+it.Name
	if pg == "" {
		pg, on = q.Volume, "volume "+vol
	}
	if pg == "" {
		return
	}
	pol := q.Policies[pg]
	max := pol.maxText()
	vms := d.naCul.lunVMs[naKeyStr(vk, it.Name)]
	share := ""
	if len(vms) > 1 {
		share = fmt.Sprintf(" Every VM on LUN %s shares that limit and is held back with it: %s.", it.Name, joinMax(vms, 6))
	}
	if strings.HasPrefix(on, "LUN ") {
		title = fmt.Sprintf("NetApp holds LUN %s back on purpose: QoS policy %s (max %s) sits on it", it.Name, pg, max)
		detail = fmt.Sprintf("QoS policy %s (max %s) is set on the LUN itself, and ONTAP delays its I/O to keep it under that max. It is a setting, not a fault.%s", pg, max, share)
		next = []string{
			fmt.Sprintf("Ask who set policy %s on LUN %s and why (\"What changed\" on the VM page says when).", pg, it.Name),
			fmt.Sprintf("Then raise its max to what the application needs (qos policy-group modify -policy-group %s -max-throughput <N>iops), or take it off the LUN (lun modify -vserver %s -path /vol/%s/%s -qos-policy-group none).", pg, svm, vol, it.Name),
		}
		ok = true
		return
	}
	// On the volume: every LUN of the volume shares the one limit.
	title = fmt.Sprintf("NetApp holds the I/O of volume %s back: its QoS policy %s (max %s) is shared by all its LUNs", vol, pg, max)
	detail = fmt.Sprintf("QoS policy %s (max %s) sits on volume %s, so all the volume's LUNs share one limit; ONTAP delays every LUN's I/O to keep the volume under it.%s", pg, max, vol, share)
	if c := d.naCul.byVolIO[vk]; c != nil {
		title = fmt.Sprintf("LUN %s uses up the QoS limit volume %s shares (policy %s, max %s)", c.lun, vol, pg, max)
		if c.vm != "" {
			title = fmt.Sprintf("LUN %s (VM %s) uses up the QoS limit volume %s shares (policy %s, max %s)", c.lun, c.vm, vol, pg, max)
		}
		detail += fmt.Sprintf(" The limit did not change: %s, so it takes most of the shared limit and LUN %s waits behind it.", c.text(), it.Name)
		next = []string{
			fmt.Sprintf("Give %s its own QoS policy (qos policy-group create -policy-group <new> -vserver %s -max-throughput <N>iops; lun modify -vserver %s -path /vol/%s/%s -qos-policy-group <new>; ONTAP takes a LUN policy only once the volume has none) or move it to its own volume.", c.who(), svm, svm, vol, c.lun),
			fmt.Sprintf("Or raise the volume's limit: qos policy-group modify -policy-group %s -max-throughput <N>iops.", pg),
		}
		if c.vm != "" {
			next = append(next, fmt.Sprintf("Ask the owners of VM %s what started at %s.", c.vm, orStr(naClock(c.rose), "that time")))
		}
		ok = true
		return
	}
	detail += " No LUN of the volume rose past twice its normal: the volume's whole load reached the limit."
	next = []string{
		fmt.Sprintf("Raise the volume's limit to what its LUNs need (qos policy-group modify -policy-group %s -max-throughput <N>iops), or move the busiest LUN to another volume.", pg),
		"The volume page shows its IOPS against the limit and its LUNs, busiest first.",
	}
	ok = true
	return
}

func naClock(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("15:04")
}

func joinMax(xs []string, n int) string {
	if len(xs) <= n {
		return strings.Join(xs, ", ")
	}
	return strings.Join(xs[:n], ", ") + fmt.Sprintf(" and %d more", len(xs)-n)
}

// naIndirectText names the owning node's FC LIFs that are down, when they
// are why the I/O takes the partner node's paths.
func naIndirectText(d *Diagnosis, it *DiagItem) (title, detail string, next []string, ok bool) {
	if d.naCul == nil || it == nil || len(d.naCul.lifsDown) == 0 {
		return
	}
	cl, svm, _ := naItemLoc(it)
	var keys []string
	for k := range d.naCul.lifsDown {
		if strings.HasPrefix(k, cl+"/") {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return
	}
	sort.Strings(keys)
	node := strings.TrimPrefix(keys[0], cl+"/")
	lifs := d.naCul.lifsDown[keys[0]]
	var names, ports []string
	for _, l := range lifs {
		names = append(names, l.Name)
		if l.HomePort != "" {
			ports = append(ports, l.Name+" on port "+l.HomePort)
		}
	}
	title = fmt.Sprintf("NetApp I/O takes the indirect path: FC LIF%s %s of the LUN's owning node %s %s down", plural(len(names)), strings.Join(names, " and "), node, map[bool]string{true: "are", false: "is"}[len(names) > 1])
	detail = fmt.Sprintf("LIF%s %s on node %s (which owns LUN %s) %s down, so the host has only the partner node's paths (ALUA non-optimised): the I/O arrives on the partner and crosses the cluster interconnect.", plural(len(names)), strings.Join(names, ", "), node, it.Name, map[bool]string{true: "are", false: "is"}[len(names) > 1])
	if len(ports) > 0 {
		detail += " Home ports: " + strings.Join(ports, ", ") + "."
	}
	detail += " The path policy is not the problem, and the dead-path lines in the ESXi log are what the LIFs going down left behind."
	for _, l := range lifs {
		next = append(next, fmt.Sprintf("Bring LIF %s on node %s up: network interface modify -vserver %s -lif %s -status-admin up; if it stays down, check its home port %s (network fcp adapter show -node %s -adapter %s) and the cable and switch port behind it.",
			l.Name, node, orStr(l.SVM, svm), l.Name, orStr(l.HomePort, "<port>"), node, orStr(l.HomePort, "<port>")))
	}
	next = append(next, "Then rescan the host's storage from vCenter (vSphere Client: host > Configure > Storage Adapters > Rescan Storage, or PowerCLI Get-VMHostStorage -RescanAllHba) and check the paths to the owning node are Active (I/O) again.")
	ok = true
	return
}

// naMisalignedWho names the VM on the misaligned LUN whose writes rose.
func naMisalignedWho(d *Diagnosis, lun string) (string, string) {
	if d.naCul == nil || d.naCul.misVM == nil || d.naCul.misVM.lun != lun {
		return "", ""
	}
	m := d.naCul.misVM
	return fmt.Sprintf(" VM %s on the same LUN started writing far more than usual (%s write IOPS against %s normally), while this VM's own writes did not change: its new writes are the misaligned ones, and every VM on the LUN pays for the read-modify-write.", m.vm, humanNum(m.wiops), humanNum(m.wiopsN)),
		fmt.Sprintf("Align VM %s's I/O to 4 KB: its partitions must start on a 4 KB boundary (check in the guest: Windows msinfo32 partition starting offset, Linux fdisk -l start sector divisible by 8), and its app must write whole 4 KB blocks.", m.vm)
}

// naDiskOf is the busiest disk of aggregate aggr on the VM's clusters.
func (d *Diagnosis) naDiskOf(aggr string) (naDiskTop, bool) {
	if d.naCul == nil {
		return naDiskTop{}, false
	}
	for k, t := range d.naCul.disk {
		if strings.HasSuffix(k, "/"+aggr) {
			return t, true
		}
	}
	return naDiskTop{}, false
}

// naWriterWho is the write-stream culprit on node in one sentence ("" none),
// put before the LUN line of a consistency-point verdict.
func naWriterWho(d *Diagnosis, node string) string {
	if w := d.naCulFor("write MB/s", node, ""); w != nil {
		return "The node's biggest new writer: " + w.text() + ". "
	}
	return ""
}

// naWriterNext is the fix for a write stream that fills a node's NVRAM.
func naWriterNext(w *naCulprit, node string) []string {
	out := []string{fmt.Sprintf("Find what streams writes to %s: a restore, a copy or a backup landing on it. Move it out of business hours, or move LUN %s to a volume on the HA partner or another aggregate (volume move start -vserver %s -volume %s -destination-aggregate <aggr>).", w.who(), w.lun, w.svm, w.volume)}
	out = append(out, fmt.Sprintf("Or cap it: give LUN %s a QoS policy with a throughput max (qos policy-group create ... -max-throughput <N>MB/s), so it cannot fill node %s's NVRAM.", w.lun, node))
	return out
}

// naChattyWho: the LUN that floods a node's protocol CPU with commands.
func naChattyWho(d *Diagnosis, node string) string {
	if w := d.naCulFor("IOPS", node, ""); w != nil {
		return " Who sends them: " + w.text() + "."
	}
	return ""
}

func naChattyNext(d *Diagnosis, node string) []string {
	if w := d.naCulFor("IOPS", node, ""); w != nil {
		return []string{
			fmt.Sprintf("Ask the owners of %s what began sending so many small I/Os (or SCSI commands), and have the app batch them.", w.who()),
			fmt.Sprintf("Or move LUN %s off node %s: volume move start -vserver %s -volume %s -destination-aggregate <an aggregate of the HA partner>.", w.lun, node, w.svm, w.volume),
			"Keep 8 paths or fewer per LUN (Selective LUN Map, portsets).",
		}
	}
	return []string{
		"Find which hosts send the most commands (the node page lists its LUNs by IOPS); a host rescanning or a cluster doing SCSI reservations shows here.",
		"Spread LUNs to the HA partner; keep 8 paths or fewer per LUN (Selective LUN Map, portsets).",
	}
}

// naDiskLoader is the LUN that loads an aggregate's disks: the read riser for
// slow reads, else the IOPS riser, on that aggregate.
func naDiskLoader(d *Diagnosis, aggr string) *naCulprit {
	io, rd := d.naCulFor("IOPS", "", aggr), d.naCulFor("read IOPS", "", aggr)
	if rd != nil && (io == nil || d.VM.SlowRead || rd.lun == io.lun && rd.volume == io.volume) {
		return rd // a read storm: named by its reads
	}
	return io
}

// naNeighbourNext names the LUN and VM inside a noisy neighbour volume.
func naNeighbourNext(d *Diagnosis, vol string) []string {
	if d.naCul != nil {
		for _, w := range []*naCulprit{d.naCul.byIO, d.naCul.byWB, d.naCul.byRd} {
			if w != nil && w.volume == vol {
				return []string{
					fmt.Sprintf("Inside volume %s the load comes from %s. Ask its owners what started.", vol, w.text()),
					fmt.Sprintf("Cap it with its own QoS maximum (qos policy-group create -policy-group <new> -vserver %s -max-throughput <N>iops; lun modify -vserver %s -path /vol/%s/%s -qos-policy-group <new>) or move volume %s to another aggregate (volume move start).", w.svm, w.svm, vol, w.lun, vol),
				}
			}
		}
	}
	return []string{
		"Find the host or job behind volume " + vol + ": its volume page lists its LUNs and VMs, busiest first (or qos statistics volume performance show -volume " + vol + ").",
		"If it keeps happening, cap it with a QoS maximum (qos policy-group create ... -max-throughput) or move it to another aggregate (volume move start).",
	}
}

// naLunText is the LUN's line for a verdict: its read latency when the VM's
// reads are what is slow, else its write latency (c).
func naLunText(d *Diagnosis, it *DiagItem, c *Check) string {
	if r := findCheck(it, "Read latency"); r != nil && r.Now != nil && (c.Now == nil || *r.Now > *c.Now) {
		return fmt.Sprintf("LUN %s answers reads in %s and writes in %s%s. ", it.Name, msText(r.Now), msText(c.Now), againstNorm(c.Normal))
	}
	return fmt.Sprintf("LUN %s answers in %s%s. ", it.Name, msText(c.Now), againstNorm(c.Normal))
}
