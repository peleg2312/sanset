package api

// Culprit and "when" for a slow VM's verdict (docs/diagnosis.md, "Culprit").
//
// A verdict names a mechanism (back-to-back CPs, a busy node CPU, write
// pending, a busy pool, KAVG, slow drain...). When that mechanism is driven
// by load, the answer is only useful with WHO drives it: the LUN, device,
// volume or storage group whose load rose, and the VM behind it, each with
// its own number against its normal and the time it rose. diagCulprit finds
// that from stored series only (no source call):
//   - the neighbours "Who is hurting it" ranked by IOPS and MB/s on the
//     right scope (contention.go: LUN siblings and the node's LUNs for ONTAP,
//     the array's groups for PowerMax, the pool's volumes for PowerFlex);
//   - the VMs on the VM's own LUN, storage group or volume (its "drivers")
//     when the object's own load rose;
//   - the VMs on its host and datastore (What changed, vmrises.go) for host
//     and fabric causes (KAVG, slow drain, a busy uplink), burst peaks too.
// It then puts the culprit in the verdict (Title, Detail, Evidence, the first
// Next step), says when the VM's latency rose and when the cause row of What
// changed did (Verdict.Began, Verdict.When), fills the cause's Timing when
// the ranking had none, and writes the "Who is hurting" line so it never
// contradicts the verdict.
//
// For platform agents (non-load causes: a failed SDS, a slow disk, a LIF
// down, a zone change): set the culprit yourself while building the verdict
// with
//
//	setCulprit(&v, Culprit{Kind: "sds", Name: "sds-01", Metric: "state", Detail: "disconnected", Since: at})
//
// It fills Culprit.Text when empty ("SDS sds-01: disconnected since 19:50").
// diagCulprit then leaves the culprit as it is and only adds the timing.
// Never name a culprit without its own number or state, and never a herring
// that is usual at this hour. Detective games hide Culprit and When
// (blinded, gameday_routes.go) with the rest of the verdict.

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Culprit is who drives the cause.
type Culprit struct {
	Kind   string // vm | na-lun | na-volume | sg | pmax-device | pf-volume | sds | disk | port | lif | zone ...
	Name   string // the object's name as pages show it
	Link   string `json:",omitempty"`
	Object string `json:",omitempty"` // for a VM: its LUN, device or volume in the scope ("LUN ds_na_08")
	VM     string `json:",omitempty"` // the VM behind an object (vc/name shown as name)
	VMLink string `json:",omitempty"`
	Shared string `json:",omitempty"` // what it shares with the slow VM ("node ntap-01-02", "host esx-r12-16")
	Metric string // IOPS | MB/s | IOPS peak | state ...
	Now    float64
	Normal float64
	Detail string `json:",omitempty"` // a state for a non-load culprit ("disconnected")
	Since  int64  `json:",omitempty"` // when it rose or changed (unix)
	Text   string // one line for people
	vc     string // a VM culprit's vCenter
}

// setCulprit names the culprit of a verdict (see the top of this file).
func setCulprit(v *Verdict, c Culprit) {
	if c.Text == "" {
		c.Text = culpritText(c)
	}
	v.Culprit = &c
}

// culpritText: "VM na-sql-134 on LUN ds_na_08: 44.2k IOPS, ×68 its normal 650, since 19:52".
func culpritText(c Culprit) string {
	who := c.Name
	switch {
	case c.Kind == "vm" && c.Object != "":
		who = "VM " + c.Name + " on " + c.Object
	case c.Kind == "vm":
		who = "VM " + c.Name
	case c.VM != "":
		who = kindWord(c.Kind) + c.Name + " (VM " + c.VM + ")"
	default:
		who = kindWord(c.Kind) + c.Name
	}
	var num string
	switch {
	case c.Detail != "":
		num = c.Detail
	case c.Normal > 0:
		num = fmt.Sprintf("%s %s, %s its normal %s", kNum(c.Now), c.Metric, ratioText(c.Now/c.Normal), kNum(c.Normal))
	case c.Now > 0:
		num = fmt.Sprintf("%s %s, from about nothing", kNum(c.Now), c.Metric)
	}
	if c.Since > 0 {
		num += " since " + hhmm(c.Since)
	}
	if num == "" {
		return who
	}
	return who + ": " + num
}

func kindWord(k string) string {
	switch k {
	case "na-lun":
		return "LUN "
	case "na-volume", "pf-volume":
		return "volume "
	case "sg":
		return "storage group "
	case "pmax-device":
		return "device "
	case "sds":
		return "SDS "
	case "disk":
		return "disk "
	case "port":
		return "port "
	case "lif":
		return "LIF "
	case "zone":
		return "zone "
	}
	return ""
}

func hhmm(unix int64) string { return time.Unix(unix, 0).Format("15:04") }

