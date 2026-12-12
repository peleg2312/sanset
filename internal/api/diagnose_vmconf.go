package api

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// VM configuration that makes a VM slow while the SAN is clean (docs/diagnosis.md,
// research /home/claude/research/vmware.md and crosslayer.md), read only from what
// the vcenter source already exports (internal/sources/vcenter/vmconf.go):
//
//   - host-vm-swap: ESXi reads the VM's memory back from its swap file on the
//     datastore (sanset_vm_mem_swapin_mbps, with swapped and balloon MB);
//   - host-vm-snapshot: the VM runs on snapshot delta disks
//     (sanset_vm_snapshot_depth; time on a snapshot from how many 5-minute
//     samples the series has in 7 days);
//   - host-vm-iops-limit: a virtual disk capped in vCenter and the VM's IOPS
//     flat at the cap (sanset_vm_disk_iops_limit against the VM's IOPS);
//   - host-ds-full: a datastore of the VM nearly full
//     (sanset_datastore_free_bytes / _capacity_bytes).
//
// A vCenter read only through Aria has none of them: the step is left out and
// "not collected" says so (never a verdict without data). The marker
// sanset_vcenter_vmconf_vms{vc} says the vCenter's VM configuration is read,
// so a VM without a snapshot or limit series has none. Queries are the VM's
// own series and its own datastores: 9 instant reads.

// Limits (research: vmware.md 1, 4, 5, 11; crosslayer.md 4, 5).
const (
	snapDepthWarn, snapDepthBad = 1.0, 3.0      // delta disks under the VM's deepest disk
	snapHoursBad                = 72.0          // on a snapshot this long (in the last 7 days): bad
	swapInWarn, swapInBad       = 256.0, 1024.0 // KB/s read back from the swap file
	iopsCapWarn, iopsCapBad     = 80.0, 90.0    // % of the disk IOPS limit used
	dsFreeWarn, dsFreeBad       = 10.0, 5.0     // % free on the datastore
	dsFreeBadBytes              = 200 << 20     // or less than this free
	vmconfCycleMin              = 5.0           // minutes between two samples of a vcenter cycle
)

type vmConfData struct {
	vc                                     string
	datastores                             []string
	marker, depth, snapN, swapIn, swapped  map[string]float64
	balloon, limits, diskIOPS, free, capac map[string]float64
}

// vmConfQueries adds the VM configuration reads to the diagnosis' parallel queries.
func (s *Server) vmConfQueries(q *queries, t *topology.Snapshot, d *topology.VMDetail) *vmConfData {
	c := &vmConfData{vc: d.VC}
	for _, ds := range d.Datastores {
		if ds.Name != "" && !in(ds.Name, c.datastores...) {
			c.datastores = append(c.datastores, ds.Name)
		}
	}
	if len(c.datastores) == 0 && d.Datastore != "" {
		c.datastores = []string{d.Datastore}
	}
	one := func(map[string]string) string { return "" }
	vmSel := s.vmNameIndex(t).sel1(d.VC, d.Name)
	q.run("max(last_over_time(sanset_vcenter_vmconf_vms{vc="+strconv.Quote(d.VC)+"}[30m]))", one, &c.marker)
	q.run("max(last_over_time(sanset_vm_snapshot_depth"+vmSel+"[15m]))", one, &c.depth)
	q.run("max(count_over_time(sanset_vm_snapshot_depth"+vmSel+"[7d]))", one, &c.snapN)
	q.run("max(avg_over_time(sanset_vm_mem_swapin_mbps"+vmSel+"[15m]))", one, &c.swapIn)
	q.run("max(last_over_time(sanset_vm_mem_swapped_mb"+vmSel+"[15m]))", one, &c.swapped)
	q.run("max(last_over_time(sanset_vm_mem_balloon_mb"+vmSel+"[15m]))", one, &c.balloon)
	disk := func(l map[string]string) string {
		if l["disk"] == "" {
			return "its disk"
		}
		return l["disk"]
	}
	q.run("max by (disk) (last_over_time(sanset_vm_disk_iops_limit"+vmSel+"[15m]))", disk, &c.limits)
	q.run("sum by (disk) (avg_over_time({__name__=~\"sanset_vm_disk_(read|write)_iops\","+strings.TrimPrefix(vmSel, "{")+"[15m]))", disk, &c.diskIOPS)
	if len(c.datastores) > 0 {
		dsSel := fmt.Sprintf("{vc=%s,datastore=~%s}", strconv.Quote(d.VC), metricRE(c.datastores))
		dk := func(l map[string]string) string { return l["datastore"] }
		q.run("max by (datastore) (last_over_time(sanset_datastore_free_bytes"+dsSel+"[30m]))", dk, &c.free)
		q.run("max by (datastore) (last_over_time(sanset_datastore_capacity_bytes"+dsSel+"[30m]))", dk, &c.capac)
	}
	return c
}

