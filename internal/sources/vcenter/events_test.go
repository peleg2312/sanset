package vcenter

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vmware/govmomi/vim25/types"
	"github.com/vmware/govmomi/vim25/xml"

	"github.com/peleg2312/sanset/internal/sim"
	"github.com/peleg2312/sanset/internal/sources/vcenter/vcevents"
)

// The events fixture parses to what the change history shows: who, when
// (vCenter's own time), which disk's limit from what to what, moves with
// both hosts; a disk hot-add and other event types are left out.
func TestParseEventsFixture(t *testing.T) {
	b, err := os.ReadFile("testdata/queryevents.xml")
	if err != nil {
		t.Fatal(err)
	}
	dec := xml.NewDecoder(strings.NewReader(string(b)))
	dec.TypeFunc = types.TypeFunc()
	var res types.QueryEventsResponse
	if err := dec.Decode(&res); err != nil {
		t.Fatal(err)
	}
	if len(res.Returnval) != 7 {
		t.Fatalf("%d events decoded", len(res.Returnval))
	}
	// The inventory names disk 2001 scsi0:1; db-0193 had no CPU limit and 8 GB.
	inv := &Inventory{VMs: map[string]*VM{
		"vm-4410": {MOID: "vm-4410", Name: "app-2272", Disks: []Disk{{Key: 2000, Instance: "scsi0:0"}, {Key: 2001, Instance: "scsi0:1"}}},
		"vm-4502": {MOID: "vm-4502", Name: "db-0193", MemMB: 8192, NumCPU: 4},
	}}
	got := parseEvents(res.Returnval, inv, time.Date(2026, 12, 10, 20, 0, 0, 0, time.UTC), inv)
	want := []struct {
		key  int64
		at   string
		kind string
		text string
	}{
		{918211, "2026-12-10T20:25:03Z", vcevents.KindReconfigure, `Reconfigure VM by CORP\jdoe: disk scsi0:1 IOPS limit unlimited → 150`},
		{918300, "2026-12-10T21:02:44Z", vcevents.KindReconfigure, `Reconfigure VM by CORP\automation: CPU limit unlimited → 2000 MHz; memory 8192 MB → 16384 MB`},
		{918320, "2026-12-10T21:10:15Z", vcevents.KindVMotion, "vMotion by DRS: host esx-r35-11.corp.local → esx-r35-16.corp.local"},
		{918325, "2026-12-10T21:12:40Z", vcevents.KindVMotion, `vMotion by CORP\jdoe: host esx-r35-16.corp.local → esx-r35-04.corp.local`},
		{918330, "2026-12-10T21:15:00Z", vcevents.KindRelocate, `Relocate VM by CORP\jdoe: host esx-r35-02.corp.local → esx-r35-04.corp.local, datastore ds-prod-07 → ds-prod-09`},
	}
	if len(got) != len(want) {
		for _, e := range got {
			t.Logf("%d %s", e.Key, e.Text())
		}
		t.Fatalf("%d events kept, want %d", len(got), len(want))
	}
	for i, w := range want {
		e := got[i]
		if e.Key != w.key || e.At.Format(time.RFC3339) != w.at || e.Kind != w.kind || e.Text() != w.text {
			t.Errorf("event %d: %d %s %s %q\nwant %d %s %s %q", i, e.Key, e.At.Format(time.RFC3339), e.Kind, e.Text(), w.key, w.at, w.kind, w.text)
		}
	}
	if d := got[0].Changes[0].Disk; d != "scsi0:1" {
		t.Errorf("disk %q", d)
	}
}