// culpritScope: how a load-driven cause is driven. "host": the VMs on its
// host and datastore (KAVG, ESXi queues, slow drain, a busy uplink or
// member); "own": the VMs on its own LUN, group or volume first; "array":
// the neighbours sharing the node, aggregate, pool or front end first.
// Causes not listed are not load (a fault, a setting, space): no load culprit.
var culpritScope = map[string]string{
	"host-kavg": "host", "host-queue": "host", "host-lun-qdepth": "host", "host-over-group": "host", "host-wide": "host",
	"host-queue-full": "host", "fab-slow-drain-host": "host", "fab-rxwait-host": "host", "fab-overload": "host",
	"fab-noisy-neighbour": "host", "fi-uplink-busy": "host", "fi-pc-imbalance": "host",

	"na-misaligned": "own", "na-lun-load": "own", "na-lun": "own",
	"pmax-group-load": "own", "pmax-hot-device": "own", "pmax-io-limit": "own", "pmax-read-miss": "own",
	"pmax-group": "own", "pmax-sg-write-pending": "own", "pmax-few-devices": "own", "pf-volume": "own",

	"na-neighbour": "array", "na-disks-busy": "array", "na-aggr": "array", "na-back-to-back-cp": "array",
	"na-cp-deferred-b2b": "array", "na-cp-nvlog-full": "array", "na-cp-time": "array", "na-suspend": "array",
	"na-nvlog": "array", "na-cpu-protocol": "array", "na-node": "array", "na-frontend": "array", "na-throttle": "array",
	"pmax-fe-director": "array", "pmax-fe-port": "array", "pmax-fe-queue": "array", "pmax-be-director": "array",
	"pmax-drives": "array", "pmax-pool": "array", "pmax-write-pending": "array", "pmax-wp-limit": "array",
	"pmax-xcopy": "array", "pmax-compression": "array", "pmax-srdfa-pacing": "array", "pf-pool-load": "array",
}

// stepsOnlyKey marks a diagnosis built for its steps alone (cachedDiagnosisOpt).
type stepsOnlyKey struct{}

// culpritWindow: the culprit's rise is read over the same hours as What changed.
const culpritWindow = 3 * time.Hour

// startCulpritRises reads What changed for a slow VM while the rest of the
// diagnosis runs (its own 15 s budget: it is the slowest read of the page).
func (s *Server) startCulpritRises(ctx context.Context, t *topology.Snapshot, d *Diagnosis, vm *topology.VMDetail) {
	if !d.VM.Slow || t == nil || vm == nil || s.Metrics == nil || ctx.Value(stepsOnlyKey{}) != nil {
		return
	}
	ch := make(chan *VMRises, 1)
	d.culpritRises = ch
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	go func() {
		defer cancel()
		ch <- s.loadVMRises(cctx, t, vm, culpritWindow)
	}()
}

// diagCulprit: see the top of this file.
func (s *Server) diagCulprit(ctx context.Context, t *topology.Snapshot, d *Diagnosis, vm *topology.VMDetail) {
	v := &d.Verdict
	if !d.VM.Slow || v.State != "cause" || t == nil || vm == nil || s.Metrics == nil || d.culpritRises == nil {
		if d.culpritRises != nil {
			<-d.culpritRises // the snapshot stays held until it is done
		}
		s.contentionLine(d, nil)
		agreeContention(d, nil)
		return
	}
	rz := <-d.culpritRises
	// Its own budget: the checks above may have used most of the diagnosis's.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	v.Began = rz.Began
	scope := culpritScope[v.Case]
	var drivers []Culprit
	if v.Culprit == nil && scope != "" {
		var cs []Culprit
		host := hostRisers(rz, vm.Name, v.Began)
		cont := s.contentionCulprits(ctx, t, d, v.Began)
		if scope == "own" || d.Contention != nil && d.Contention.Verdict == "self" {
			drivers = s.ownDrivers(ctx, t, vm, v.Began)
		}
		switch scope {
		case "host":
			cs = slices.Concat(host, drivers, cont)
		case "own":
			cs = slices.Concat(drivers, cont, host)
		default:
			cs = slices.Concat(cont, drivers, host)
		}
		cs = slices.DeleteFunc(cs, func(c Culprit) bool { return usualHere(rz, c) })
		if len(cs) > 0 {
			c := cs[0]
			c.Text = culpritText(c)
			v.Culprit = &c
			applyCulprit(v, c, vm.Name)
		}
	}
	if v.Culprit == nil {
		sdsCulprit(v, rz)
	}
	if v.Culprit == nil && scope == "" {
		stateCulprit(v, rz)
	}
	s.contentionLine(d, drivers)
	agreeContention(d, drivers)
	oneOnset(v)
	when := whenText(rz, v)
	if when != "" {
		v.When = when
		v.Detail = strings.TrimSpace(v.Detail + " " + when)
	}
	_, at := causeRow(rz, v)
	fillCauseTiming(v, at)
}

// applyCulprit names the culprit in the title, detail, evidence and first step.
func applyCulprit(v *Verdict, c Culprit, victim string) {
	who := c.Name
	switch {
	case c.Kind == "vm" && c.Name == victim:
		who = "its own load (VM " + c.Name + ")"
	case c.Kind == "vm" && c.Object != "":
		who = "VM " + c.Name + " on " + c.Object
	case c.Kind == "vm":
		who = "VM " + c.Name
	case c.VM != "":
		who = kindWord(c.Kind) + c.Name + " (VM " + c.VM + ")"
	default:
		who = kindWord(c.Kind) + c.Name
	}
	r := ""
	if c.Normal > 0 {
		r = ", " + ratioText(c.Now/c.Normal) + " " + c.Metric
	}
	if !strings.Contains(v.Title, c.Name) || c.VM != "" && !strings.Contains(v.Title, c.VM) {
		v.Title = strings.TrimSuffix(v.Title, ".") + "; driven by " + who + r
	}
	v.Detail = strings.TrimSpace(v.Detail + " Driven by " + c.Text + ".")
	v.Evidence = append([]string{"Culprit: " + c.Text}, v.Evidence...)
	v.Next = append([]string{culpritStep(v.Case, c, victim)}, v.Next...)
}

