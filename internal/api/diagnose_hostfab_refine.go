package api

// The host and fabric verdicts name the exact culprit, when it began and a
// fix for that object (docs/diagnosis.md, "Host and fabric: the culprit").
// The rules that fire (diagVerdict's set) say what is wrong at which step;
// once the verdict is chosen, refineVerdict adds what only the whole
// diagnosis knows: which member of a port-channel, which VM on the host,
// which zone lost a member, the limit set on the VM. It changes the words of
// the verdict only, never its cause code or step, and only from numbers the
// steps already show. A detective game hides the whole verdict (blinded).

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// refineVerdict rewrites the chosen verdict's title, detail and next steps
// with its culprit. Called from explainVerdict, before Where and Evidence.
func refineVerdict(d *Diagnosis, v *Verdict) {
	if v.State != "cause" {
		return
	}
	hf := d.hf
	host := ""
	if hf != nil && hf.vm != nil {
		host = hf.vm.Host
	}
	find := func(k, label string, states ...string) (*DiagItem, *Check) {
		var bi *DiagItem
		var bc *Check
		for hi := range d.Hops {
			h := &d.Hops[hi]
			if h.Key != k {
				continue
			}
			for ii := range h.Items {
				for ci := range h.Items[ii].Checks {
					c := &h.Items[ii].Checks[ci]
					if strings.HasPrefix(c.Label, label) && in(c.State, states...) && (bc == nil || deref(c.Now) > deref(bc.Now)) {
						bi, bc = &h.Items[ii], c
					}
				}
			}
		}
		return bi, bc
	}
	began := vmBegan(d)
	switch v.Case {
	case "host-cpu":
		refineCPU(d, v, find, host)
	case "host-kavg", "host-wide", "host-queue":
		if l, ok := hf.culprit("iops"); ok && !l.self {
			v.Detail += fmt.Sprintf(" The host's queues are filled by %s%s: every VM on %s shares the same HBA queues and waits behind it.", l.text("iops", ""), began, host)
			v.Next = []string{
				fmt.Sprintf("Rein in %s: put an IOPS limit on its virtual disks in vCenter (VM > Edit Settings > Hard disk > Limit - IOPs, or Storage I/O Control shares), or vMotion it to a host with room on its HBAs.", l.vm),
				fmt.Sprintf("Ask its owner what started at that time (a batch, a backup, a load test) and run it at a quieter hour."),
			}
		} else if v.Case == "host-kavg" {
			v.Next = []string{
				"Find the VM that fills the host's queue: Hosts and VMs list, filter on " + host + ", sort by IOPS (and by IOPS max); limit or move it.",
				"If no VM stands out, compare the device queue depth (DQLEN) of this LUN with the other hosts of the cluster (ESXi latency step).",
			}
		}
	case "fab-slow-drain-host", "fab-rxwait-host", "fab-overload", "fi-uplink-busy":
		if l, ok := hf.culprit("mb"); ok {
			who := l.vm
			v.Detail += fmt.Sprintf(" The data is for %s%s: more than the host's vHBAs drain, so the switch holds every frame toward %s, this VM's too.", l.text("mb", ""), began, orStr(host, "the host"))
			if l.self {
				v.Detail = strings.Replace(v.Detail, "The data is for the VM itself", "The data is this VM's own load", 1)
			}
			v.Next = []string{
				fmt.Sprintf("Move %s off %s (vMotion) or cap its throughput (an IOPS limit on its disks in vCenter: VM > Edit Settings > Hard disk > Limit - IOPs), and run its copy or backup at a quieter hour.", who, orStr(host, "the host")),
				"Then check TxWait on the port falls back under 1% (Fabric page, the port's history).",
			}
		}
	case "host-queue-full":
		refineQueueFull(d, v, find, began)
	case "fi-pc-imbalance":
		refinePCImbalance(d, v, began)
	case "fi-uplink-down":
		refineUplinkDown(d, v)
	case "fab-credit-loss", "fab-crc", "fi-port-errors":
		refineMemberErrors(d, v, find)
	case "host-psp-not-rr":
		refinePSP(d, v, host)
	case "path-dead-events":
		refinePathDead(d, v, find)
	case "host-hba-one":
		refineHBAOne(d, v, find)
	case "host-lun-qdepth":
		if _, c := find("host-esx", "Device queue depth", "bad"); c != nil && host != "" {
			drv := ""
			if hf != nil && hf.vm != nil {
				for _, p := range hf.vm.Paths {
					if p.UCSDomain != "" {
						drv = "nfnic"
					}
				}
			}
			v.Next[0] = strings.ReplaceAll(qdepthFix(c, drv), "<host>", host)
			if drv != "" {
				v.Next[0] = strings.ReplaceAll(v.Next[0], "<driver>", drv)
			}
		}
	case "host-scsi-aborts", "host-thinprov-space", "host-vmfs-heartbeat", "host-reservation-conflict":
		refineLog(d, v, find)
	case "fab-timeout-drops":
		if l, ok := hf.culprit("mb"); ok {
			v.Detail += fmt.Sprintf(" Behind that port the big reader is %s%s.", l.text("mb", host), began)
			v.Next[0] = fmt.Sprintf("Move or cap %s (vMotion, or an IOPS limit on its disks in vCenter): it reads more than the link drains.", l.vm)
		} else if it, _ := find("host-port", "Timeout discards, last hour", "bad", "warn"); it != nil {
			refineDrain(v, hf, it.Name, false)
		}
	case "fab-dirl-active":
		if it, _ := find("host-port", "DIRL rate limit", "bad"); it != nil {
			refineDrain(v, hf, it.Name, true)
		}
	}
	// The ranked list says the same title as the verdict.
	for i := range d.ranked {
		if d.ranked[i].code == v.Case {
			d.ranked[i].title = v.Title
		}
	}
}