// hops is the "VM configuration (vCenter)" step, or nothing (and a
// not-collected line) when no vcenter source reads the VM's vCenter.
func (c *vmConfData) hops(out *Diagnosis, name string) []DiagHop {
	if c == nil {
		return nil
	}
	if len(c.marker) == 0 {
		out.NotCollected = append(out.NotCollected, "VM snapshots, virtual disk IOPS limits, memory swapping and datastore free space: read only from vCenter directly (a vcenter source); vCenter "+c.vc+" is read through Aria or kuparashit, so they are not checked.")
		return nil
	}
	vm := DiagItem{Name: name, Sub: "settings in vCenter " + c.vc, Checks: []Check{c.snapCheck(), c.swapCheck(), c.iopsCheck(out.VM.IOPSNow)}}
	items := []DiagItem{vm}
	for _, ds := range c.datastores {
		items = append(items, DiagItem{Name: ds, Sub: "datastore", Checks: []Check{c.dsCheck(ds)}})
	}
	for i := range items {
		items[i].Status = worst(items[i].Checks)
	}
	return []DiagHop{{Key: "vm-config", Layer: "VM configuration (vCenter)", Items: items}}
}

// snapCheck: delta disks under the VM, and how long it has run on them.
func (c *vmConfData) snapCheck() Check {
	depth := 0.0
	if v, ok := c.depth[""]; ok {
		depth = v
	}
	ch := limitCheck("Running on a snapshot (delta disks)", "count", &depth, nil, snapDepthWarn, snapDepthBad)
	if depth <= 0 {
		ch.Note = "no snapshot"
		return ch
	}
	hours := c.snapN[""] * vmconfCycleMin / 60
	ch.Note = fmt.Sprintf("%.0f delta disk%s deep, on a snapshot about %s of the last 7 days", depth, plural(int(depth)), hoursText(hours))
	if hours >= snapHoursBad {
		ch.State = "bad"
		ch.Note += ": older than 72 hours"
	}
	return ch
}

// swapCheck: memory ESXi reads back from the VM's swap file.
func (c *vmConfData) swapCheck() Check {
	kb := 0.0
	if v, ok := c.swapIn[""]; ok {
		kb = v * 1024
	}
	kb = math.Round(kb)
	ch := limitCheck("Memory swapped in from disk", "KB/s", &kb, nil, swapInWarn, swapInBad)
	var parts []string
	if v := c.swapped[""]; v > 0 {
		parts = append(parts, fmt.Sprintf("%s swapped out to the datastore", mbText(v)))
	}
	if v := c.balloon[""]; v > 0 {
		parts = append(parts, fmt.Sprintf("%s ballooned: the host is short of memory", mbText(v)))
	}
	switch {
	case len(parts) > 0:
		ch.Note = strings.Join(parts, ", ")
	default:
		ch.Note = "no swapping or ballooning"
	}
	return ch
}

// iopsCheck: the VM's IOPS against its disks' IOPS limits.
func (c *vmConfData) iopsCheck(vmIOPS *float64) Check {
	ch := Check{Label: "Disk IOPS limit used", Unit: "%", Warn: iopsCapWarn, Bad: iopsCapBad, State: "ok"}
	var limited []string
	sum, all := 0.0, true
	for disk, l := range c.limits {
		if l > 0 {
			limited = append(limited, disk)
			sum += l
		} else {
			all = false
		}
	}
	if len(limited) == 0 {
		ch.Note = "no IOPS limit on its disks"
		return ch
	}
	sort.Strings(limited)
	var caps []string
	for _, k := range limited {
		caps = append(caps, fmt.Sprintf("%s at %s IOPS", k, kNum(c.limits[k])))
	}
	capText := "capped in vCenter: " + strings.Join(caps, ", ")
	var pct *float64
	var on string
	switch {
	case all && vmIOPS != nil && sum > 0:
		v := math.Round(100 * *vmIOPS / sum)
		pct, on = &v, fmt.Sprintf("the VM does %s IOPS against %s allowed", kNum(*vmIOPS), kNum(sum))
	default: // some disks capped: needs each capped disk's own IOPS (vcenter per_disk)
		for _, k := range limited {
			io, ok := c.diskIOPS[k]
			if !ok {
				continue
			}
			if v := math.Round(100 * io / c.limits[k]); pct == nil || v > *pct {
				pct, on = &v, fmt.Sprintf("%s does %s IOPS against its %s", k, kNum(io), kNum(c.limits[k]))
			}
		}
	}
	if pct == nil {
		ch.State = "nodata"
		ch.Note = capText + "; per-disk IOPS are not stored (vcenter per_disk off), so whether it runs at the cap is not known"
		return ch
	}
	ch = limitCheck(ch.Label, "%", pct, nil, iopsCapWarn, iopsCapBad)
	ch.Note = capText + "; " + on
	return ch
}