// culpritStep: the first thing to do, naming the culprit and its numbers.
func culpritStep(cs string, c Culprit, victim string) string {
	num := culpritText(c)
	if i := strings.Index(num, ": "); i >= 0 {
		num = num[i+2:]
	}
	vmName, obj := c.VM, kindWord(c.Kind)+c.Name
	if c.Kind == "vm" {
		vmName, obj = c.Name, c.Object
	}
	if cs == "na-misaligned" && vmName != "" { // its writes are crooked, not too many: align them
		return fmt.Sprintf("Align the partitions of VM %s (%s): its new writes start off ONTAP's 4 KB blocks. In the guest, "+
			"rebuild the disk with a 1 MB aligned partition (or move the app to a new aligned virtual disk); check that the LUN's ostype matches (lun show -fields ostype).", vmName, num)
	}
	if vmName == victim {
		return fmt.Sprintf("Its own load rose (%s): ask the owner of %s what started then (a job, a backup, a batch); "+
			"run it later or cap it (vCenter: Edit Settings > the disk > Limit - IOPs), or give it its own LUN or path.", num, victim)
	}
	plat := ""
	switch {
	case strings.HasPrefix(cs, "na-") && obj != "":
		plat = fmt.Sprintf(", or cap %s on the array with its own QoS policy (qos policy-group create -max-throughput; lun modify -qos-policy-group)", strings.TrimPrefix(obj, "LUN "))
		if strings.HasPrefix(cs, "na-cpu") || strings.HasPrefix(cs, "na-cp") || cs == "na-back-to-back-cp" || cs == "na-suspend" || cs == "na-node" {
			plat += " or move it to the HA partner node"
		}
	case strings.HasPrefix(cs, "pmax-") && c.Kind == "sg":
		sg, _, _ := strings.Cut(c.Name, " on ")
		plat = fmt.Sprintf(", or set a host I/O limit on storage group %s (Unisphere) so it cannot take the whole array", sg)
	case strings.HasPrefix(cs, "pmax-") && obj != "":
		plat = fmt.Sprintf(", or move %s to its own storage group with a host I/O limit (Unisphere)", obj)
	case strings.HasPrefix(cs, "pf-") && obj != "":
		plat = fmt.Sprintf(", or set an IOPS and bandwidth limit on %s for its SDCs (PowerFlex Manager)", obj)
	case strings.HasPrefix(cs, "host-") || strings.HasPrefix(cs, "fab-") || strings.HasPrefix(cs, "fi-"):
		plat = ", or vMotion it to a host on other HBAs and links"
	}
	if vmName != "" {
		on := ""
		if obj != "" {
			on = " (" + obj + ")"
		}
		return fmt.Sprintf("Limit or move VM %s%s: %s. Ask its owner what started then; meanwhile cap it in vCenter (Edit Settings > the disk > Limit - IOPs) or Storage vMotion it elsewhere%s.",
			vmName, on, num, plat)
	}
	return fmt.Sprintf("Find who drives %s%s (%s): the VMs or hosts on it, then limit or move that load%s.", kindWord(c.Kind), c.Name, num, plat)
}

// hostRisers: the VMs on the host or datastore whose load rose with the VM's
// latency (What changed rows), not usual at this hour, biggest first.
func hostRisers(rz *VMRises, victim string, began int64) []Culprit {
	type row struct {
		c     Culprit
		ratio float64
	}
	var rs []row
	for _, ch := range rz.Changes {
		if ch.Kind != "neighbour" && ch.Kind != "load" || ch.VM == "" || ch.IsUsual || !nearBegan(ch.Since, began) {
			continue
		}
		if ch.Now <= ch.Normal {
			continue // a fall (an IOPS limit) is not a load culprit
		}
		shared := "host " + rz.Host
		c := Culprit{Kind: "vm", Name: ch.VM, VMLink: vmHref(ch.VC, ch.VM), Link: vmHref(ch.VC, ch.VM), Shared: shared,
			Metric: ch.What, Now: ch.Now, Normal: ch.Normal, Since: ch.Since}
		ratio := ch.Now / math.Max(ch.Normal, 1)
		if ch.VM == victim {
			ratio /= 2 // a neighbour that rose as much is the likelier cause
		}
		rs = append(rs, row{c, ratio})
	}
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].ratio > rs[j].ratio })
	out := make([]Culprit, 0, len(rs))
	seen := map[string]bool{}
	for _, r := range rs {
		if !seen[r.c.Name] {
			seen[r.c.Name] = true
			out = append(out, r.c)
		}
	}
	return out
}

// nearBegan: a rise counts for the latency that began at began when it
// started at most 45 minutes before it or one 5-minute sample after it. A
// herring that began hours earlier does not, nor one that rose 10 minutes
// after the latency (a second change or a side effect, never its cause).
func nearBegan(since, began int64) bool {
	if began == 0 || since == 0 {
		return true
	}
	return since >= began-45*60 && since <= began+5*60
}

// contentionCulprits: the neighbours "Who is hurting it" found, with the VM
// behind each.
func (s *Server) contentionCulprits(ctx context.Context, t *topology.Snapshot, d *Diagnosis, began int64) []Culprit {
	r := d.Contention
	if r == nil || r.Verdict != "contention" {
		return nil
	}
	var out []Culprit
	for _, x := range r.Suspects {
		if x.Rise < 1.5 || !x.First && x.LeadMin < -10 {
			continue
		}
		var since int64
		if x.ChangedAt != nil {
			since = x.ChangedAt.Unix()
		}
		if !nearBegan(since, began) || !onCauseScope(d.Verdict.Case, x.Shared) {
			continue
		}
		c := Culprit{Kind: x.Kind, Name: x.Name, Link: x.Link, Shared: x.Shared, Metric: cmpOr(x.Unit, "IOPS"), Now: x.After, Normal: x.Before, Since: since}
		if x.Kind == "vm" {
			c.VMLink = x.Link
		}
		if x.Kind == "na-lun" { // svm/volume/lun: named by the LUN, its volume in Shared
			c.Name = cmpOr(x.Key, x.Name)[strings.LastIndex(cmpOr(x.Key, x.Name), "/")+1:]
		}
		if naas, label := s.suspectDevices(ctx, t, r, x); len(naas) > 0 {
			if top := s.topRiser(ctx, t, naas, began); top != nil {
				c.VM, c.VMLink = top.Name, top.Link
				if x.Kind == "sg" && top.Object != "" {
					c.Name = x.Name + ", " + top.Object
				}
			}
			_ = label
		}
		out = append(out, c)
		if len(out) >= 3 {
			break
		}
	}
	return out
}