// vmBegan: " since about 19:55", when the VM's latency stepped up (the
// timing pass); "" when not known.
func vmBegan(d *Diagnosis) string {
	t, ok := d.timing["vm"]
	if !ok || !t.Rose {
		return ""
	}
	at := time.Now().Truncate(timingStep).Add(-timingWindow + time.Duration(t.AtMin*float64(time.Minute)))
	return " since about " + at.Local().Format("15:04")
}

// refineCPU: a CPU limit on the VM, with the host not short of CPU, is the
// cause; DRS or fewer vCPUs would not help.
func refineCPU(d *Diagnosis, v *Verdict, find func(k, label string, states ...string) (*DiagItem, *Check), host string) {
	it, lim := find("vm", "CPU limit (vCenter)", "ok", "warn", "bad")
	_, rdy := find("vm", "CPU ready", "bad", "warn")
	if lim == nil || lim.Now == nil || rdy == nil {
		return
	}
	_, others := find("vm", "Other VMs on this host", "bad")
	lim.State = "bad"
	lim.Note = "a cap set on the VM: it never gets more CPU than this, so it waits (CPU ready) while the host has CPU to spare"
	if it != nil {
		it.Status = worst(it.Checks)
	}
	mhz := fmt.Sprintf("%.0f MHz", *lim.Now)
	v.Title = fmt.Sprintf("A CPU limit of %s on %s starves it: %s CPU ready", mhz, it.Name, pctText(rdy.Now))
	hostFine := "its host has CPU to spare"
	if _, o := find("vm", "Other VMs on this host", "ok"); o != nil && o.Note != "" {
		hostFine = fmt.Sprintf("its host has CPU to spare (%s other VMs on %s are slow)", o.Note, orStr(host, "the host"))
	}
	if others != nil {
		hostFine = "the host is busy too (" + others.Note + ")"
	}
	v.Detail = fmt.Sprintf("vCenter caps the VM at %s. It waits for a physical CPU %s of the time while %s: the cap, not the host, holds it back. The guest handles its I/O completions late, so disk latency inside it looks high while the SAN is clean.", mhz, pctText(rdy.Now), hostFine)
	v.Evidence = append(v.Evidence, evidenceLine(*it, *lim))
	v.Next = []string{
		fmt.Sprintf("Remove the limit in vCenter: VM > Edit Settings > CPU > Limit: Unlimited (or raise it to what the guest uses); PowerCLI: Get-VM '%s' | Get-VMResourceConfiguration | Set-VMResourceConfiguration -CpuLimitMhz $null.", it.Name),
		"Ask who set it and when (vCenter Events: Reconfigure VM), and check its resource pool has no CPU limit either. Moving it (DRS) or fewer vCPUs will not help.",
	}
}