// Without configChanges (vCenter 6.7 GA) the spec says the new value and
// the inventory read before the event the old one; an inventory read after
// the event is not used for "from".
func TestReconfigFromSpec(t *testing.T) {
	lim, cpu := int64(150), int64(1500)
	at := time.Date(2026, 12, 10, 20, 25, 0, 0, time.UTC)
	ev := &types.VmReconfiguredEvent{VmEvent: types.VmEvent{Event: types.Event{Key: 7, CreatedTime: at, UserName: "u",
		Vm: &types.VmEventArgument{EntityEventArgument: types.EntityEventArgument{Name: "vm1"}, Vm: types.ManagedObjectReference{Type: "VirtualMachine", Value: "vm-1"}}}}}
	ev.ConfigSpec.DeviceChange = []types.BaseVirtualDeviceConfigSpec{&types.VirtualDeviceConfigSpec{Operation: types.VirtualDeviceConfigSpecOperationEdit,
		Device: &types.VirtualDisk{VirtualDevice: types.VirtualDevice{Key: 2001}, StorageIOAllocation: &types.StorageIOAllocationInfo{Limit: &lim}}}}
	ev.ConfigSpec.CpuAllocation = &types.ResourceAllocationInfo{Limit: &cpu}
	inv := &Inventory{VMs: map[string]*VM{"vm-1": {MOID: "vm-1", Name: "vm1", CPULimitMHz: 0, Disks: []Disk{{Key: 2001, Instance: "scsi0:1", IOPSLimit: 300}}}}}
	for _, tc := range []struct {
		name   string
		prevAt time.Time
		want   string
	}{
		{"inventory before the event", at.Add(-5 * time.Minute), "Reconfigure VM by u: disk scsi0:1 IOPS limit 300 → 150; CPU limit unlimited → 1500 MHz"},
		{"inventory after the event", at.Add(time.Minute), "Reconfigure VM by u: disk scsi0:1 IOPS limit set to 150; CPU limit set to 1500 MHz"},
		{"no inventory time", time.Time{}, "Reconfigure VM by u: disk scsi0:1 IOPS limit set to 150; CPU limit set to 1500 MHz"},
	} {
		got := parseEvents([]types.BaseEvent{ev}, inv, tc.prevAt, inv)
		if len(got) != 1 || got[0].Text() != tc.want {
			t.Errorf("%s: %+v", tc.name, got)
		}
	}
}

