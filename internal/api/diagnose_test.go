package api

import (
	"strings"
	"testing"
)

func TestHopWhyLead(t *testing.T) {
	busy := func(v float64, state string) []Check {
		return []Check{{Label: "Busy", Unit: "%", Now: &v, State: state}, {Label: "Queue depth used", Unit: "%", State: "nodata"}}
	}
	h := &DiagHop{Key: "fe", Items: []DiagItem{
		{Name: "FA-2D", Sub: "director, PowerMax 000120000412", Checks: busy(89, "bad")},
		{Name: "FA-4D", Sub: "director, PowerMax 000120000412", Checks: busy(91, "bad")},
		{Name: "FA-2D:4", Sub: "front-end port, PowerMax 000120000412", Checks: busy(93, "bad")},
		{Name: "FA-4D:4", Sub: "front-end port, PowerMax 000120000412", Checks: busy(85, "bad")},
		{Name: "FA-4D:5", Sub: "front-end port, PowerMax 000120000412", Checks: busy(80, "bad")},
		{Name: "FA-4D:6", Sub: "front-end port, PowerMax 000120000999", Checks: busy(99, "bad")}, // same name, another array
		{Name: "FA-1D:4", Sub: "front-end port, PowerMax 000120000412", Checks: busy(10, "ok")},
	}}
	for _, c := range []struct {
		name string
		lead *DiagItem
		want string
	}{
		{"no lead: the worst finding", nil, "FA-4D:6: Busy 99% (+5 more)"},
		{"lead director: its busiest own port first", &h.Items[1], "FA-4D:4: Busy 85% (+5 more)"},
		{"another lead director: its own port", &h.Items[0], "FA-2D:4: Busy 93% (+5 more)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := hopWhy(h, c.lead); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
	quiet := &DiagHop{Key: "fe", Items: []DiagItem{
		{Name: "FA-4D", Sub: "director, PowerMax 000120000412", Checks: busy(91, "bad")},
		{Name: "FA-2D:4", Sub: "front-end port, PowerMax 000120000412", Checks: busy(93, "bad")},
		{Name: "FA-4D:4", Sub: "front-end port, PowerMax 000120000412", Checks: busy(20, "ok")},
	}}
	if got := hopWhy(quiet, &quiet.Items[0]); got != "FA-4D: Busy 91% (+1 more)" {
		t.Errorf("director with no busy port: %q", got)
	}
}

func TestOnDirector(t *testing.T) {
	dir := &DiagItem{Name: "FA-4D", Sub: "director, PowerMax 000120000412"}
	for _, c := range []struct {
		item DiagItem
		want bool
	}{
		{DiagItem{Name: "FA-4D:4", Sub: "front-end port, PowerMax 000120000412"}, true},
		{DiagItem{Name: "FA-4D:4", Sub: "front-end port, PowerMax 000120000999"}, false},
		{DiagItem{Name: "FA-4DX:4", Sub: "front-end port, PowerMax 000120000412"}, false},
		{DiagItem{Name: "FA-4D", Sub: "director, PowerMax 000120000412"}, false},
	} {
		if got := onDirector(&c.item, dir); got != c.want {
			t.Errorf("%s %s: %v", c.item.Name, c.item.Sub, got)
		}
	}
}

// TestVerdictArraySideFault: a bad array-side fault wins as soon as the
// volume is off its normal, even when it carries under half the VM's latency
// (audit: vm08299, rebuild at 977 MB/s, volume 4.5 ms, VM 17.5 ms).
func TestVerdictArraySideFault(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	ck := func(label string, now float64, state string) Check {
		return Check{Label: label, Now: f(now), Normal: f(0.5), State: state}
	}
	item := func(name string, cs ...Check) DiagItem { return DiagItem{Name: name, Status: worst(cs), Checks: cs} }
	vmHop := func(others string) DiagHop {
		return DiagHop{Key: "vm", Layer: "VM and ESXi host", Items: []DiagItem{item("vm", Check{Label: "Other VMs on this host that are slow", Now: f(13), State: others, Note: "13 of the 13 other VMs on esx1 are slow"})}}
	}
	pf := func(vol, rebuild string, volMs float64) []DiagHop {
		return []DiagHop{vmHop("bad"),
			{Key: "pf-volume", Layer: "PowerFlex volume", Items: []DiagItem{item("vol1", ck("Write latency", volMs, vol), ck("Read latency", 0.5, "ok"))}},
			{Key: "pf-pool", Layer: "PowerFlex pool", Items: []DiagItem{item("SP1", ck("Rebuild traffic", 977, rebuild))}}}
	}
	na := func(lun string) []DiagHop {
		return []DiagHop{vmHop("bad"),
			{Key: "na-lun", Layer: "NetApp LUN", Items: []DiagItem{item("lun1", ck("Write latency", 3, lun))}},
			{Key: "na-node", Layer: "NetApp node", Items: []DiagItem{item("n1", ck("Node CPU headroom", 120, "bad"))}}}
	}
	for _, c := range []struct {
		name, want, title string
		hops              []DiagHop
	}{
		{"rebuild, volume warn and small share", "pf-rebuild", "", pf("warn", "bad", 4.5)},
		{"rebuild, volume bad", "pf-rebuild", "", pf("bad", "bad", 6.9)},
		{"no rebuild, small share: host", "host-wide", "Many VMs on this host are slow, and the SAN is not", pf("warn", "ok", 4.5)},
		{"rebuild, volume normal: host, but never 'SAN is not'", "host-wide", "Many VMs on this host are slow", pf("ok", "bad", 0.5)},
		{"ONTAP node bad, LUN warn and small share", "na-node", "", na("warn")},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &Diagnosis{VM: DiagVM{WriteNow: f(17.5), WriteNormal: f(1.6), Slow: true}, Hops: c.hops}
			v := diagVerdict(d)
			if v.Case != c.want || c.title != "" && v.Title != c.title {
				t.Errorf("got %s %q, want %s %q", v.Case, v.Title, c.want, c.title)
			}
		})
	}
}