// refineQueueFull: the VM on the host whose bursts fill the array port.
func refineQueueFull(d *Diagnosis, v *Verdict, find func(k, label string, states ...string) (*DiagItem, *Check), began string) {
	port := ""
	if it, _ := find("log", "QUEUE FULL", "bad"); it != nil {
		if m := reArrayPortOfSub.FindStringSubmatch(it.Sub); m != nil {
			port = m[1]
		}
		if naa := naaOfLink(it.Link); naa != "" && d.hf != nil && port == "" {
			port = arrayPortOfPath(d.hf.vm, naa, it.Sub)
		}
		if naa := naaOfLink(it.Link); naa != "" && d.hf != nil {
			v.Title = strings.Replace(v.Title, it.Name, "LUN "+naa, 1)
			v.Detail = strings.Replace(v.Detail, "The array port's queue is full", "The array port's queue ("+orStr(port, "the port on that path")+") is full; the LUN is "+naaWhat(d.hf.vm, naa), 1)
		}
	}
	if q := d.hf.qf; q != nil && (d.hf.vm == nil || q.vm != d.hf.vm.Name || q.vc != d.hf.vm.VC) {
		x := ""
		if q.avg > 0 {
			x = fmt.Sprintf(", %.0fx its 15-minute average of %s", q.peak/q.avg, kNum(q.avg))
		}
		v.Detail += fmt.Sprintf(" The bursts come from VM %s on host %s: %s IOPS at its peak in the last hour%s, on the devices masked through %s %s (the port's page, Who drives the load). Averages hide them; the peaks do not.", q.vm, orStr(q.host, "another host"), kNum(q.peak), x, arrayName(q.array), q.ports)
		v.Next = []string{
			fmt.Sprintf("Put an IOPS limit on %s's virtual disks in vCenter (VM > Edit Settings > Hard disk > Limit - IOPs), or move its devices to other array ports, so its bursts stop filling the queue of %s.", q.vm, q.ports),
			"Have the hosts that share the port back off together: adaptive queue depth (Disk.QFullSampleSize 32, Disk.QFullThreshold 8) in vCenter, host > Configure > Advanced System Settings, as the array vendor advises.",
		}
		return
	}
	if l, ok := d.hf.culprit("peak"); ok {
		v.Detail += fmt.Sprintf(" The bursts come from %s%s: 15-minute averages hide them, its worst 20 seconds do not.", l.text("peak", ""), began)
		v.Next = []string{
			fmt.Sprintf("Put an IOPS limit on %s's virtual disks in vCenter (VM > Edit Settings > Hard disk > Limit - IOPs), or move it to its own LUN and array ports, so its bursts stop filling the port's queue.", l.vm),
			"If several hosts share the port, have them back off together: adaptive queue depth (Disk.QFullSampleSize 32, Disk.QFullThreshold 8) in vCenter, host > Configure > Advanced System Settings, as the array vendor advises.",
		}
		return
	}
	v.Next = []string{
		"Find who bursts on that array port: Hosts and VMs list, filter on the host, sort by IOPS max (the worst 20 s, not the average); limit or move that VM.",
		"If several hosts share the port, have them back off together: adaptive queue depth (Disk.QFullSampleSize, Disk.QFullThreshold) in vCenter host advanced settings, as the array vendor advises.",
	}
}

// reArrayPortOfSub: the array port a log item's path goes to ("vmhba2 T0 = FA-1D:4").
var reFIUplinkDown = regexp.MustCompile(`\((\d+/\d+) down\)`)

var reArrayPortOfSub = regexp.MustCompile(`vmhba\d+ T\d+ = ([^ ;,(]+)`)

// pcOf: the port-channel ("mds-a-01", "port-channel112") a check's note or
// an item names.
func pcOfItem(d *Diagnosis, it *DiagItem, label string) (sw, pc string) {
	if it == nil {
		return "", ""
	}
	if sw, p, ok := strings.Cut(it.Name, " "); ok && strings.HasPrefix(p, "port-channel") {
		return sw, p
	}
	if d.fi != nil {
		pcName := strings.TrimSuffix(strings.TrimPrefix(label, "Busiest member of "), " (MDS)")
		for _, k := range d.fi.land[fiID(it)] {
			if pcName == "" || k[1] == pcName || strings.HasPrefix(k[1], "port-channel") {
				return k[0], k[1]
			}
		}
	}
	return "", ""
}

// fiEnd: " (FI-A ucs-dc3 uplink 1/31)" for an MDS member, when known.
func (hf *hostFabDiag) fiEnd(sw, port string) string {
	if hf == nil || hf.fiPort == nil {
		return ""
	}
	if f := hf.fiPort[sw+" "+port]; f != "" {
		return " (" + f + ")"
	}
	return ""
}

