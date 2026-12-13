package vcenter

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/types"
)

// LiveWindow is how far back a live read of one VM goes: the last 15
// real-time samples (20 s each).
const LiveWindow = 5 * time.Minute

// LiveHour is the longest live read: real-time (20 s) samples stay on the
// hosts for about an hour, older ones only as 5-minute rollups. The VM
// chart's 1 h view asks this (180 samples, still one QueryPerf call).
const LiveHour = time.Hour

// LiveVM is one VM's last 5 minutes at 20-second resolution, read on demand.
type LiveVM struct {
	VC, VM, MOID, Host string
	Source             string // the vcenter source that answered
	Disks              []LiveDisk
	Points             []LivePoint // CPU and memory
}

// LiveDisk is one virtual disk (scsi0:1, nvme0:0 ...).
type LiveDisk struct {
	Disk, Datastore, RDM string
	Points               []LiveDiskPoint
}

// LiveDiskPoint is one 20-second sample of a disk. nil: vCenter had none.
type LiveDiskPoint struct {
	T                   time.Time
	ReadMs, WriteMs     *float64
	ReadIOPS, WriteIOPS *float64
	ReadKBps, WriteKBps *float64
}

// LivePoint is one 20-second sample of the VM's CPU and memory.
type LivePoint struct {
	T                     time.Time
	CPUReadyPct, CPUPct   *float64
	MemActiveMB, MemConMB *float64
	BalloonMB, SwappedMB  *float64
}

// ErrNoVM: this vCenter's inventory has no such VM.
var ErrNoVM = errors.New("no such VM in this vCenter")

// FindVM looks a VM up by moid or by name (case does not matter) in the
// last inventory; nil when there is none.
func (col *Collector) FindVM(vm string) *VM {
	inv := col.Inventory()
	if inv == nil {
		return nil
	}
	if v := inv.VMs[vm]; v != nil {
		return v
	}
	names, _ := inv.exportNames() // the topology's "name (moid)" of a repeated name
	for id, n := range names {
		if n == vm {
			return inv.VMs[id]
		}
	}
	for _, v := range inv.VMs {
		if strings.EqualFold(v.Name, vm) {
			return v
		}
	}
	return nil
}

// Live reads one VM's last 5 minutes of 20-second samples: one QueryPerf
// call on the source's own session and call budget.
func (col *Collector) Live(ctx context.Context, vm string, now time.Time) (*LiveVM, error) {
	return col.LiveFor(ctx, vm, now, LiveWindow)
}

// LiveFor is Live over the last window (LiveWindow up to LiveHour).
func (col *Collector) LiveFor(ctx context.Context, vm string, now time.Time, window time.Duration) (*LiveVM, error) {
	window = min(max(window, LiveWindow), LiveHour)
	v := col.FindVM(vm)
	if v == nil {
		return nil, ErrNoVM
	}
	ps, err := col.setup(ctx)
	if err != nil {
		return nil, err
	}
	inv := col.Inventory()
	vmNames, _ := inv.exportNames()
	out := &LiveVM{VC: col.VC(), VM: pick(vmNames, v.MOID, v.Name), MOID: v.MOID, Source: col.c.src.Name}
	if h := inv.Hosts[v.Host]; h != nil {
		out.Host = h.Name
	}
	if v.Power != "poweredOn" {
		return out, nil // nothing to read; the page says the VM is off
	}
	ids := append(metricIDs(ps, vmDiskCounters, "*"), metricIDs(ps, vmCounters, "")...)
	spec := querySpec{entity: types.ManagedObjectReference{Type: "VirtualMachine", Value: v.MOID}, ids: ids}
	var res map[string]entityData
	err = col.c.Call(ctx, func(ctx context.Context, cl *vim25.Client, _ int) error {
		var err error
		res, err = queryPerf(ctx, cl, []querySpec{spec}, now.Add(-window), int32(window/(20*time.Second))+1)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("live read of %s: %w", v.Name, err)
	}
	d := res[v.MOID]
	liveFill(out, d, ps, v, inv)
	return out, nil
}

// liveFill turns one entity's answer into per-disk and VM points.
func liveFill(out *LiveVM, d entityData, ps *perfSetup, v *VM, inv *Inventory) {
	id := func(n string) int32 { return ps.ids[n] }
	get := func(c, inst string) *series { return d[metricKey{id(c), inst}] }
	disks := instances(d, id(cDiskRI))
	for _, x := range instances(d, id(cDiskRL)) {
		if !contains(disks, x) {
			disks = append(disks, x)
		}
	}
	times := sortedTimes(d)
	_, dsNames := inv.exportNames()
	dsName := func(moid string) string {
		if n := dsNames[moid]; n != "" && moid != "" {
			return n
		}
		return moid
	}
	for _, dk := range disks {
		ld := LiveDisk{Disk: dk}
		for _, vd := range v.Disks {
			if vd.Instance == dk {
				ld.Datastore, ld.RDM = dsName(vd.Datastore), vd.RDM
			}
		}
		for _, t := range times {
			ld.Points = append(ld.Points, LiveDiskPoint{T: t,
				ReadMs: num(get(cDiskRL, dk).at(t)), WriteMs: num(get(cDiskWL, dk).at(t)),
				ReadIOPS: num(get(cDiskRI, dk).at(t)), WriteIOPS: num(get(cDiskWI, dk).at(t)),
				ReadKBps: num(get(cDiskRK, dk).at(t)), WriteKBps: num(get(cDiskWK, dk).at(t))})
		}
		out.Disks = append(out.Disks, ld)
	}
	cpus := float64(max(v.NumCPU, 1))
	scale := func(x, f float64) *float64 { return num(x * f) }
	for _, t := range times {
		out.Points = append(out.Points, LivePoint{T: t,
			CPUReadyPct: num(get(cCPUReady, "").readyPct(t, cpus)),
			CPUPct:      scale(get(cCPUUsage, "").at(t), 0.01),
			MemActiveMB: scale(get(cMemActive, "").at(t), 1.0/1024),
			MemConMB:    scale(get(cMemCons, "").at(t), 1.0/1024),
			BalloonMB:   scale(get(cMemBall, "").at(t), 1.0/1024),
			SwappedMB:   scale(get(cMemSwap, "").at(t), 1.0/1024)})
	}
}

// num is v rounded to 2 decimals, nil for NaN (JSON has no NaN).
func num(v float64) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	r := round2(v)
	return &r
}

// metricName is the VM's name in metric labels: the export's name when the
// cycle set it, else its own.
func (v *VM) metricName() string {
	if v.label != "" {
		return v.label
	}
	return v.Name
}

// metricName is the host's name in metric labels.
func (h *Host) metricName() string {
	if h.label != "" {
		return h.label
	}
	return h.Name
}
