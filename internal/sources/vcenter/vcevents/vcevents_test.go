package vcevents

import (
	"testing"
	"time"
)

func TestMergeSaveLoad(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	old := Event{Key: 1, At: now.Add(-8 * 24 * time.Hour), Kind: KindVMotion, VM: "a"}
	e2 := Event{Key: 2, At: now.Add(-time.Hour), Kind: KindVMotion, VM: "b"}
	e3 := Event{Key: 3, At: now.Add(-30 * time.Minute), Kind: KindReconfigure, VM: "c"}
	got, added := Merge([]Event{old, e2}, []Event{e3, e2}, now)
	if added != 1 || len(got) != 2 || got[0].Key != 2 || got[1].Key != 3 {
		t.Fatalf("merge: %d added, %+v", added, got)
	}
	dir := t.TempDir()
	if err := Save(dir, &File{Source: "vc/01", VC: "vc01", ReadTo: now, Events: got}); err != nil {
		t.Fatal(err)
	}
	if err := Save(dir, &File{Source: "vc02", VC: "vc02", ReadTo: now}); err != nil {
		t.Fatal(err)
	}
	all := LoadAll(dir)
	if len(all) != 2 || all[0].Source != "vc/01" || len(all[0].Events) != 2 || !all[0].ReadTo.Equal(now) {
		t.Fatalf("load all: %+v", all)
	}
	f, err := Load(dir, "vc/01")
	if err != nil || f == nil || f.VC != "vc01" {
		t.Fatalf("load: %+v %v", f, err)
	}
	if f, err := Load(dir, "none"); f != nil || err != nil {
		t.Fatalf("missing file: %+v %v", f, err)
	}
}

func TestMergeCap(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	var cur []Event
	for i := range MaxEvents + 10 {
		cur = append(cur, Event{Key: int64(i), At: now.Add(-time.Duration(MaxEvents+10-i) * time.Second)})
	}
	got, _ := Merge(nil, cur, now)
	if len(got) != MaxEvents || got[0].Key != 10 {
		t.Fatalf("%d kept, first %d", len(got), got[0].Key)
	}
}

func TestText(t *testing.T) {
	for _, tc := range []struct {
		e    Event
		want string
	}{
		{Event{Kind: KindReconfigure, User: `CORP\a`, Changes: []Change{{What: "disk scsi0:1 IOPS limit", From: "unlimited", To: "150"}}},
			`Reconfigure VM by CORP\a: disk scsi0:1 IOPS limit unlimited → 150`},
		{Event{Kind: KindReconfigure, User: "x", Changes: []Change{{What: "CPU limit", To: "2000 MHz"}, {What: "vCPUs", From: "4", To: "8"}}},
			"Reconfigure VM by x: CPU limit set to 2000 MHz; vCPUs 4 → 8"},
		{Event{Kind: KindVMotion, Type: "DrsVmMigratedEvent", FromHost: "h1", Host: "h2"}, "vMotion by DRS: host h1 → h2"},
		{Event{Kind: KindVMotion, Type: "VmMigratedEvent", User: "u", Host: "h2"}, "vMotion by u: host h2"},
		{Event{Kind: KindRelocate, User: "u", FromHost: "h1", Host: "h1", FromDS: "d1", ToDS: "d2"}, "Relocate VM by u: host h1, datastore d1 → d2"},
	} {
		if got := tc.e.Text(); got != tc.want {
			t.Errorf("%q, want %q", got, tc.want)
		}
	}
}