func refinePCImbalance(d *Diagnosis, v *Verdict, began string) {
	var it *DiagItem
	var c *Check
	for _, k := range []string{"fi", "host-port"} {
		for hi := range d.Hops {
			if d.Hops[hi].Key != k {
				continue
			}
			for ii := range d.Hops[hi].Items {
				if x := findCheck(&d.Hops[hi].Items[ii], "Busiest member of"); x != nil && x.State == "bad" && c == nil {
					it, c = &d.Hops[hi].Items[ii], x
				}
			}
		}
	}
	if c == nil {
		return
	}
	sw, _ := pcOfItem(d, it, c.Label)
	member, _, _ := strings.Cut(c.Note, " at ")
	end := d.hf.fiEnd(sw, member)
	if sw != "" {
		v.Title = strings.Replace(v.Title, member+" at", sw+" "+member+end+" at", 1)
	}
	speedNote := ""
	if d.fi != nil && sw != "" {
		sp := d.fi.upSpeeds[sw+" "+member]
		same, other := true, 0
		for k, x := range d.fi.upSpeeds {
			if strings.HasPrefix(k, sw+" ") && k != sw+" "+member {
				other = x
				if x != sp {
					same = false
				}
			}
		}
		switch {
		case sp > 0 && other > 0 && same:
			speedNote = fmt.Sprintf(" Every member runs at %dG, so the balancing, not the speed, puts the load on it.", sp)
		case sp > 0 && other > 0 && sp < other:
			speedNote = fmt.Sprintf(" It runs at %dG while the others run at %dG.", sp, other)
		}
	}
	v.Detail += speedNote
	if l, ok := d.hf.culprit("mb"); ok {
		v.Detail += fmt.Sprintf(" The load on it is %s%s.", l.text("mb", ""), began)
	}
	fix := []string{}
	if strings.Contains(speedNote, "while the others") {
		fix = append(fix, fmt.Sprintf("Bring %s %s back to the speed of the other members (switchport speed, the optic) at both ends.", sw, member))
	} else {
		fix = append(fix, fmt.Sprintf("Spread the exchanges over every member: on %s, show port-channel load-balance and show vsan (src-dst-ox-id spreads exchanges; src-dst-id pins each host-to-array pair to one member).", orStr(sw, "the MDS")))
	}
	if l, ok := d.hf.culprit("mb"); ok {
		who := l.vm + "'s"
		if l.self {
			who = "this VM's own"
		}
		fix = append(fix, fmt.Sprintf("Give %s big job (%s MB/s) a quieter window, or cap it (an IOPS limit on its disks in vCenter) until the channel is even.", who, kNum(l.mb)))
	} else {
		fix = append(fix, "Find the big reader behind the FI (the FI page lists its busiest hosts) and give its job a quieter window.")
	}
	v.Next = fix
}

func refineUplinkDown(d *Diagnosis, v *Verdict) {
	if d.hf == nil {
		return
	}
	fiUp := ""
	if fm := reFIUplinkDown.FindStringSubmatch(v.Title + " " + v.Detail); fm != nil {
		fiUp = fm[1]
	}
	named := false
	for pc := range d.hf.members {
		m, _, ok := d.hf.worstMember(pc[0], pc[1], "down")
		if !ok {
			continue
		}
		end := d.hf.fiEnd(pc[0], m.port)
		if end == "" && fiUp != "" {
			// one member down at each end: the two ends of the same link
			downs := 0
			for _, x := range d.hf.members[pc] {
				if x.down {
					downs++
				}
			}
			if downs == 1 {
				end = " (the MDS end of FI uplink " + fiUp + ": each end has one member down)"
			}
		}
		v.Detail += fmt.Sprintf(" On the MDS, member %s %s of %s is down%s.", pc[0], m.port, pc[1], end)
		v.Next[0] = fmt.Sprintf("Bring %s %s%s back: check its SFP and cable at both ends, then no shutdown on the MDS port (and enable the uplink in UCS Manager if it is disabled).", pc[0], m.port, end)
		named = true
		break
	}
	if !named && fiUp != "" {
		v.Next[0] = fmt.Sprintf("Bring FI uplink %s back: in UCS Manager (SAN > SAN Uplinks) see why it is down (disabled, SFP, cable), check its optic and cable to the MDS, then enable it; on the MDS, show port-channel database shows which member is its other end.", fiUp)
	}
	if l, ok := d.hf.culprit("mb"); ok {
		v.Detail += fmt.Sprintf(" The biggest load on the uplinks left is %s%s.", l.text("mb", ""), vmBegan(d))
		who := l.vm + "'s"
		if l.self {
			who = "this VM's own"
		}
		v.Next = append(v.Next, fmt.Sprintf("Until the link is back, give %s big job (%s MB/s) a quieter window or cap it (an IOPS limit on its disks in vCenter).", who, kNum(l.mb)))
	}
}