// TestVerdictHostWideArrayUnread: every VM on the host slow while its
// storage group has no reading yet (cold start, Unisphere late) is not
// "the SAN is not": the host team would get a storage fault (UX round 5:
// vm19440, 20 ms on all 16 hosts of SG_CL-104, verdict blamed its host).
func TestVerdictHostWideArrayUnread(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	d := &Diagnosis{VM: DiagVM{WriteNow: f(31), Slow: true}, Hops: []DiagHop{
		{Key: "vm", Items: []DiagItem{{Name: "vm", Checks: []Check{
			{Label: "Other VMs on this host that are slow", Now: f(13), State: "bad", Note: "13 of the 13 other VMs on esx1 are slow"},
			{Label: "Outstanding I/O (queued in ESXi)", Now: f(40), State: "warn"}}}}},
		{Key: "group", Items: []DiagItem{{Name: "SG_1", Status: "nodata", Checks: []Check{{Label: "Write response", State: "nodata"}}}}},
	}}
	v := diagVerdict(d)
	if v.State != "nodata" || v.Case != "" || !strings.Contains(v.Title, "not measured yet") || !strings.Contains(v.Detail, "13 of the 13 other VMs on esx1 are slow") {
		t.Errorf("got %s %s %q %q", v.State, v.Case, v.Title, v.Detail)
	}
	d.Hops[1].Items[0].Checks[0] = Check{Label: "Write response", Now: f(0.4), State: "ok"}
	if v := diagVerdict(d); v.Case != "host-wide" {
		t.Errorf("array read and normal: got %s %q", v.Case, v.Title)
	}
}

// The host check names how many of the host's other VMs are slow without
// "too": the VM itself may not be slow (its page then read "Not slow now"
// next to "All 14 other VMs ... are slow too").
func TestHostChecksOthersNote(t *testing.T) {
	p := &platformData{host: "esx1", hostVMs: []string{"vc1/a", "vc1/b", "vc1/c"}, vi: vmIndex{"a": "vc1", "b": "vc1", "c": "vc1"},
		hostNow: map[string]float64{"vc1/a": 40, "vc1/b": 45, "vc1/c": 50, "vc2/a": 1}}
	cs := p.hostChecks()
	if got := cs[2].Note; got != "3 of the 3 other VMs on esx1 are slow" || cs[2].State != "bad" {
		t.Errorf("note %q state %s", got, cs[2].State)
	}
}