// onCauseScope: whether a neighbour sharing shared ("volume vol_x",
// "aggregate aggr1_01", "node ntap-01-02", "PowerFlex pool SP_1", a
// director) can drive the cause. A QoS throttle is driven only by what
// shares its policy (the LUNs of the same volume); a busy aggregate or its
// disks only by the volumes on that aggregate; a node's CPU, NVRAM or
// consistency points by anything on the node. Other causes keep every
// neighbour the contention check compared.
func onCauseScope(cs, shared string) bool {
	switch cs {
	case "na-throttle", "na-lun", "na-lun-load", "na-misaligned":
		return strings.HasPrefix(shared, "volume ")
	case "na-aggr", "na-disks-busy", "na-neighbour":
		return strings.HasPrefix(shared, "volume ") || strings.HasPrefix(shared, "aggregate ")
	}
	return true
}

// agreeContention: the diagnosis's copy of "Who is hurting it" (shown on
// the VM page under the verdict) says what the verdict says. The shared
// answer from /api/contention is cached and served as is elsewhere: this
// edits a copy. When the verdict's cause is not load, a neighbour that rose
// is "a second change, not the cause" and "nobody rose" is "fits the cause
// above", never "look at the array itself or the fabric"; when its own LUN's
// load rose because of another VM, that VM is named instead of "look at what
// it runs".
func agreeContention(d *Diagnosis, drivers []Culprit) {
	r := d.Contention
	v := &d.Verdict
	if r == nil || v.State != "cause" || r.Verdict == "steady" || r.Verdict == "nodata" {
		return
	}
	cp := *r
	cp.Suspects = slices.Clone(r.Suspects)
	load := culpritScope[v.Case] != ""
	cause := strings.TrimSuffix(v.Title, ".")
	if i := strings.Index(cause, "; driven by"); i > 0 {
		cause = cause[:i]
	}
	rose := strings.SplitN(r.Detail, ";", 2)[0]
	rose = strings.SplitN(rose, ". ", 2)[0]
	rose = strings.TrimSuffix(strings.TrimSpace(rose), ".")
	if rose != "" {
		rose += ". "
	}
	other := func() *Culprit {
		for i := range drivers {
			if drivers[i].Name != d.Name {
				return &drivers[i]
			}
		}
		if c := v.Culprit; c != nil && (c.Kind == "vm" && c.Name != d.Name || c.VM != "" && c.VM != d.Name) {
			return c
		}
		return nil
	}
	switch r.Verdict {
	case "self":
		if c := other(); c != nil {
			name, on := c.Name, c.Object
			if c.Kind != "vm" {
				name, on = c.VM, kindWord(c.Kind)+c.Name
			}
			if on != "" {
				on = " (" + on + ")"
			}
			num := culpritText(*c)
			num = num[strings.Index(num, ": ")+2:]
			cp.Title = "Not its own VM: VM " + name + " drives the load it shares"
			cp.Detail = rose + "The load on its LUN, group or volume rose with its latency, and VM " + name + on + " drives the rise: " + num + ". Look at " + name + ", not at what " + d.Name + " runs."
		} else if !load {
			cp.Title = "Its own load rose too, but the cause is above"
			cp.Detail = rose + "Its own load rose with it, which makes the cause above hurt more; it is not the cause: " + cause + "."
		}
	case "contention":
		if !load || v.Culprit == nil || !strings.Contains(cp.Suspects[0].Name, strings.SplitN(v.Culprit.Name, ",", 2)[0]) && !onCauseScope(v.Case, cp.Suspects[0].Shared) {
			top := cp.Suspects[0]
			cp.Verdict = "unclear"
			cp.Title = "Not a neighbour: " + top.Name + " also rose, but it is not the cause"
			cp.Detail = rose + top.Name + " (shares " + top.Shared + ") rose " + riseText(top.Rise) + unitOfRise(top) +
				"; the cause above is " + cause + ", so this is a second change to check, not the cause."
		}
	case "unclear":
		if strings.HasPrefix(r.Title, "Not a neighbour") {
			return
		}
		cp.Title = "No neighbour: its own host I/O and its neighbours' stayed flat"
		cp.Detail = rose + "Its own host I/O is flat and nothing sharing its front end, pool or node rose with it before it slowed. That fits the cause above: " + cause + "."
		if load && v.Culprit != nil {
			cp.Title = "Its neighbours stayed flat: the culprit is named above"
			cp.Detail = rose + "No object sharing its front end, pool or node rose with it in this check; the verdict names who drives the cause: " + v.Culprit.Text + "."
		}
	}
	d.Contention = &cp
}