// refineMemberErrors: name the member of the port-channel whose optic is
// bad, with its light, and say which counter does the harm.
func refineMemberErrors(d *Diagnosis, v *Verdict, find func(k, label string, states ...string) (*DiagItem, *Check)) {
	if d.hf == nil {
		return
	}
	var sw, pc string
	switch v.Case {
	case "fi-port-errors":
		if it, _ := find("fi", "CRC errors at the MDS end", "bad"); it != nil {
			sw, pc = pcOfItem(d, it, "")
		}
		if sw == "" {
			if it, _ := find("fi", "Errors, last hour", "bad"); it != nil {
				sw, pc = pcOfItem(d, it, "")
			}
		}
	default:
		for _, side := range []string{"host-port", "array-port"} {
			label := "CRC errors"
			if v.Case == "fab-credit-loss" {
				label = "Credit loss"
			}
			if it, _ := find(side, label, "bad"); it != nil {
				sw, pc, _ = strings.Cut(it.Name, " ")
				break
			}
		}
	}
	m, words, ok := d.hf.worstMember(sw, pc, "errors")
	if !ok {
		return
	}
	end := d.hf.fiEnd(sw, m.port)
	name := sw + " " + m.port
	switch v.Case {
	case "fab-credit-loss":
		v.Title = fmt.Sprintf("Buffer credits are lost on %s, a member of %s", name, pc)
		v.Detail = fmt.Sprintf("%s%s: %s. Each credit-loss recovery stalls the link for about a second, and every exchange hashed to that member waits: those are the VM's freezes. The CRC errors on it come from the same weak optic and are far too few to slow I/O by themselves.", name, end, words)
	default:
		v.Title = fmt.Sprintf("Bit errors on %s, a member of %s: %s CRC errors in 24 hours", name, pc, num(m.crc))
		v.Detail = fmt.Sprintf("%s%s: %s. Each corrupt frame fails an I/O that the host retries after a timeout, so some I/Os take seconds; the port-channel only sums its members' counters.", name, end, words)
	}
	short := m.port
	v.Next = []string{
		fmt.Sprintf("Replace the optic and clean or replace the cable of %s%s, at the MDS port and at the FI uplink it connects to; the receive light says which end is weak.", name, end),
		fmt.Sprintf("Until then, shut that one member (interface %s, shutdown) so the other members carry its share; afterwards watch show interface %s counters detailed (credit loss, CRC) stay at 0.", short, short),
	}
	if !slices.ContainsFunc(v.Evidence, func(e string) bool { return strings.Contains(e, "worst member") }) {
		v.Evidence = append(v.Evidence, name+": "+words)
	}
}

// refinePSP: Round Robin through vCenter, never the host shell.
func refinePSP(d *Diagnosis, v *Verdict, host string) {
	it, _ := func() (*DiagItem, *Check) {
		for hi := range d.Hops {
			if d.Hops[hi].Key != "host-mp" {
				continue
			}
			for ii := range d.Hops[hi].Items {
				if c := findCheck(&d.Hops[hi].Items[ii], "Path policy"); c != nil && c.State == "bad" {
					return &d.Hops[hi].Items[ii], c
				}
			}
		}
		return nil, nil
	}()
	if it == nil {
		return
	}
	iops := ""
	if strings.HasPrefix(it.Sub, "PowerMax") {
		iops = " -CommandsToSwitchPath 1"
	}
	v.Next = []string{
		fmt.Sprintf("Set LUN %s on %s to Round Robin in vCenter: host > Configure > Storage Devices > the device > Properties > Edit Multipathing > Round Robin (VMware); PowerCLI: Get-ScsiLun -VmHost '%s' -CanonicalName '%s' | Set-ScsiLun -MultipathPolicy RoundRobin%s.", it.Name, orStr(host, "the host"), orStr(host, "<host>"), it.Name, iops),
		"Make Round Robin the default for this array on every host of the cluster (the host profile's storage settings), so new LUNs get it, then check every host (Health checks, ESXi multipathing).",
	}
}

