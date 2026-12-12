package vcenter

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/methods"
	"github.com/vmware/govmomi/vim25/types"

	"github.com/peleg2312/sanset/internal/sources/vcenter/vcevents"
)

// vCenter events (docs/vcenter.md, "Events"): who reconfigured a VM's
// resource settings (a virtual disk's IOPS limit, CPU limit or reservation,
// memory, vCPUs) and who or what (DRS) moved it to another host, and when.
//
// One read-only EventManager.QueryEvents per cycle, filtered to four event
// types and to the window from the end of the last successful read (minus a
// two-minute overlap the event keys de-duplicate) to now: no-gap rule 3;
// vCenter keeps its events for weeks (30 days by default), so a missed
// window is read again by the next cycle. Times are the events' own
// createdTime (rule 2). QueryEvents answers at most 1,000 events, the
// newest; only when a window holds that many (the first read of a busy
// vCenter, or after an outage) is it paged oldest first with a history
// collector of this session (CreateCollectorForEvents, RewindCollector,
// ReadNextEvents, DestroyCollector), at most eventsMaxPages pages a cycle;
// the read then ends at the last event read and the next cycle goes on
// from there. Every call goes through the source's budget like the rest.

// eventTypes are the only events asked for.
var eventTypes = []string{"VmReconfiguredEvent", "VmMigratedEvent", "DrsVmMigratedEvent", "VmRelocatedEvent"}

const (
	eventsPage     = 1000            // QueryEvents' own cap; ReadNextEvents' largest page
	eventsMaxPages = 10              // history-collector pages per cycle (10,000 events)
	eventsOverlap  = 2 * time.Minute // re-read before the last end: vCenter commits events a little late, clocks differ
	eventsFirst    = 24 * time.Hour  // the first read of a source
)

// eventsOn says whether the source reads events (vcenter.events, default on).
func (col *Collector) eventsOn() bool {
	o := col.opt().Events
	return col.eventsDir() != "" && (o == nil || *o)
}

func (col *Collector) eventsDir() string {
	if col.EventsDir != "" {
		return col.EventsDir
	}
	return col.Dir
}

// eventWindow is where this read starts.
func eventWindow(readTo, now time.Time) time.Time {
	from := readTo.Add(-eventsOverlap)
	if readTo.IsZero() {
		from = now.Add(-eventsFirst)
	}
	if oldest := now.Add(-vcevents.Keep); from.Before(oldest) {
		from = oldest // older events would leave the file at once
	}
	return from
}

// readEvents reads the events since the last read and saves them; it
// returns how many were new. prev is the inventory before this cycle's
// sync (read at prevAt), for the old values a reconfiguration replaced;
// cur names disks and hosts.
func (col *Collector) readEvents(ctx context.Context, now time.Time, vc string, prev *Inventory, prevAt time.Time, cur *Inventory) (int, time.Time, error) {
	src := col.c.src
	f, err := vcevents.Load(col.eventsDir(), src.Name)
	if err != nil || f == nil {
		f = &vcevents.File{Source: src.Name} // a broken file is replaced
	}
	from := eventWindow(f.ReadTo, now)
	raw, readTo, err := col.queryEvents(ctx, from, now)
	if err != nil && len(raw) == 0 {
		return 0, f.ReadTo, err
	}
	evs := parseEvents(raw, prev, prevAt, cur)
	var added int
	f.Events, added = vcevents.Merge(f.Events, evs, now)
	f.Source, f.VC = src.Name, vc
	if readTo.After(f.ReadTo) {
		f.ReadTo = readTo
	}
	if serr := vcevents.Save(col.eventsDir(), f); serr != nil {
		return added, time.Time{}, serr // not saved: the next read starts from the old end again
	}
	return added, f.ReadTo, err
}

// queryEvents returns the window's events and how far they are complete:
// to when all were read, else the time of the last event read (the history
// collector pages oldest first, so what was read is a contiguous start).
func (col *Collector) queryEvents(ctx context.Context, from, to time.Time) ([]types.BaseEvent, time.Time, error) {
	filter := types.EventFilterSpec{EventTypeId: eventTypes, MaxCount: eventsPage, DisableFullMessage: types.NewBool(true),
		Time: &types.EventFilterSpecByTime{BeginTime: &from, EndTime: &to}}
	var out []types.BaseEvent
	readTo := time.Time{}
	err := col.c.Call(ctx, func(ctx context.Context, v *vim25.Client, _ int) error {
		out, readTo = nil, time.Time{}
		em := v.ServiceContent.EventManager
		if em == nil {
			return fmt.Errorf("vCenter has no EventManager")
		}
		res, err := methods.QueryEvents(ctx, v, &types.QueryEvents{This: *em, Filter: filter})
		if err != nil {
			return err
		}
		if len(res.Returnval) < eventsPage {
			out, readTo = res.Returnval, to
			return nil
		}
		// A full page: the newest 1,000 only. Page the window oldest first.
		return pageEvents(ctx, v, *em, filter, to, &out, &readTo)
	})
	return out, readTo, err
}

