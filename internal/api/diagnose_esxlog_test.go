package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/events"
	"github.com/peleg2312/sanset/internal/topology"
)

// esxLogStore serves fixed lines (events.Store).
type esxLogStore []events.Line

func (s esxLogStore) Events(_ context.Context, start, end time.Time, limit int) ([]events.Line, error) {
	var out []events.Line
	for _, l := range s {
		if !l.Time.Before(start) && !l.Time.After(end) && events.MayBeEvent(l.Msg) {
			out = append(out, l)
		}
	}
	return out, nil
}

func (s esxLogStore) Templates(context.Context, time.Time, time.Time, int) ([]events.Line, error) {
	return nil, nil
}

func TestESXLogCauses(t *testing.T) {
	const host, naa, ds = "esx-07", "naa.60000970000197900123533030303141", "DS_PROD_07"
	now := time.Now()
	plant := func(kind, dsName string) []events.Line {
		se := events.SampleEstate{Plants: []events.SamplePlant{{Kind: kind, Host: events.SampleHost{Name: host, Devices: []string{naa}, HBAs: []string{"vmhba2", "vmhba3"}}, Datastore: dsName}}}
		return events.SampleLines(se, now, now.Add(-24*time.Hour), now)
	}
	deadAt := func(lines []events.Line) []events.Line { // a dead path next to every heartbeat timeout
		var out []events.Line
		for _, l := range lines {
			out = append(out, l)
			if strings.Contains(l.Msg, "Lost access") {
				out = append(out, events.Line{Time: l.Time.Add(-time.Minute), Host: host, App: "vobd",
					Msg: "[vob.scsi.scsipath.pathstate.dead] scsiPath vmhba2:C0:T0:L7 changed state from on to dead"})
			}
		}
		return out
	}
	cases := []struct {
		name     string
		lines    []events.Line
		slow     bool
		check    string // label prefix that must be bad ("" none of ours)
		code     string // the verdict's code ("" none)
		notBad   string // a label prefix that must not be bad
		noteWant string
	}{
		{"aborts", plant(events.KAbort, ""), true, "Commands aborted", "host-scsi-aborts", "Other failed", "only this device"},
		{"aborts, VM not slow: a finding, no verdict", plant(events.KAbort, ""), false, "Commands aborted", "", "", ""},
		{"thin pool full", plant(events.KThinProv, ""), true, "Array thin pool out of space", "host-thinprov-space", "", ""},
		{"heartbeat, paths up", plant(events.KVMFSHB, ds), true, "VMFS heartbeat", "host-vmfs-heartbeat", "All paths down", "ATS miscompare"},
		{"heartbeat on another datastore", plant(events.KVMFSHB, "DS_OTHER"), true, "", "", "VMFS heartbeat", ""},
		{"heartbeat with dead paths: the paths", deadAt(plant(events.KVMFSHB, ds)), true, "Paths dead", "path-dead-events", "", ""},
		{"reservation conflicts", plant(events.KResvConflict, ""), true, "Reservation conflicts", "host-reservation-conflict", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := &Server{Events: esxLogStore(c.lines)}
			d := &topology.VMDetail{Host: host, Datastore: ds, DatastoreNAA: naa}
			hop, ok := s.logHop(d, now)
			if !ok && c.check != "" {
				t.Fatal("no log step")
			}
			diag := &Diagnosis{Hops: []DiagHop{hop}}
			find := func(k, label string, states ...string) (*DiagItem, *Check) {
				for i := range diag.Hops {
					for j := range diag.Hops[i].Items {
						it := &diag.Hops[i].Items[j]
						for n := range it.Checks {
							if ck := &it.Checks[n]; strings.HasPrefix(ck.Label, label) && in(ck.State, states...) {
								return it, ck
							}
						}
					}
				}
				return nil, nil
			}
			if c.check != "" {
				_, ck := find("log", c.check, "bad")
				if ck == nil {
					t.Fatalf("%s not bad: %+v", c.check, hop.Items)
				}
				if c.noteWant != "" && !strings.Contains(ck.Note, c.noteWant) {
					t.Errorf("note %q, want %q", ck.Note, c.noteWant)
				}
			}
			if c.notBad != "" {
				if it, ck := find("log", c.notBad, "bad"); ck != nil {
					t.Errorf("%s bad on %s: %+v", c.notBad, it.Name, ck)
				}
			}
			var codes []string
			set := func(key, code, title, detail string, next ...string) {
				codes = append(codes, code)
				if title == "" || detail == "" || len(next) == 0 {
					t.Errorf("%s: empty text", code)
				}
			}
			logVerdict(find, c.slow, set)
			got := ""
			if len(codes) > 0 {
				got = codes[0]
			}
			if got != c.code {
				t.Errorf("verdict %v, want %q", codes, c.code)
			}
		})
	}
}

func TestESXLogChecks(t *testing.T) {
	now := time.Now()
	x := &esxLogAcc{}
	for i := 0; i < 12; i++ {
		x.add(events.Event{Kind: events.KResvConflict, Time: now}, true)
	}
	if c := x.checks("", 0); len(c) != 1 || c[0].State != "bad" {
		t.Errorf("not shared: %+v", c)
	}
	if c := x.checks("", 2); c[0].State != "ok" || !strings.Contains(c[0].Note, "shared by 2 VMs") {
		t.Errorf("shared cluster RDM: %+v", c)
	}
	// Thin soft threshold alone: a warning (a risk), never bad.
	y := &esxLogAcc{}
	y.add(events.Event{Kind: events.KThinProv, Code: events.ThinSoft}, false)
	if c := y.checks("", 0); len(c) != 1 || c[0].State != "warn" {
		t.Errorf("soft: %+v", c)
	}
	// Heartbeat failures, none in the last hour: a warning.
	z := &esxLogAcc{}
	for i := 0; i < 4; i++ {
		z.add(events.Event{Kind: events.KVMFSHB, Code: events.HBTimedOut, Time: now.Add(-time.Duration(3+i) * time.Hour)}, false)
		z.add(events.Event{Kind: events.KVMFSHB, Code: events.HBRecovered, Time: now.Add(-time.Duration(3+i) * time.Hour)}, false)
	}
	if c := z.checks("", 0); len(c) != 1 || c[0].State != "warn" || *c[0].Now != 4 {
		t.Errorf("old heartbeat: %+v", c)
	}
	// Where the aborts land.
	h := newEsxLogHost([]events.Event{
		{Kind: events.KAbort, NAA: "naa.a", HBA: "vmhba2", Time: now},
		{Kind: events.KAbort, NAA: "naa.b", HBA: "vmhba2", Time: now},
	}, now.Add(-time.Hour))
	if w := h.abortWhere(); w != "2 devices of the host, all through vmhba2" {
		t.Errorf("where %q", w)
	}
}
