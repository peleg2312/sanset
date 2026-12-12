package sim

import (
	"fmt"
	"hash/fnv"
	"net/http"
	"slices"
	"time"

	"github.com/vmware/govmomi/vim25/types"
)

// The fake vCenter's events (the vcenter source's events read,
// internal/sources/vcenter/events.go): a deterministic stream, one slot
// every VCEventEvery. Every other slot is empty; of every 5 events, one
// VmReconfiguredEvent (the first disk's IOPS limit set to 150, by a user),
// one VmMigratedEvent (a user's vMotion), three DrsVmMigratedEvent. 30
// events an hour at the default minute (a busy DRS cluster), spread evenly
// so any 5-minute window holds 2 or 3 of them, whatever the minute. The 6.7 fakes (idx%4 == 2) send no
// configChanges, as vCenter 6.7 before U1 does not, so the spec is read.
// QueryEvents answers the newest MaxCount (at most 1,000), as vCenter does;
// a history collector pages the window oldest first.

// VCEventEvery is the slot of the fake event stream (tests lower it to
// force a full QueryEvents page and the paged read).
var VCEventEvery = time.Minute

type fvcEvColl struct {
	evs []types.BaseEvent
	pos int
}

// fvcEventsCap is vCenter's QueryEvents and ReadNextEvents limit.
const fvcEventsCap = 1000

func (f *fakeVC) eventCall(w http.ResponseWriter, s *fvcSession, sess, name string, req any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s.evc == nil {
		s.evc = map[string]*fvcEvColl{}
	}
	switch q := req.(type) {
	case *types.QueryEvents:
		evs := f.events(q.Filter)
		n := int(q.Filter.MaxCount)
		if n <= 0 || n > fvcEventsCap {
			n = fvcEventsCap
		}
		if len(evs) > n {
			evs = evs[len(evs)-n:] // the newest, as vCenter
		}
		writeVim(w, &fvcResponse{name, &types.QueryEventsResponse{Returnval: evs}}, 200)
	case *types.CreateCollectorForEvents:
		f.next++
		id := fmt.Sprintf("session[%s]evc-%d", sess, f.next)
		s.evc[id] = &fvcEvColl{evs: f.events(q.Filter)}
		writeVim(w, &fvcResponse{name, &types.CreateCollectorForEventsResponse{Returnval: ref("EventHistoryCollector", id)}}, 200)
	case *types.RewindCollector:
		if c := s.evc[q.This.Value]; c != nil {
			c.pos = 0
		}
		writeVim(w, &fvcResponse{name, nil}, 200)
	case *types.ReadNextEvents:
		c := s.evc[q.This.Value]
		if c == nil {
			vimFault(w, "no such collector", &types.ManagedObjectNotFound{Obj: q.This})
			return
		}
		n := min(int(q.MaxCount), fvcEventsCap)
		end := min(c.pos+n, len(c.evs))
		page := c.evs[c.pos:end]
		c.pos = end
		writeVim(w, &fvcResponse{name, &types.ReadNextEventsResponse{Returnval: page}}, 200)
	case *types.DestroyCollector:
		delete(s.evc, q.This.Value)
		writeVim(w, &fvcResponse{name, nil}, 200)
	}
}

// events lists the stream's events in the filter's window and types,
// oldest first.
func (f *fakeVC) events(fs types.EventFilterSpec) []types.BaseEvent {
	if len(f.vms) == 0 || len(f.hosts) < 2 {
		return nil
	}
	now := f.now()
	begin, end := now.Add(-30*24*time.Hour), now // vCenter keeps 30 days
	if fs.Time != nil {
		if fs.Time.BeginTime != nil && fs.Time.BeginTime.After(begin) {
			begin = *fs.Time.BeginTime
		}
		if fs.Time.EndTime != nil && fs.Time.EndTime.Before(end) {
			end = *fs.Time.EndTime
		}
	}
	step := VCEventEvery
	if step <= 0 {
		step = time.Minute
	}
	var out []types.BaseEvent
	for i := (begin.UnixNano() + int64(step) - 1) / int64(step); i*int64(step) <= end.UnixNano(); i++ {
		at := time.Unix(0, i*int64(step)).UTC()
		if at.Before(begin) {
			continue
		}
		e := f.event(i, at)
		if e == nil {
			continue
		}
		if len(fs.EventTypeId) > 0 && !slices.Contains(fs.EventTypeId, eventTypeName(e)) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func eventTypeName(e types.BaseEvent) string {
	switch e.(type) {
	case *types.VmReconfiguredEvent:
		return "VmReconfiguredEvent"
	case *types.DrsVmMigratedEvent:
		return "DrsVmMigratedEvent"
	case *types.VmMigratedEvent:
		return "VmMigratedEvent"
	case *types.VmRelocatedEvent:
		return "VmRelocatedEvent"
	}
	return ""
}

// event is slot i's event, nil for an empty slot.
func (f *fakeVC) event(i int64, at time.Time) types.BaseEvent {
	if i%2 != 0 {
		return nil
	}
	kind := (i / 2) % 5
	h := fnv.New32a()
	fmt.Fprintf(h, "%s/%d", f.vc, i)
	x := int(h.Sum32())
	vi := x % len(f.vms)
	v := f.vms[vi]
	vmArg := &types.VmEventArgument{EntityEventArgument: types.EntityEventArgument{Name: v.Name}, Vm: ref("VirtualMachine", f.vmID[vi])}
	host := func(name string) *types.HostEventArgument {
		return &types.HostEventArgument{EntityEventArgument: types.EntityEventArgument{Name: name}, Host: ref("HostSystem", f.hostID[name])}
	}
	to := v.Host
	if to == "" {
		to = f.hosts[0].Name
	}
	from := f.hosts[(x/7)%len(f.hosts)].Name
	if from == to {
		from = f.hosts[(x/7+1)%len(f.hosts)].Name
	}
	base := types.Event{Key: int32(i % (1 << 31)), ChainId: int32(i % (1 << 31)), CreatedTime: at, Vm: vmArg, Host: host(to)}
	switch kind {
	case 0:
		base.UserName = `CORP\vmadmin`
		lim := int64(150)
		ev := &types.VmReconfiguredEvent{VmEvent: types.VmEvent{Event: base}}
		ev.ConfigSpec.DeviceChange = []types.BaseVirtualDeviceConfigSpec{&types.VirtualDeviceConfigSpec{Operation: types.VirtualDeviceConfigSpecOperationEdit,
			Device: &types.VirtualDisk{VirtualDevice: types.VirtualDevice{Key: 2001}, StorageIOAllocation: &types.StorageIOAllocationInfo{Limit: &lim}}}}
		if f.idx%4 != 2 {
			ev.ConfigChanges = &types.ChangesInfoEventArgument{Modified: "config.hardware.device(2001).storageIOAllocation.limit: -1 -> 150; \n"}
		}
		return ev
	case 1:
		base.UserName = `CORP\vmadmin`
		return &types.VmMigratedEvent{VmEvent: types.VmEvent{Event: base}, SourceHost: *host(from)}
	}
	return &types.DrsVmMigratedEvent{VmMigratedEvent: types.VmMigratedEvent{VmEvent: types.VmEvent{Event: base}, SourceHost: *host(from)}}
}