// refinePathDead: the zone that lost the member, and every path that died.
func refinePathDead(d *Diagnosis, v *Verdict, find func(k, label string, states ...string) (*DiagItem, *Check)) {
	var paths, zones []string
	for _, h := range d.Hops {
		if h.Key != "log" {
			continue
		}
		for _, it := range h.Items {
			if c := findCheck(&it, "Paths dead"); c == nil || c.State != "bad" {
				continue
			}
			for _, p := range reHBAOfPath.FindAllString(it.Name+" "+it.Sub, -1) {
				paths = append(paths, p)
			}
			for _, m := range reZoneOfSub.FindAllStringSubmatch(it.Sub, -1) {
				zones = append(zones, strings.Split(m[1], ", ")...)
			}
		}
	}
	paths, zones = uniq(paths), uniq(zones)
	if n := len(paths); n > 1 && strings.HasPrefix(v.Title, "Paths are dying") {
		v.Title = fmt.Sprintf("Paths are dying under this VM: %d paths in the last hour", n)
		v.Detail = fmt.Sprintf("The host logged %d paths going dead (%s). Each time, I/O waits for the timeout and fails over; the remaining paths carry all the load.", n, strings.Join(paths, ", "))
	}
	// Every dead path on one HBA, and no zoning change: that HBA lost its
	// fabric (not logged in, a vHBA after an FI reboot, a dead link), so the
	// host runs on the other fabric alone.
	hbas := map[string]bool{}
	for _, p := range paths {
		hbas[strings.SplitN(p, ":", 2)[0]] = true
	}
	if len(hbas) == 1 && len(paths) > 1 && (d.hf == nil || len(d.hf.zones) == 0) {
		hba := strings.SplitN(paths[0], ":", 2)[0]
		v.Next = []string{
			fmt.Sprintf("Until %s's paths are back the host has one fabric left: do not reboot, upgrade or rezone the other fabric (its FI, switch or array ports); Maintenance impact lists who would lose every path.", hba),
			fmt.Sprintf("Check %s is logged in to the switch (host page, HBA logins). A UCS vHBA that stayed down after an FI reboot or firmware change: reset the vHBA or reboot the blade; then rescan the host's storage in vCenter and check every path is active.", hba),
		}
	}
	if d.hf == nil || len(d.hf.zones) == 0 {
		return
	}
	z := d.hf.zones[0]
	for _, r := range d.hf.zones { // the zone a dead path uses, when the log step names it
		for _, name := range zones {
			if r.zone == name {
				z = r
			}
		}
	}
	member := ""
	if m := reZoneWWPN.FindString(z.detail); m != "" {
		member = m
	}
	v.Title = fmt.Sprintf("Zone %s lost a member at %s and took the paths with it", z.zone, z.at.Local().Format("15:04"))
	v.Detail = fmt.Sprintf("The zoning changed at %s: zone %s %s. The host's paths through it died at the same time (%s), so its I/O failed over and the paths left carry it all. The switch ports are healthy: it is the zone, not a link.", z.at.Local().Format("15:04"), z.zone, z.detail, orStr(strings.Join(paths, ", "), "see the ESXi log step"))
	re := "the removed member"
	if member != "" {
		re = member
	}
	v.Next = []string{
		fmt.Sprintf("Put %s back into zone %s, commit and activate the zoneset on that fabric (and find who changed it: the change log of the switch).", re, z.zone),
		"Then rescan the host's storage in vCenter (host > Configure > Storage Adapters > Rescan) and check every path is active again (ESXi multipathing step). It will happen again on the next zoning change unless the change process checks live paths first.",
	}
}

var (
	reZoneOfSub = regexp.MustCompile(`\(zone ([^)]+)\)`)
	reZoneWWPN  = regexp.MustCompile(`(?i)\b[0-9a-f]{2}(?::[0-9a-f]{2}){7}\b`)
)

// refineHBAOne: one slow HBA, with what UCS counts on its blade side.
func refineHBAOne(d *Diagnosis, v *Verdict, find func(k, label string, states ...string) (*DiagItem, *Check)) {
	fiIt, be := find("fi", "Blade link errors", "bad", "warn")
	if be == nil {
		return
	}
	v.Detail += fmt.Sprintf(" UCS counts errors on its blade side (%s: %s), between the VIC and the fabric interconnect, where the MDS never looks: the switch ports stay clean.", fiIt.Name, be.Note)
	v.Next = []string{
		"Work on the host's end of that path: in UCS Manager open the chassis' IOM on this side (Equipment > Chassis > IO Modules, host port errors) and the VIC; reseat the blade or move the vHBA to the other VIC port, and bring the VIC firmware and the nfnic driver up to date.",
		"Until fixed, set that HBA's paths to standby in vCenter (host > Configure > Storage Devices > Paths) if the other fabric has room.",
	}
}