func TestEventWindow(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name         string
		readTo, want time.Time
	}{
		{"first read: a day", time.Time{}, now.Add(-24 * time.Hour)},
		{"from the last end, with overlap", now.Add(-5 * time.Minute), now.Add(-7 * time.Minute)},
		{"after an outage: the whole gap", now.Add(-3 * 24 * time.Hour), now.Add(-3*24*time.Hour - 2*time.Minute)},
		{"never further back than the file keeps", now.Add(-30 * 24 * time.Hour), now.Add(-vcevents.Keep)},
	} {
		if got := eventWindow(tc.readTo, now); !got.Equal(tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// fakeClock is a settable clock shared by the fake vCenter and the test.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

// Cycles against the fake vCenter: the first reads a day of events, the
// next only the window since (one QueryEvents call), no event twice, and
// the source's own times.
func TestEventsCycles(t *testing.T) {
	clk := &fakeClock{t: time.Now().UTC().Truncate(time.Minute)}
	e := sim.New(sim.Small, 1)
	srv := httptest.NewTLSServer(e.VCenterAt(0, clk.now))
	defer srv.Close()
	cl, err := New(simSource(t, "vc-a", srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(cl)
	col.Dir = t.TempDir()
	ctx := context.Background()
	defer col.Close(ctx)
	r, err := col.Cycle(ctx, clk.t)
	if err != nil {
		t.Fatal(err)
	}
	r.Commit()
	if strings.Contains(r.Pull.Warn, "events") {
		t.Fatalf("warn: %s", r.Pull.Warn)
	}
	f, err := vcevents.Load(col.Dir, "vc-a")
	if err != nil || f == nil {
		t.Fatal(f, err)
	}
	// 24 h at one event every other minute, give or take the window's ends.
	if n := len(f.Events); n < 700 || n > 722 || r.Events != n {
		t.Fatalf("%d events after the first read (cycle says %d)", n, r.Events)
	}
	if !f.ReadTo.Equal(clk.t) || f.VC == "" {
		t.Errorf("read_to %v vc %q", f.ReadTo, f.VC)
	}
	kinds := map[string]int{}
	for _, ev := range f.Events {
		kinds[ev.Kind]++
		if ev.At.After(clk.t) || ev.At.Before(clk.t.Add(-24*time.Hour)) || ev.At.Second() != 0 {
			t.Fatalf("event time %v is not the source's slot", ev.At)
		}
		if ev.Kind == vcevents.KindReconfigure && ev.Text() != `Reconfigure VM by CORP\vmadmin: disk scsi0:0 IOPS limit unlimited → 150` {
			t.Fatalf("reconfigure %q", ev.Text())
		}
	}
	if kinds[vcevents.KindReconfigure] == 0 || kinds[vcevents.KindVMotion] == 0 {
		t.Errorf("kinds %v", kinds)
	}
	first := len(f.Events)

	// Five minutes later: one QueryEvents call, only the new slots.
	clk.t = clk.t.Add(5 * time.Minute)
	before := cl.rt.MethodCalls("QueryEvents")
	r, err = col.Cycle(ctx, clk.t)
	if err != nil {
		t.Fatal(err)
	}
	r.Commit()
	if n := cl.rt.MethodCalls("QueryEvents") - before; n != 1 {
		t.Errorf("%d QueryEvents calls in a steady cycle", n)
	}
	if n := cl.rt.MethodCalls("CreateCollectorForEvents"); n != 0 {
		t.Errorf("%d history collectors for a small window", n)
	}
	f, _ = vcevents.Load(col.Dir, "vc-a")
	if got := len(f.Events) - first; got < 2 || got > 3 || r.Events != got {
		t.Errorf("%d new events in 5 minutes (cycle says %d), want 2-3", got, r.Events)
	}
	seen := map[int64]bool{}
	for _, ev := range f.Events {
		if seen[ev.Key] {
			t.Fatalf("event %d twice", ev.Key)
		}
		seen[ev.Key] = true
	}
	if lag := byName(r.State, "sanset_vcenter_events_lag_seconds"); len(lag) != 1 || lag[0].Value != 0 {
		t.Errorf("lag %+v", lag)
	}
}

// A window with more than QueryEvents' 1,000 events is paged oldest first
// with a history collector; past the page cap the read ends at the last
// event read and the next cycle goes on from there (no-gap rule 3).
func TestEventsPagedAndResumed(t *testing.T) {
	old := sim.VCEventEvery
	sim.VCEventEvery = 4 * time.Second // 24 h: 10,800 events, more than 10 pages
	defer func() { sim.VCEventEvery = old }()
	clk := &fakeClock{t: time.Now().UTC().Truncate(time.Minute)}
	e := sim.New(sim.Small, 1)
	srv := httptest.NewTLSServer(e.VCenterAt(0, clk.now))
	defer srv.Close()
	cl, err := New(simSource(t, "vc-a", srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(cl)
	col.Dir = t.TempDir()
	ctx := context.Background()
	defer col.Close(ctx)
	r, err := col.Cycle(ctx, clk.t)
	if err != nil {
		t.Fatal(err)
	}
	r.Commit()
	if c, d := cl.rt.MethodCalls("CreateCollectorForEvents"), cl.rt.MethodCalls("DestroyCollector"); c != 1 || d != 1 {
		t.Errorf("collectors created %d destroyed %d", c, d)
	}
	if n := cl.rt.MethodCalls("ReadNextEvents"); n != eventsMaxPages {
		t.Errorf("%d pages, want the cap %d", n, eventsMaxPages)
	}
	f, _ := vcevents.Load(col.Dir, "vc-a")
	if len(f.Events) != eventsMaxPages*eventsPage {
		t.Fatalf("%d events", len(f.Events))
	}
	if !f.ReadTo.Equal(f.Events[len(f.Events)-1].At) || !f.ReadTo.Before(clk.t) {
		t.Fatalf("read_to %v, last event %v", f.ReadTo, f.Events[len(f.Events)-1].At)
	}
	if lag := byName(r.State, "sanset_vcenter_events_lag_seconds"); len(lag) != 1 || lag[0].Value <= 0 {
		t.Errorf("lag %+v", lag)
	}
	// Next cycle: the rest of the day, contiguous, no event twice.
	clk.t = clk.t.Add(5 * time.Minute)
	r, err = col.Cycle(ctx, clk.t)
	if err != nil {
		t.Fatal(err)
	}
	f, _ = vcevents.Load(col.Dir, "vc-a")
	if !f.ReadTo.Equal(clk.t) {
		t.Fatalf("read_to %v after the second cycle, want %v", f.ReadTo, clk.t)
	}
	step := int64(sim.VCEventEvery)
	seen := map[int64]bool{}
	for i, ev := range f.Events {
		if seen[ev.Key] {
			t.Fatalf("event %d twice", ev.Key)
		}
		seen[ev.Key] = true
		if i > 0 {
			prev := f.Events[i-1].At.UnixNano() / step
			// every other slot carries an event: a gap is at most 2 slots
			if d := ev.At.UnixNano()/step - prev; d > 2 {
				t.Fatalf("gap of %d slots at %v", d, ev.At)
			}
		}
	}
}

// A failed read leaves read_to where it was, so the next cycle asks the
// whole window again; the cycle itself still succeeds with a warning.
func TestEventsFailureNoGap(t *testing.T) {
	clk := &fakeClock{t: time.Now().UTC().Truncate(time.Minute)}
	e := sim.New(sim.Small, 1)
	fail := true
	h := e.VCenterAt(0, clk.now)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if fail && strings.Contains(string(b), "<QueryEvents") {
			w.Header().Set("Content-Type", "text/xml")
			w.WriteHeader(500)
			io.WriteString(w, `<?xml version="1.0"?><soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/"><soapenv:Body><soapenv:Fault><faultcode>ServerFaultCode</faultcode><faultstring>internal error</faultstring></soapenv:Fault></soapenv:Body></soapenv:Envelope>`)
			return
		}
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	cl, err := New(simSource(t, "vc-a", srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(cl)
	col.Dir = t.TempDir()
	ctx := context.Background()
	defer col.Close(ctx)
	// A good first read, then a failed one.
	fail = false
	r, err := col.Cycle(ctx, clk.t)
	if err != nil {
		t.Fatal(err)
	}
	r.Commit()
	good := clk.t
	fail = true
	clk.t = clk.t.Add(5 * time.Minute)
	r, err = col.Cycle(ctx, clk.t)
	if err != nil {
		t.Fatalf("an events failure failed the cycle: %v", err)
	}
	r.Commit()
	if !strings.Contains(r.Pull.Warn, "vCenter events not read") {
		t.Errorf("warn %q", r.Pull.Warn)
	}
	f, _ := vcevents.Load(col.Dir, "vc-a")
	if !f.ReadTo.Equal(good) {
		t.Fatalf("read_to moved to %v on a failed read", f.ReadTo)
	}
	n := len(f.Events)
	// Recovered: the missed window comes in.
	fail = false
	clk.t = clk.t.Add(5 * time.Minute)
	r, _ = col.Cycle(ctx, clk.t)
	f, _ = vcevents.Load(col.Dir, "vc-a")
	if !f.ReadTo.Equal(clk.t) || len(f.Events)-n < 4 {
		t.Errorf("after recovery: read_to %v, %d new events", f.ReadTo, len(f.Events)-n)
	}
}

// vcenter.events: false reads nothing and writes no file.
func TestEventsOff(t *testing.T) {
	e := sim.New(sim.Small, 1)
	srv := httptest.NewTLSServer(e.VCenter(0))
	defer srv.Close()
	src := simSource(t, "vc-a", srv.URL)
	off := false
	src.VCenter.Events = &off
	cl, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(cl)
	col.Dir = t.TempDir()
	ctx := context.Background()
	defer col.Close(ctx)
	if _, err := col.Cycle(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := cl.rt.MethodCalls("QueryEvents"); n != 0 {
		t.Errorf("%d QueryEvents with events off", n)
	}
	if f, _ := vcevents.Load(col.Dir, "vc-a"); f != nil {
		t.Errorf("file written with events off")
	}
}