// TestStorageLatCheckNoNormal: in the first weeks (no 4-week normal yet) an
// array-side object from 2 ms is off normal, so a rebuild with its volume at
// 3-4 ms is named instead of blaming the host (diagnosis accuracy test,
// sansim bad day: 13 of 63 VMs on rebuilding PowerFlex went to host-wide).
func TestStorageLatCheckNoNormal(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, c := range []struct {
		now   float64
		norm  *float64
		want  string
		vmWnt string // latCheck, which the VM itself keeps
	}{
		{1.2, nil, "ok", "ok"},
		{2, nil, "warn", "ok"},
		{3.8, nil, "warn", "ok"},
		{6, nil, "bad", "bad"},
		{3.8, f(2.5), "ok", "ok"}, // with a normal, the normal decides
		{3.8, f(0.4), "warn", "warn"},
	} {
		if got := storageLatCheck(&c.now, c.norm); got != c.want {
			t.Errorf("storage %.1f ms, normal %v: %s, want %s", c.now, c.norm, got, c.want)
		}
		if got := latCheck(&c.now, c.norm); got != c.vmWnt {
			t.Errorf("latCheck %.1f ms, normal %v: %s, want %s", c.now, c.norm, got, c.vmWnt)
		}
	}
}

// TestVerdictHostShareOverGroup: the group is slow, but most of the VM's
// time is added before the array (night lead, vc01/db00001: VM 29 ms, group
// 7.8 ms, gap 21 ms said "the rest of the path is fine. Storage team").
func TestVerdictHostShareOverGroup(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	hops := func(vm, group, gap float64, gapState string) []DiagHop {
		return []DiagHop{
			{Key: "vm", Layer: "VM and ESXi host", Items: []DiagItem{{Name: "db00001", Checks: []Check{
				{Label: "Write latency", Now: f(vm), State: "bad"}, {Label: "Read latency", State: "nodata"}, {Label: "IOPS", State: "ok"},
				{Label: "VM minus array (guest, ESXi queue, fabric)", Now: f(gap), State: gapState}}}}},
			{Key: "group", Layer: "PowerMax storage group", Items: []DiagItem{{Name: "SG_SHARED_APP", Sub: "PowerMax 000120000001", Checks: []Check{
				{Label: "Write response time", Now: f(group), Normal: f(1), State: "bad"}, {Label: "IOPS", State: "ok"}}}}},
		}
	}
	for _, c := range []struct {
		name               string
		vm, group, gap     float64
		gapState, want     string
		titleHas, wantTeam string
	}{
		{"host share bigger: host first, group named", 29, 7.8, 21.2, "bad", "host-over-group", "SG_SHARED_APP", ""},
		{"group carries most: storage group", 12, 9, 3, "ok", "pmax-group", "SG_SHARED_APP", ""},
		{"gap bad but smaller than the group: storage group", 30, 16, 14, "bad", "pmax-group", "SG_SHARED_APP", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &Diagnosis{VM: DiagVM{WriteNow: f(c.vm), WriteNormal: f(1.5), Slow: true}, Hops: hops(c.vm, c.group, c.gap, c.gapState)}
			v := diagVerdict(d)
			if v.Case != c.want || !strings.Contains(v.Title, c.titleHas) {
				t.Errorf("got %s %q, want %s with %q", v.Case, v.Title, c.want, c.titleHas)
			}
		})
	}
}

func TestDiagThin(t *testing.T) {
	v := 3.0
	for _, c := range []struct {
		d    Diagnosis
		want bool
	}{
		{Diagnosis{VM: DiagVM{WriteNow: &v}}, false},
		{Diagnosis{}, true},              // Aria set up, no VM latency yet
		{Diagnosis{noAria: true}, false}, // never comes: a normal cache life
		{Diagnosis{VM: DiagVM{WriteNow: &v}, ArrayUnread: true}, true},
	} {
		if got := diagThin(&c.d); got != c.want {
			t.Errorf("%+v: %v, want %v", c.d, got, c.want)
		}
	}
}
