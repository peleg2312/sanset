package sim

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/events"
)

// Each ESXi log fault plants its kind on a host of its own, on the device of
// a VM's datastore, and makes that VM slow.
func TestESXLogFaults(t *testing.T) {
	var names []string
	for _, f := range esxLogFaults {
		names = append(names, f.fault)
	}
	e := New(Small, 1)
	if err := e.SetFaults(strings.Join(names, ",")); err != nil {
		t.Fatal(err)
	}
	ps := e.esxLogPlants()
	if len(ps) != len(esxLogFaults) {
		t.Fatalf("plants %+v", ps)
	}
	now := time.Now()
	lines, _ := e.Syslog().Events(context.Background(), now.Add(-24*time.Hour), now, 20000)
	set := events.Build(lines, now.Add(-24*time.Hour), now, 20000)
	hosts := map[string]bool{}
	hot := e.hotVMs()
	truth := e.PlantedCauses()
	for _, p := range ps {
		if hosts[p.host] || p.naa == "" {
			t.Errorf("%s: host %s again or no device", p.fault, p.host)
		}
		hosts[p.host] = true
		got := set.Pick(events.Filter{Host: p.host, Kinds: []string{p.kind}})
		if len(got) == 0 {
			t.Errorf("%s: no %s lines on %s", p.fault, p.kind, p.host)
			continue
		}
		if p.kind != events.KVMFSHB && got[0].NAA != p.naa || p.kind == events.KVMFSHB && got[0].NAA == "" && got[0].Datastore != p.ds {
			t.Errorf("%s: event %+v, want device %s datastore %s", p.fault, got[0], p.naa, p.ds)
		}
		slow := 0
		for _, v := range e.VMs {
			if v.Host == p.host && v.Datastore == p.ds && hot[AriaID(v)] {
				slow++
				if w := truth[v.VC+"/"+v.Name].Want; !strings.Contains(strings.Join(w, ","), p.fault) {
					t.Errorf("%s: truth of %s wants %v", p.fault, v.Name, w)
				}
			}
		}
		if slow == 0 {
			t.Errorf("%s: no slow VM on %s %s", p.fault, p.host, p.ds)
		}
	}
	// Off: nothing planted.
	e.SetFaults("")
	if len(e.esxLogPlants()) != 0 || len(e.Syslog().E.Plants) != 0 {
		t.Error("plants with the faults off")
	}
}