// refineLog names the device of a log cause in full (naa, datastore, array
// and device), the fix for its platform, and who holds a reservation.
func refineLog(d *Diagnosis, v *Verdict, find func(k, label string, states ...string) (*DiagItem, *Check)) {
	label := map[string]string{"host-scsi-aborts": "Commands aborted", "host-thinprov-space": "Array thin pool",
		"host-vmfs-heartbeat": "VMFS heartbeat", "host-reservation-conflict": "Reservation conflicts"}[v.Case]
	it, _ := find("log", label, "bad")
	if it == nil || d.hf == nil || d.hf.vm == nil {
		return
	}
	naa := naaOfLink(it.Link)
	if naa == "" { // a heartbeat item names the datastore: its head device
		ds := strings.TrimPrefix(it.Name, "datastore ")
		for _, x := range d.hf.vm.Datastores {
			if x.Name == ds && len(x.NAAs) > 0 {
				naa = x.NAAs[0]
			}
		}
	}
	if naa == "" {
		return
	}
	full := naaWhat(d.hf.vm, naa)
	arr := naaArray(d.hf.vm, naa)
	if strings.HasPrefix(it.Name, "device ") {
		v.Detail = "Device " + full + ". " + v.Detail
	} else if arr != "" { // a datastore item: its device and array, the datastore is named already
		v.Detail = upperFirst(it.Name) + " is " + naa + " (" + arr + "). " + v.Detail
	} else {
		v.Detail = upperFirst(it.Name) + " is " + naa + ". " + v.Detail
	}
	switch v.Case {
	case "host-thinprov-space":
		pool := ""
		for _, p := range d.hf.vm.Paths {
			if strings.EqualFold(p.NAA, naa) {
				switch {
				case p.Array != "":
					pool = "PowerMax " + p.Array + " " + orStr(p.SRP, "SRP")
				case p.NetApp != nil:
					pool = "NetApp volume " + p.NetApp.Volume + " on aggregate " + orStr(p.NetApp.Aggr, "its aggregate") + " (" + p.NetApp.Cluster + ")"
				case p.PFPool != "":
					pool = "PowerFlex " + p.PFSystem + " pool " + p.PFPool
				}
				break
			}
		}
		if pool != "" {
			_, c := find("log", label, "bad")
			v.Title = "The array's thin pool is out of space: " + pool + firstAt(c)
		}
		switch naaPlatform(d.hf.vm, naa) {
		case "powermax":
			v.Next = []string{
				fmt.Sprintf("Free or add space in %s (Unisphere > Storage > Storage Resource Pools): terminate or expire old SnapVX snapshots, reclaim with UNMAP from the hosts (space reclamation on the datastores), or add capacity.", orStr(pool, "the device's SRP")),
				"Every device of that SRP is at risk: watch its used % (array page) until it is under 90%, then retry the stuck jobs.",
			}
		case "netapp":
			v.Next = []string{
				fmt.Sprintf("Grow or free %s (System Manager > Volumes: resize, delete old snapshots, or turn on autosize), or add space to the aggregate.", orStr(pool, "the LUN's volume")),
				"Then retry the stuck jobs; enable space reclamation (UNMAP) on the datastore.",
			}
		case "powerflex":
			v.Next = []string{
				fmt.Sprintf("Free or add space in %s (PowerFlex Manager: remove old snapshots, add SDS devices).", orStr(pool, "the storage pool")),
				"Then retry the stuck jobs; enable space reclamation (UNMAP) on the datastore.",
			}
		}
	case "host-scsi-aborts", "host-vmfs-heartbeat":
		if arr != "" {
			v.Next[0] = strings.Replace(v.Next[0], "(its naa and array serial)", "("+naa+", "+arr+")", 1)
			v.Next[0] = strings.Replace(v.Next[0], "for this LUN (array serial and device)", "for "+naa+" ("+arr+")", 1)
		}
	case "host-reservation-conflict":
		ri := d.hf.resv
		if ri == nil || len(ri.hosts) == 0 {
			return
		}
		quiet := []string{}
		for _, h := range ri.hosts {
			if !slices.Contains(ri.logging, h) {
				quiet = append(quiet, h)
			}
		}
		list := func(l []string) string {
			if len(l) > resvHostsListed {
				return strings.Join(l[:resvHostsListed], ", ") + fmt.Sprintf(" and %d more", len(l)-resvHostsListed)
			}
			return strings.Join(l, ", ")
		}
		// A host that joined the cluster lately and logs no conflicts
		// itself is the likely holder: it goes first, with when it joined.
		var newHost string
		for _, h := range ri.added {
			if slices.Contains(quiet, h) {
				newHost = h
				break
			}
		}
		if newHost != "" {
			quiet = append([]string{newHost}, slices.DeleteFunc(quiet, func(h string) bool { return h == newHost })...)
		}
		v.Detail += fmt.Sprintf(" %d other hosts see this LUN; the holder is one that logs no conflicts itself: %s.", len(ri.hosts), list(quiet))
		if len(quiet) == 1 {
			v.Title += "; held by " + quiet[0]
		}
		v.Next[0] = "Find the holder among " + list(quiet) + ": the host added to the cluster lately, or one without ATS, is the usual one; release it by fixing that host (rescan, or reboot it in a window if the reservation stays)."
		if newHost != "" {
			at := ri.addedAt[newHost].Local().Format("15:04")
			if len(quiet) > 1 {
				v.Title += "; likely held by " + newHost + ", added to the cluster at " + at
			}
			v.Detail += fmt.Sprintf(" %s joined the cluster at %s (Changes: host added) and logs no conflicts: it most likely holds the reservation.", newHost, at)
			v.Next[0] = fmt.Sprintf("Start with %s, the host added to the cluster at %s: in vCenter check its VMFS3.HardwareAcceleratedLocking (host > Configure > Advanced System Settings, must be 1) and that its multipathing and storage settings match the cluster (host profile compliance); rescan its storage, or reboot it in a window if the reservation stays.", newHost, at)
			if rest := slices.DeleteFunc(slices.Clone(quiet), func(h string) bool { return h == newHost }); len(rest) > 0 {
				v.Next[0] += " If it is not the holder, check the others: " + list(rest) + "."
			}
		}
	}
}