// suspectDevices: the devices (NAAs) behind a suspect volume, LUN or group.
func (s *Server) suspectDevices(ctx context.Context, t *topology.Snapshot, r *contentionResp, x ContSuspect) ([]string, string) {
	key := cmpOr(x.Key, x.Name)
	switch x.Kind {
	case "na-lun", "na-volume":
		parts := strings.Split(key, "/")
		if len(parts) < 2 || r.Cluster == "" {
			return nil, ""
		}
		luns, err := naVolumeLUNs(ctx, t, r.Cluster, parts[0], parts[1])
		if err != nil {
			return nil, ""
		}
		var naas []string
		for _, l := range luns {
			if l.NAA != "" && (len(parts) < 3 || l.Name == parts[2]) {
				naas = append(naas, l.NAA)
			}
		}
		return naas, ""
	case "sg":
		sg, arr, ok := strings.Cut(key, " on ")
		if !ok {
			return nil, ""
		}
		gd, err := t.GroupDevices(ctx, []topology.GroupKey{{Array: arr, Group: sg}}, 400)
		if err != nil {
			return nil, ""
		}
		var naas []string
		for _, ds := range gd {
			for _, dv := range ds {
				if dv.NAA != "" {
					naas = append(naas, dv.NAA)
				}
			}
		}
		return naas, ""
	case "pf-volume":
		vols, err := t.PflexVols(ctx)
		if err != nil {
			return nil, ""
		}
		if pv := vols[r.System+"/"+key]; pv != nil && pv.NAA != "" {
			return []string{pv.NAA}, ""
		}
	}
	return nil, ""
}

// ownDrivers: the VMs on the VM's own LUNs, storage groups or PowerFlex
// volumes whose load rose with its latency (the VM itself included: then
// it is truly its own load).
func (s *Server) ownDrivers(ctx context.Context, t *topology.Snapshot, vm *topology.VMDetail, began int64) []Culprit {
	var naas []string
	seenSG := map[topology.GroupKey]bool{}
	for _, dv := range vmDevices(vm, 8) {
		naas = append(naas, dv[0])
		ld, err := t.LUN(ctx, dv[0])
		if err != nil || ld == nil || ld.PowerMax == nil {
			continue
		}
		for _, sg := range ld.PowerMax.StorageGroups {
			k := topology.GroupKey{Array: ld.PowerMax.Array, Group: sg}
			if seenSG[k] {
				continue
			}
			seenSG[k] = true
			if gd, err := t.GroupDevices(ctx, []topology.GroupKey{k}, 400); err == nil {
				for _, d := range gd[k] {
					if d.NAA != "" {
						naas = append(naas, d.NAA)
					}
				}
			}
		}
	}
	slices.Sort(naas)
	naas = slices.Compact(naas)
	top := s.risers(ctx, t, naas, began)
	return top
}

// topRiser: the VM on the devices whose load rose most, or nil.
func (s *Server) topRiser(ctx context.Context, t *topology.Snapshot, naas []string, began int64) *Culprit {
	if r := s.risers(ctx, t, naas, began); len(r) > 0 {
		return &r[0]
	}
	return nil
}

// risers ranks the VMs on the devices by how far their IOPS, MB/s or IOPS
// peak rose over their normal, for rises near began. Each comes with its
// device on the scope ("LUN ds_na_08", "device 0223A", "volume vol_ds_pf_13").
func (s *Server) risers(ctx context.Context, t *topology.Snapshot, naas []string, began int64) []Culprit {
	if len(naas) == 0 {
		return nil
	}
	vms, err := vmsOnDevices(ctx, t, naas)
	if err != nil || len(vms) == 0 {
		return nil
	}
	if len(vms) > vmRisesNeighbours {
		vms = vms[:vmRisesNeighbours]
	}
	vcs, names := map[string]bool{}, map[string]bool{}
	want := map[string]objVM{}
	for _, v := range vms {
		vcs[v.VC], names[v.Name] = true, true
		want[v.VC+"/"+v.Name] = v
	}
	step := 5 * time.Minute
	end := portHistEnd(evalAt(ctx), step)
	start := end.Add(-culpritWindow)
	sel := "{vc=~" + metricRE(keysOf(vcs)) + ",vm=~" + metricRE(keysOf(names)) + "}"
	win := fmt.Sprintf("[%ds]", int(step.Seconds()))
	read := func(metric string) map[string]map[float64]float64 {
		ser, err := s.Metrics.QueryRange(ctx, "max by (vc, vm) (avg_over_time("+metric+sel+win+"))", start, end, step)
		if err != nil {
			return nil
		}
		out := map[string]map[float64]float64{}
		for _, x := range ser {
			k := x.Labels["vc"] + "/" + x.Labels["vm"]
			if out[k] == nil {
				out[k] = map[float64]float64{}
			}
			for _, p := range x.Points {
				out[k][p[0]] = math.Max(out[k][p[0]], p[1])
			}
		}
		return out
	}
	var ri, wi, rk, wk, rp, wp map[string]map[float64]float64
	parallel(
		func() { ri = read("sanset_vm_read_iops") }, func() { wi = read("sanset_vm_write_iops") },
		func() { rk = read("sanset_vm_read_kbps") }, func() { wk = read("sanset_vm_write_kbps") },
		func() { rp = read("sanset_vm_read_iops_peak") }, func() { wp = read("sanset_vm_write_iops_peak") })
	pts := func(a, b map[float64]float64, scale float64) [][2]float64 {
		m := map[float64]float64{}
		for _, x := range []map[float64]float64{a, b} {
			for k, v := range x {
				m[k] += v * scale
			}
		}
		out := make([][2]float64, 0, len(m))
		for k, v := range m {
			out = append(out, [2]float64{k, v})
		}
		slices.SortFunc(out, func(x, y [2]float64) int { return int(x[0] - y[0]) })
		return out
	}
	type row struct {
		c     Culprit
		ratio float64
	}
	var rows []row
	for k, v := range want {
		best := row{}
		for _, m := range []struct {
			what  string
			p     [][2]float64
			floor float64
		}{{"IOPS", pts(ri[k], wi[k], 1), 500}, {"MB/s", pts(rk[k], wk[k], 1.0/1024), 20}, {"IOPS peak", pts(rp[k], wp[k], 1), 5000}} {
			since, normal, now, ok := riseOf(m.p, m.floor)
			if !ok || !nearBegan(since, began) {
				continue
			}
			ratio := now / math.Max(normal, 1)
			if m.what == "IOPS peak" {
				ratio /= 2 // a peak counts when it rose far more than the average did
			}
			if ratio > best.ratio {
				best = row{Culprit{Kind: "vm", Name: v.Name, Link: vmHref(v.VC, v.Name), VMLink: vmHref(v.VC, v.Name),
					Metric: m.what, Now: round2(now), Normal: normal, Since: since, vc: v.VC}, ratio}
			}
		}
		if best.ratio > 0 {
			rows = append(rows, best)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].ratio != rows[j].ratio {
			return rows[i].ratio > rows[j].ratio
		}
		return rows[i].c.Name < rows[j].c.Name
	})
	out := make([]Culprit, 0, min(3, len(rows)))
	for _, r := range rows[:min(3, len(rows))] {
		c := r.c
		c.Object, c.Shared = s.objectOn(ctx, t, want[c.vc+"/"+c.Name], naas), "the same LUN, group or volume"
		out = append(out, c)
	}
	return out
}