// pageEvents reads the window with a history collector, oldest first.
func pageEvents(ctx context.Context, v *vim25.Client, em types.ManagedObjectReference, filter types.EventFilterSpec, to time.Time,
	out *[]types.BaseEvent, readTo *time.Time) error {
	cr, err := methods.CreateCollectorForEvents(ctx, v, &types.CreateCollectorForEvents{This: em, Filter: filter})
	if err != nil {
		return err
	}
	hc := cr.Returnval
	defer func() { // the collector is this session's own; vCenter drops it with the session anyway
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, _ = methods.DestroyCollector(dctx, v, &types.DestroyCollector{This: hc})
	}()
	if _, err := methods.RewindCollector(ctx, v, &types.RewindCollector{This: hc}); err != nil {
		return err
	}
	for range eventsMaxPages {
		r, err := methods.ReadNextEvents(ctx, v, &types.ReadNextEvents{This: hc, MaxCount: eventsPage})
		if err != nil {
			return err
		}
		*out = append(*out, r.Returnval...)
		for _, e := range r.Returnval {
			if t := e.GetEvent().CreatedTime; t.After(*readTo) {
				*readTo = t
			}
		}
		if len(r.Returnval) < eventsPage {
			*readTo = to
			return nil
		}
	}
	return nil // more than eventsMaxPages pages: the next cycle goes on from the last event read
}

// parseEvents turns vCenter's events into the saved form; events of other
// types, and reconfigurations that changed no setting SANset shows, are
// left out (a backup proxy's disk hot-add is a reconfiguration too).
func parseEvents(raw []types.BaseEvent, prev *Inventory, prevAt time.Time, cur *Inventory) []vcevents.Event {
	var out []vcevents.Event
	for _, be := range raw {
		e := be.GetEvent()
		x := vcevents.Event{Key: int64(e.Key), At: e.CreatedTime.UTC(), User: e.UserName}
		if e.Vm != nil {
			x.VM, x.MOID = e.Vm.Name, e.Vm.Vm.Value
		}
		if e.Host != nil {
			x.Host = e.Host.Name
		}
		if x.VM == "" {
			continue
		}
		switch ev := be.(type) {
		case *types.VmReconfiguredEvent:
			x.Kind, x.Type = vcevents.KindReconfigure, "VmReconfiguredEvent"
			x.Changes = reconfigChanges(ev, x.MOID, prev, prevAt, cur)
			if len(x.Changes) == 0 {
				continue
			}
		case *types.DrsVmMigratedEvent:
			x.Kind, x.Type, x.FromHost = vcevents.KindVMotion, "DrsVmMigratedEvent", ev.SourceHost.Name
		case *types.VmMigratedEvent:
			x.Kind, x.Type, x.FromHost = vcevents.KindVMotion, "VmMigratedEvent", ev.SourceHost.Name
		case *types.VmRelocatedEvent:
			x.Kind, x.Type, x.FromHost = vcevents.KindRelocate, "VmRelocatedEvent", ev.SourceHost.Name
			if ev.SourceDatastore != nil {
				x.FromDS = ev.SourceDatastore.Name
			}
			if e.Ds != nil {
				x.ToDS = e.Ds.Name
			}
		default:
			continue
		}
		out = append(out, x)
	}
	return out
}

// reModified is one line of a VmReconfiguredEvent's configChanges.modified
// (vSphere 6.7 and later): "config.hardware.device(2001).storageIOAllocation.limit: -1 -> 150; ".
var reModified = regexp.MustCompile(`(?m)^\s*([A-Za-z0-9_.()]+):\s*(.*?)\s*->\s*(.*?)\s*;?\s*$`)

var reDevice = regexp.MustCompile(`^config\.hardware\.device\((\d+)\)\.storageIOAllocation\.limit$`)

// settings SANset shows, by configChanges path: label and unit.
var settingPaths = map[string][2]string{
	"config.cpuAllocation.limit":          {"CPU limit", " MHz"},
	"config.cpuAllocation.reservation":    {"CPU reservation", " MHz"},
	"config.memoryAllocation.limit":       {"memory limit", " MB"},
	"config.memoryAllocation.reservation": {"memory reservation", " MB"},
	"config.hardware.memoryMB":            {"memory", " MB"},
	"config.hardware.numCPU":              {"vCPUs", ""},
}