// dsCheck: free space on one datastore (lower is worse).
func (c *vmConfData) dsCheck(ds string) Check {
	ch := Check{Label: "Datastore free space", Unit: "%", Warn: dsFreeWarn, Bad: dsFreeBad, State: "nodata"}
	free, okF := c.free[ds]
	capac, okC := c.capac[ds]
	if !okF || !okC || capac <= 0 {
		ch.Note = "not reported by vCenter"
		return ch
	}
	pct := math.Round(1000*free/capac) / 10
	ch.Now = &pct
	ch.Note = fmt.Sprintf("%s free of %s", sizeText(free), sizeText(capac))
	switch {
	case pct < dsFreeBad || free < dsFreeBadBytes:
		ch.State = "bad"
		ch.Note += ": thin disks, snapshots and swap files that grow stop the VMs on it when it fills"
	case pct < dsFreeWarn:
		ch.State = "warn"
	default:
		ch.State = "ok"
	}
	return ch
}

// vmConfVerdict rules the VM configuration causes in, after the SAN rules: a
// VM slow while its array is measured (precise host causes, before host-wide).
func vmConfVerdict(d *Diagnosis, vmNow *float64, find func(k, label string, states ...string) (*DiagItem, *Check), set func(key, code, title, detail string, next ...string)) {
	if !hopsRead(d, arrayHops...) {
		return // the array is not measured: "the SAN is not" would be a guess
	}
	if it, c := find("vm-config", "Memory swapped in", "bad", "warn"); it != nil {
		set("vm-config", "host-vm-swap", fmt.Sprintf("%s waits for its own memory: ESXi reads it back from disk at %s", it.Name, kbpsText(c.Now)),
			fmt.Sprintf("ESXi has swapped part of the VM's memory to its swap file on the datastore (%s), so the guest stalls on disk reads of its own RAM; from inside it looks like slow storage. The VM sees %s while the array answers normally.", c.Note, msText(vmNow)),
			"Remove the VM's memory limit (or a reservation smaller than what it uses), or vMotion it to a host with free memory.",
			"Check the host's other VMs for ballooning: the host is short of RAM; add memory or move VMs off it.")
	}
	if it, c := find("vm-config", "Running on a snapshot", "bad", "warn"); it != nil {
		set("vm-config", "host-vm-snapshot", fmt.Sprintf("%s runs on a snapshot: %s delta disk%s deep", it.Name, num(c.Now), plural(int(deref(c.Now)))),
			fmt.Sprintf("Every write goes to a growing delta file and reads may walk the chain (%s). The VM sees %s while the array answers normally. Removing the snapshot later stuns the VM briefly.", c.Note, msText(vmNow)),
			"Ask the backup or application owner, then delete or consolidate the snapshots at a quiet hour (Snapshots > Delete All, or Consolidate).",
			"Keep at most 2-3 snapshots and none older than 72 hours; find the backup job that left them.")
	}
	if it, c := find("vm-config", "Disk IOPS limit used", "bad"); it != nil {
		set("vm-config", "host-vm-iops-limit", fmt.Sprintf("%s is held back by an IOPS limit on its disk in vCenter", it.Name),
			fmt.Sprintf("Its disk is %s (%s of the limit): ESXi holds its I/O back in its own queue, so the VM sees %s while the array is nearly idle. A setting, not a fault; the vSphere 8 client no longer shows per-disk limits.", c.Note, pctText(c.Now), msText(vmNow)),
			"Remove or raise the limit: Get-VM | Get-VMResourceConfiguration | Set-VMResourceConfiguration -Disk <disk> -DiskLimitIOPerSecond -1 (or the storage policy that sets it).",
			"Ask who set it and why: limits are often left over from a noisy-neighbour fix.")
	}
	if it, c := find("vm-config", "Datastore free space", "bad"); it != nil {
		set("vm-config", "host-ds-full", fmt.Sprintf("Datastore %s is %s full", it.Name, pctText(vmcF(100-deref(c.Now)))),
			fmt.Sprintf("%s. When a thin disk, a snapshot delta or a swap file cannot grow, ESXi pauses the VM (\"no more space for virtual disk\"); the VM sees %s.", strings.ToUpper(c.Note[:1])+c.Note[1:], msText(vmNow)),
			"Free space now: delete old snapshots, Storage vMotion VMs to another datastore, or grow the LUN and the VMFS.",
			"Check the array pool behind it has room before growing the LUN.")
	}
}

func vmcF(v float64) *float64 { return &v }

func hoursText(h float64) string {
	if h < 48 {
		return fmt.Sprintf("%.0f h", h)
	}
	return fmt.Sprintf("%.0f days", h/24)
}

func mbText(mb float64) string {
	if mb >= 1024 {
		return fmt.Sprintf("%.1f GB", mb/1024)
	}
	return fmt.Sprintf("%.0f MB", mb)
}

func kbpsText(v *float64) string {
	if v == nil {
		return "unknown"
	}
	if *v >= 1024 {
		return fmt.Sprintf("%.1f MB/s", *v/1024)
	}
	return fmt.Sprintf("%.0f KB/s", *v)
}