// objectOn: the VM's device among naas, as pages name it.
func (s *Server) objectOn(ctx context.Context, t *topology.Snapshot, v objVM, naas []string) string {
	if v.Name == "" {
		return ""
	}
	d, err := t.VM(ctx, v.VC, v.Name)
	if err != nil || d == nil {
		return ""
	}
	for _, dv := range vmDevices(d, 16) {
		if !slices.Contains(naas, strings.ToLower(dv[0])) && !slices.Contains(naas, dv[0]) {
			continue
		}
		ld, err := t.LUN(ctx, dv[0])
		if err != nil || ld == nil {
			continue
		}
		switch {
		case ld.NetApp != nil:
			return "LUN " + ld.NetApp.LUN
		case ld.PowerMax != nil:
			return "device " + ld.PowerMax.Device
		case ld.PowerFlex != nil:
			return "volume " + ld.PowerFlex.Name
		}
		if dv[1] != "" && dv[1] != "RDM" {
			return "datastore " + dv[1]
		}
	}
	return ""
}

// contentionLine writes "Who is hurting it" in Also so it agrees with the
// verdict: the neighbour or the VM on the object that rose, with numbers;
// nothing when the verdict names a cause that is not load and no neighbour
// rose (the old "look at the array itself or the fabric" sent people away
// from a cause SANset had found).
func (s *Server) contentionLine(d *Diagnosis, drivers []Culprit) {
	r := d.Contention
	if r == nil || r.Verdict == "steady" || r.Verdict == "nodata" {
		return
	}
	v := &d.Verdict
	load := culpritScope[v.Case] != ""
	head := "Who is hurting " + r.Object + ": "
	switch r.Verdict {
	case "self":
		for _, c := range drivers {
			if c.Name != d.Name {
				on := ""
				if c.Object != "" {
					on = " (" + c.Object + ")"
				}
				num := culpritText(c)
				num = num[strings.Index(num, ": ")+2:]
				v.Also = append(v.Also, head+"its load rose with its latency, and VM "+c.Name+on+" drives the rise: "+num+". Not its own VM: look at "+c.Name+".")
				return
			}
		}
		if !load {
			v.Also = append(v.Also, head+"its own load rose with its latency, which makes the cause above hurt more; it is not the cause. "+strings.SplitN(r.Detail, ";", 2)[0]+".")
			return
		}
		v.Also = append(v.Also, head+r.Title+". "+r.Detail)
	case "contention":
		top := r.Suspects[0]
		line := head + r.Title + ". " + r.Detail
		if c := v.Culprit; c != nil && c.VM != "" && strings.Contains(top.Name, strings.SplitN(c.Name, ",", 2)[0]) {
			line += " The VM behind it: " + c.VM + "."
		} else if top.TopVM != "" {
			line += " The busiest VM on it: " + top.TopVM + "."
		}
		if !load || !onCauseScope(v.Case, top.Shared) {
			line = head + top.Name + " (shares " + top.Shared + ") also rose " + riseText(top.Rise) + unitOfRise(top) +
				"; the cause above is not load, so this is a second change to check, not the cause."
		}
		v.Also = append(v.Also, line)
	case "unclear":
		if strings.HasPrefix(r.Title, "Not a neighbour") { // a QoS limit (naQoSContention): its own answer
			if v.Culprit == nil {
				v.Also = append(v.Also, head+r.Title+". "+r.Detail)
			}
			return
		}
		if load && v.Culprit == nil {
			v.Also = append(v.Also, head+"no neighbour sharing its node, pool or front end rose with it, and its own host I/O is flat. "+
				strings.TrimSuffix(strings.SplitN(r.Detail, ". ", 2)[0], ".")+".")
		}
	}
}

// whenText: "Began at 19:55 (the VM's latency rose from 1.1 to 12 ms); the
// cause, QoS policy on volume vol_x, changed at 19:50 (5 min before)."
func whenText(rz *VMRises, v *Verdict) string {
	if rz == nil || rz.Began == 0 {
		return ""
	}
	out := "Began at " + hhmm(rz.Began)
	for _, c := range rz.Changes {
		if c.Kind == "latency" {
			out += fmt.Sprintf(" (the VM's latency rose from %s to %s ms)", cfgNum(c.Normal), cfgNum(c.Now))
			break
		}
	}
	what, at := causeRow(rz, v)
	if what == "" {
		return out + "."
	}
	if at == 0 { // a state with no history: no lead to tell
		return out + "; " + what + "."
	}
	return out + "; " + what + " " + leadText(at, rz.Began) + "."
}