// arrayPortOfPath: the array port of a logged path ("vmhba2:C0:T0:L3") of a
// LUN, by ESXi's adapter and target number when the vCenter source read
// them; else the LUN's array ports through that HBA ("FA-1D:4 or FA-2D:4").
func arrayPortOfPath(d *topology.VMDetail, naa, text string) string {
	if d == nil {
		return ""
	}
	m := reHBAOfPath.FindStringSubmatch(text)
	var all []string
	for _, p := range d.Paths {
		if !strings.EqualFold(p.NAA, naa) {
			continue
		}
		for _, t := range p.Targets {
			name := t.FEPort
			if name == "" {
				name = t.LIF
			}
			if name == "" {
				continue
			}
			if m != nil && t.ESXHBA == m[1] && t.ESXT != nil && fmt.Sprint(*t.ESXT) == m[2] {
				return name
			}
			if m == nil || t.ESXHBA == "" || t.ESXHBA == m[1] {
				all = append(all, name)
			}
		}
	}
	all = uniq(all)
	if len(all) == 0 || len(all) > 4 {
		return ""
	}
	return strings.Join(all, " or ")
}

// refineDrain: the slow drainer the port's page (Fabric > port load, SAN
// Analytics per vHBA) ranks behind an FI port that drops frames or that
// DIRL holds back. Named with its own numbers; when the page finds none,
// the verdict says so instead of sending the reader to look for one.
func refineDrain(v *Verdict, hf *hostFabDiag, item string, dirl bool) {
	if hf == nil || hf.drain[item] == nil || len(v.Next) == 0 {
		return
	}
	dr := hf.drain[item]
	sw, port, _ := strings.Cut(item, " ")
	page := fmt.Sprintf("port load page: Fabric > %s > %s > Who drives the load", sw, port)
	switch {
	case dr.Likely != nil:
		l := dr.Likely
		who := cmp.Or(l.Host, l.WWPN)
		hba := l.WWPN
		if l.HBA != "" {
			hba = l.HBA + " (" + l.WWPN + ")"
		}
		v.Detail += fmt.Sprintf(" SAN Analytics behind the port ranks %s vHBA %s as the likely slow drainer: %s.", who, hba, l.Why)
		v.Next[0] = fmt.Sprintf("Fix the slow drainer behind %s: host %s, vHBA %s (%s; %s). Check its HBA driver and firmware (nfnic) and its link in UCS Manager, and move its busiest VMs off it (vMotion) until it drains again.", item, who, hba, l.Why, page)
	case dr.Read:
		v.Detail += " SAN Analytics on the port finds no vHBA behind it that stands out as a slow drainer (ECT, outstanding I/Os and aborts alike)."
		if dirl {
			v.Next[0] = fmt.Sprintf("No vHBA behind %s stands out as a slow drainer now (%s): DIRL may have removed the symptom. Read the port's history for when DIRL cut in, then the hosts behind the FI with the most MB/s at that time (Hosts and VMs list, sort by MB/s), and cap or move the one that rose.", item, page)
		} else {
			v.Next[0] = fmt.Sprintf("No vHBA behind %s stands out as a slow drainer (%s): read the port's history for TxWait and MB/s when the drops began, then cap or move the hosts behind the FI with the most MB/s then (Hosts and VMs list, sort by MB/s).", item, page)
		}
	}
}