// reconfigChanges lists the settings a reconfiguration changed: from the
// event's configChanges (old and new value, vSphere 6.7+) when it has them,
// else from its configSpec (new value) with the old value from the
// inventory read before the event.
func reconfigChanges(ev *types.VmReconfiguredEvent, moid string, prev *Inventory, prevAt time.Time, cur *Inventory) []vcevents.Change {
	diskName := func(key int32) string {
		for _, inv := range []*Inventory{cur, prev} {
			if inv == nil {
				continue
			}
			if v := inv.VMs[moid]; v != nil {
				for _, d := range v.Disks {
					if d.Key == key && d.Instance != "" {
						return d.Instance
					}
				}
			}
		}
		return fmt.Sprintf("key %d", key)
	}
	var out []vcevents.Change
	seen := map[string]bool{}
	add := func(c vcevents.Change) {
		if !seen[c.What] {
			seen[c.What] = true
			out = append(out, c)
		}
	}
	if cc := ev.ConfigChanges; cc != nil {
		for _, m := range reModified.FindAllStringSubmatch(cc.Modified, -1) {
			p, from, to := m[1], m[2], m[3]
			if d := reDevice.FindStringSubmatch(p); d != nil {
				k, _ := strconv.ParseInt(d[1], 10, 32)
				n := diskName(int32(k))
				add(vcevents.Change{What: "disk " + n + " IOPS limit", From: limitText(from, ""), To: limitText(to, ""), Disk: n})
				continue
			}
			if s, ok := settingPaths[p]; ok {
				add(vcevents.Change{What: s[0], From: limitText(from, s[1]), To: limitText(to, s[1])})
			}
		}
	}
	// The spec: what was set (the event may lack configChanges, or name a
	// setting there in a form not read above).
	var pv *VM
	if prev != nil && !prevAt.IsZero() && ev.CreatedTime.After(prevAt) {
		pv = prev.VMs[moid] // read before the event: its values are the old ones
	}
	spec := ev.ConfigSpec
	for _, dc := range spec.DeviceChange {
		c := dc.GetVirtualDeviceConfigSpec()
		if c.Operation != types.VirtualDeviceConfigSpecOperationEdit {
			continue // a disk added or removed is not a limit change
		}
		d, ok := c.Device.(*types.VirtualDisk)
		if !ok || d.StorageIOAllocation == nil || d.StorageIOAllocation.Limit == nil {
			continue
		}
		n := diskName(d.Key)
		ch := vcevents.Change{What: "disk " + n + " IOPS limit", To: limitNum(*d.StorageIOAllocation.Limit, ""), Disk: n}
		if pv != nil {
			for _, od := range pv.Disks {
				if od.Key == d.Key {
					ch.From = limitNum(od.IOPSLimit, "")
				}
			}
		}
		if ch.From != ch.To {
			add(ch)
		}
	}
	if a := spec.CpuAllocation; a != nil {
		if a.Limit != nil {
			ch := vcevents.Change{What: "CPU limit", To: limitNum(*a.Limit, " MHz")}
			if pv != nil {
				ch.From = limitNum(pv.CPULimitMHz, " MHz")
			}
			if ch.From != ch.To {
				add(ch)
			}
		}
		if a.Reservation != nil {
			ch := vcevents.Change{What: "CPU reservation", To: fmt.Sprintf("%d MHz", *a.Reservation)}
			if pv != nil {
				ch.From = fmt.Sprintf("%d MHz", pv.CPUReservMHz)
			}
			if ch.From != ch.To {
				add(ch)
			}
		}
	}
	if a := spec.MemoryAllocation; a != nil {
		if a.Limit != nil {
			add(vcevents.Change{What: "memory limit", To: limitNum(*a.Limit, " MB")})
		}
		if a.Reservation != nil {
			add(vcevents.Change{What: "memory reservation", To: fmt.Sprintf("%d MB", *a.Reservation)})
		}
	}
	if spec.MemoryMB > 0 {
		ch := vcevents.Change{What: "memory", To: fmt.Sprintf("%d MB", spec.MemoryMB)}
		if pv != nil && pv.MemMB > 0 {
			ch.From = fmt.Sprintf("%d MB", pv.MemMB)
		}
		if ch.From != ch.To {
			add(ch)
		}
	}
	if spec.NumCPUs > 0 {
		ch := vcevents.Change{What: "vCPUs", To: strconv.Itoa(int(spec.NumCPUs))}
		if pv != nil && pv.NumCPU > 0 {
			ch.From = strconv.Itoa(int(pv.NumCPU))
		}
		if ch.From != ch.To {
			add(ch)
		}
	}
	return out
}

// limitNum: -1 (vSphere's "no limit") and 0 in the inventory are unlimited.
func limitNum(n int64, unit string) string {
	if n <= 0 {
		return "unlimited"
	}
	return strconv.FormatInt(n, 10) + unit
}

// limitText reads a configChanges value ("-1", "150", "<unset>").
func limitText(s, unit string) string {
	s = strings.Trim(strings.TrimSpace(s), `"`)
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n < 0 {
			return "unlimited"
		}
		return strconv.FormatInt(n, 10) + unit
	}
	if s == "" || strings.EqualFold(s, "<unset>") || strings.EqualFold(s, "unset") {
		return "unlimited"
	}
	return s
}