// causeRow: the row of What changed that the cause began with: the culprit's
// rise, else a setting someone changed near the start, else the first row
// (not usual at this hour, not the latency itself) that rose before or with it.
func causeRow(rz *VMRises, v *Verdict) (string, int64) {
	if c := v.Culprit; c != nil && c.Since > 0 {
		if c.Detail != "" { // a state, not a load
			return "the culprit (" + c.Text + ") changed", c.Since
		}
		return "the culprit rose at " + hhmm(c.Since), c.Since
	}
	// A state the verdict names that was already there when its history
	// starts (a snapshot for days, a full datastore, an SDC with no state
	// history): say so, never a change at the minute history begins.
	for _, c := range rz.Changes {
		if !c.NoHistory {
			continue
		}
		key := strings.Fields(strings.SplitN(c.Object, " (", 2)[0])
		if len(key) == 0 || !strings.Contains(v.Title+" "+v.Detail, key[min(1, len(key)-1)]) {
			continue
		}
		name := c.What
		if i := strings.Index(name, " (already"); i > 0 {
			name = name[:i]
		}
		obj := strings.SplitN(c.Object, " (", 2)[0]
		what := c.Object + " " + name
		if strings.HasPrefix(name, obj) {
			what = name
		}
		if c.After != "" {
			what += ": " + c.After
		} else {
			what += fmt.Sprintf(" %s (already so when its history starts at %s, so when it began is not known)", cfgNum(c.Now), hhmm(c.Since))
		}
		return "what is wrong: " + what, 0
	}
	var best *LoadChange
	for i := range rz.Changes {
		c := &rz.Changes[i]
		if c.Kind != "config" || c.NoHistory || !nearBegan(c.Since, rz.Began) {
			continue
		}
		if best == nil || c.Since > best.Since && c.Since <= rz.Began+5*60 {
			best = c
		}
	}
	if best != nil {
		what := strings.TrimSpace(best.What + " on " + best.Object)
		if best.Object == "" {
			what = best.What
		}
		switch {
		case best.Before == "" && best.After != "": // an event: its text says what happened
			what = best.After
		case best.Before != "" || best.After != "":
			what += " " + best.Before + " -> " + cmpOr(best.After, "?")
		}
		return "what changed: " + what + " at " + hhmm(best.Since), best.Since
	}
	for i := range rz.Changes {
		c := &rz.Changes[i]
		if c.Kind == "latency" || c.Kind == "load" || c.Kind == "neighbour" || c.IsUsual || c.NoHistory || c.Since > rz.Began+5*60 || !nearBegan(c.Since, rz.Began) ||
			strings.Contains(c.What, "latency") || c.Kind == "host" && strings.HasPrefix(c.What, "outstanding") { // symptoms, not causes
			continue
		}
		if best != nil && c.Kind != "array" && best.Kind == "array" { // the array's own change before a host symptom
			continue
		}
		if best == nil || c.Since < best.Since {
			best = c
		}
	}
	if best == nil {
		return "", 0
	}
	what := best.What
	if best.Object != "" && !strings.Contains(what, best.Object) {
		what = best.Object + " " + what
	}
	return fmt.Sprintf("%s rose to %s (normally %s) at %s", what, cfgNum(best.Now), cfgNum(best.Normal), hhmm(best.Since)), best.Since
}

func leadText(at, began int64) string {
	switch d := (began - at) / 60; {
	case d >= 3:
		return fmt.Sprintf("(%d min before)", d)
	case d <= -3:
		return fmt.Sprintf("(%d min after)", -d)
	}
	return "(with it)"
}

// fillCauseTiming: the cause's hypothesis says when it rose against the VM's
// latency when the ranking had no history for it but the culprit or the
// cause row does.
func fillCauseTiming(v *Verdict, at int64) {
	if v.Began == 0 || len(v.Hypotheses) == 0 || at == 0 {
		return
	}
	who := "its culprit"
	if v.Culprit == nil || v.Culprit.Since != at {
		who = "the change it began with"
	}
	for i := range v.Hypotheses {
		h := &v.Hypotheses[i]
		if h.Case != v.Case || h.Timing != "" && h.Timing != "no timing data" {
			continue
		}
		switch d := (v.Began - at) / 60; {
		case d >= 3:
			h.Timing = fmt.Sprintf("%s rose %d min before the VM's latency", who, d)
		case d <= -3:
			h.Timing = fmt.Sprintf("%s rose %d min after the VM's latency", who, -d)
		default:
			h.Timing = who + " rose with the VM's latency"
		}
	}
	v.Missing = slices.DeleteFunc(v.Missing, func(m string) bool {
		return strings.HasPrefix(m, "Which rose first: no history for "+v.Case+",")
	})
}

// sdsCulprit: a PowerFlex rebuild or degraded pool whose What changed has an
// SDS that turned to a bad state near the start names that SDS (the live
// sanset_powerflex_sds_state, vmrises_scope.go).
func sdsCulprit(v *Verdict, rz *VMRises) {
	if v.Case != "pf-rebuild" && v.Case != "pf-degraded" || rz == nil {
		return
	}
	for _, ch := range rz.Changes {
		if ch.Kind != "config" || ch.What != "SDS state" || ch.After == "" {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(ch.Object, "SDS "), " (")
		setCulprit(v, Culprit{Kind: "sds", Name: name, Metric: "state", Detail: ch.After, Since: ch.Since})
		c := v.Culprit
		if !strings.Contains(v.Title, "SDS "+name) { // a verdict that names it already keeps one mention
			v.Title = strings.TrimSuffix(v.Title, ".") + "; SDS " + name + " is " + strings.ToLower(ch.After)
		}
		v.Detail = strings.TrimSpace(v.Detail + " SDS " + name + " turned " + ch.After + " at " + hhmm(ch.Since) + ".")
		v.Evidence = append([]string{"Culprit: " + c.Text}, v.Evidence...)
		if len(v.Next) > 0 && strings.Contains(v.Next[0], "SDS "+name) {
			return // its own first step already says what to do with that SDS
		}
		v.Next = append([]string{fmt.Sprintf("Bring SDS %s back (PowerFlex Manager: its node, its network links to the MDM and the other SDSs) or replace it; "+
			"it has been %s since %s and the pool rebuilds its copies on the other SDSs until it is back.", name, strings.ToLower(ch.After), hhmm(ch.Since))}, v.Next...)
		return
	}
}

// usualHere: What changed found the culprit's rise usual at this hour (the
// same rise the same hours on earlier days) and no rise of it that is not:
// a nightly job is a herring, never the culprit.
func usualHere(rz *VMRises, c Culprit) bool {
	if rz == nil {
		return false
	}
	usual, fresh := false, false
	for _, ch := range rz.Changes {
		same := c.Kind == "vm" && ch.VM == c.Name ||
			c.Kind != "vm" && ch.Object != "" && strings.HasSuffix(ch.Object, " "+strings.SplitN(c.Name, " ", 2)[0])
		if !same || ch.Kind == "latency" {
			continue
		}
		if ch.IsUsual {
			usual = true
		} else {
			fresh = true
		}
	}
	return usual && !fresh
}

// stateCulprit: a cause that is not load (a snapshot, a memory limit, a full
// datastore, a disconnected SDC, an SDS added) names its object in the
// verdict's text; the Culprit field carries it too, from the What changed
// row about that object: a state already there when its history starts (no
// time), else a setting or event that changed near the start. Nothing when
// no row names an object of the verdict.
func stateCulprit(v *Verdict, rz *VMRises) {
	if rz == nil || v.State != "cause" {
		return
	}
	text := v.Title + " " + v.Detail
	pick := func(c LoadChange) bool {
		obj := strings.SplitN(c.Object, " (", 2)[0]
		f := strings.Fields(obj)
		return len(f) > 0 && strings.Contains(text, f[min(1, len(f)-1)])
	}
	named := func(c LoadChange) bool { // its event or state is the one the title names
		w := strings.Fields(c.After)
		return len(w) > 0 && strings.Contains(v.Title, w[0])
	}
	var row *LoadChange
	for i := range rz.Changes {
		c := &rz.Changes[i]
		if c.NoHistory && pick(*c) {
			row = c
			break
		}
	}
	for i := range rz.Changes {
		c := &rz.Changes[i]
		if c.Kind == "config" && !c.NoHistory && c.Object != "" && nearBegan(c.Since, rz.Began) && c.Since <= rz.Began+5*60 && pick(*c) &&
			(row == nil || !row.NoHistory && (c.Since < row.Since || c.Since == row.Since && named(*c) && !named(*row))) { // the first one: what came after it may be its effect
			row = c
		}
	}
	if row == nil {
		return
	}
	obj := strings.SplitN(row.Object, " (", 2)[0]
	kind, name, _ := strings.Cut(obj, " ")
	if obj == rz.VM {
		kind, name = "vm", obj
	} else if name == "" || !slices.Contains([]string{"VM", "volume", "datastore", "node", "SDC", "SDS", "LIF", "port", "LUN", "zone", "pool", "Storage", "storage", "device", "host", "protection"}, kind) {
		kind, name = "object", obj
	}
	what := strings.SplitN(row.What, " (", 2)[0]
	detail := strings.TrimSpace(row.After)
	switch {
	case row.Before != "" && row.After != "":
		detail = what + " " + row.Before + " -> " + row.After
	case row.Kind != "config":
		detail = fmt.Sprintf("%s %s", what, cfgNum(row.Now))
		if strings.HasSuffix(what, "%") {
			detail = fmt.Sprintf("%s %s%%", strings.TrimSpace(strings.TrimSuffix(what, "%")), cfgNum(row.Now))
		}
	case detail == "":
		detail = what
	}
	c := Culprit{Kind: strings.ToLower(kind), Name: name, Metric: what, Now: row.Now, Detail: detail}
	if !row.NoHistory {
		c.Since = row.Since
	} else if !strings.Contains(detail, "already") && !strings.Contains(detail, "not known") {
		c.Detail += " (already so when its history starts; when it began is not known)"
	}
	c.Text = strings.TrimSpace(obj) + ": " + c.Detail
	if c.Since > 0 {
		c.Text += " since " + hhmm(c.Since)
	}
	v.Culprit = &c
}

// oneOnset: the verdict's builders read their own series at 1-minute
// resolution ("since 22:26") while What changed reads 5-minute samples
// ("Began at 22:30"): one onset told two ways. A "since" or "from" time
// less than one sample from Began is Began.
func oneOnset(v *Verdict) {
	if v.Began == 0 {
		return
	}
	b := hhmm(v.Began)
	fix := func(s string) string {
		for _, w := range []string{"since ", "from ", "Since ", "From "} {
			out, rest := "", s
			for {
				i := strings.Index(rest, w)
				if i < 0 || i+len(w)+5 > len(rest) {
					out += rest
					break
				}
				j := i + len(w)
				hm := rest[j : j+5]
				if t, err := time.ParseInLocation("15:04", hm, time.Local); err == nil && hm != b {
					day := time.Unix(v.Began, 0)
					at := time.Date(day.Year(), day.Month(), day.Day(), t.Hour(), t.Minute(), 0, 0, day.Location()).Unix()
					if d := at - v.Began; d > -5*60 && d < 5*60 {
						hm = b
					}
				}
				out += rest[:j] + hm
				rest = rest[j+5:]
			}
			s = out
		}
		return s
	}
	v.Title, v.Detail = fix(v.Title), fix(v.Detail)
	for i := range v.Evidence {
		v.Evidence[i] = fix(v.Evidence[i])
	}
}
