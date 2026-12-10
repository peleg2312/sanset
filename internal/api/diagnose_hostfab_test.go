package api

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

func TestHBAHop(t *testing.T) {
	paths := []topology.PathRow{{WWPN: "20:00:00:25:b5:0b:00:01", UCSDomain: "ucs-dc3", FISide: "B", FIPortChannel: "20", Switch: "mds-b1", SwitchPort: "port-channel20",
		Targets: []topology.Target{{WWPN: "50:00:09:73:00:00:00:01", FEPort: "FA-1D:4"}}}}
	hba := func(n, w string, lat, iops float64) ESXHBA {
		return ESXHBA{HBA: n, WWPN: w, ReadMs: f64(lat / 2), WriteMs: f64(lat), ReadIOPS: f64(iops / 2), WriteIOPS: f64(iops / 2)}
	}
	for _, c := range []struct {
		name  string
		hbas  []ESXHBA
		state []string // per HBA, latency check
	}{
		{"both fine", []ESXHBA{hba("vmhba2", "20:00:00:25:b5:0a:00:01", 0.8, 500), hba("vmhba3", "20:00:00:25:b5:0b:00:01", 0.9, 500)}, []string{"ok", "ok"}},
		{"one slow", []ESXHBA{hba("vmhba2", "20:00:00:25:b5:0a:00:01", 0.8, 500), hba("vmhba3", "20:00:00:25:b5:0b:00:01", 22, 500)}, []string{"ok", "bad"}},
		{"one somewhat slow", []ESXHBA{hba("vmhba2", "20:00:00:25:b5:0a:00:01", 1.2, 500), hba("vmhba3", "20:00:00:25:b5:0b:00:01", 3.5, 500)}, []string{"ok", "warn"}},
		{"both slow: beyond the HBAs", []ESXHBA{hba("vmhba2", "20:00:00:25:b5:0a:00:01", 20, 500), hba("vmhba3", "20:00:00:25:b5:0b:00:01", 22, 500)}, []string{"warn", "warn"}},
		{"other idle (MRU)", []ESXHBA{hba("vmhba2", "20:00:00:25:b5:0a:00:01", 0, 0), hba("vmhba3", "20:00:00:25:b5:0b:00:01", 22, 500)}, []string{"ok", "ok"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := hbaHopOf("esx01", c.hbas, paths)
			if h == nil || len(h.Items) != 2 {
				t.Fatalf("hop %+v", h)
			}
			for i, it := range h.Items {
				if it.Checks[0].State != c.state[i] {
					t.Errorf("%s: %s (%s), want %s", it.Name, it.Checks[0].State, it.Checks[0].Note, c.state[i])
				}
			}
			if !strings.Contains(h.Items[1].Sub, "FI-B ucs-dc3 (port-channel 20) → mds-b1 port-channel20 → array port FA-1D:4") {
				t.Errorf("path %q", h.Items[1].Sub)
			}
		})
	}
	if hbaHopOf("esx01", []ESXHBA{{HBA: "vmhba2", WriteMs: f64(1)}}, nil) != nil {
		t.Error("one HBA: nothing to compare")
	}
}

func TestLUNChecks(t *testing.T) {
	d := &topology.VMDetail{Datastore: "DS01", DatastoreNAA: "naa.1", RDMs: []string{"naa.2", "naa.3"}}
	item := func(naa string, davg, kavg, qavg float64) DiagItem {
		return DiagItem{Name: naa, Sub: "LUN on this host", Checks: []Check{
			{Label: "DAVG (device)", Unit: "ms", Now: f64(davg), State: "ok"},
			{Label: "KAVG (kernel)", Unit: "ms", Now: f64(kavg), State: "ok"},
			{Label: "QAVG (queued)", Unit: "ms", Now: f64(qavg), State: "ok"}}}
	}
	for _, c := range []struct {
		name    string
		items   []DiagItem
		dq      map[string]float64
		oneBad  string // the LUN whose "other LUNs" check is bad
		depthOn string // the LUN whose queue depth check is bad
	}{
		{"all fine", []DiagItem{item("naa.1", 1, 0.05, 0.02), item("naa.2", 1.5, 0.05, 0.02), item("naa.3", 2, 0.05, 0.02)}, map[string]float64{"naa.1": 64}, "", ""},
		{"one RDM slow", []DiagItem{item("naa.1", 1, 0.05, 0.02), item("naa.2", 40, 0.05, 0.02), item("naa.3", 2, 0.05, 0.02)}, nil, "naa.2", ""},
		{"slow but alike", []DiagItem{item("naa.1", 18, 0.05, 0.02), item("naa.2", 20, 0.05, 0.02)}, nil, "", ""},
		{"small queue, time in QAVG", []DiagItem{item("naa.1", 2, 6, 6), item("naa.2", 2, 0.05, 0.02)}, map[string]float64{"naa.1": 16, "naa.2": 16}, "", "naa.1"},
		{"deep queue, time in QAVG (host-kavg's case)", []DiagItem{item("naa.1", 2, 6, 6)}, map[string]float64{"naa.1": 64}, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := &DiagHop{Key: "host-esx", Items: c.items}
			lunChecks(h, d, c.dq)
			for _, it := range h.Items {
				if oc := findCheck(&it, "Against the VM's other LUNs"); oc != nil && (oc.State == "bad") != (it.Name == c.oneBad) {
					t.Errorf("%s other-LUNs %s (%s)", it.Name, oc.State, oc.Note)
				}
				if dc := findCheck(&it, "Device queue depth"); dc != nil && (dc.State == "bad") != (it.Name == c.depthOn) {
					t.Errorf("%s queue depth %s", it.Name, dc.State)
				}
			}
			if h.Items[0].Sub != "datastore DS01, on this host" || len(h.Items) > 1 && h.Items[1].Sub != "RDM, on this host" {
				t.Errorf("subs %q %q", h.Items[0].Sub, h.Items[len(h.Items)-1].Sub)
			}
		})
	}
}

func TestPCMemberCheck(t *testing.T) {
	pc := [2]string{"mds-b1", "port-channel20"}
	ms := []string{"fc1/1", "fc1/2", "fc1/3", "fc1/4"}
	for _, c := range []struct {
		name string
		util []float64
		want string
	}{
		{"even", []float64{0.4, 0.42, 0.38, 0.41}, "ok"},
		{"one member carries it", []float64{0.8, 0.1, 0.12, 0.09}, "bad"},
		{"uneven, under the port limit", []float64{0.55, 0.1, 0.12, 0.09}, "warn"},
		{"uneven but idle", []float64{0.3, 0.02, 0.03, 0.02}, "ok"},
	} {
		u := map[string]float64{}
		for i, v := range c.util {
			u[pc[0]+"/"+ms[i]] = v
		}
		chk, ok := pcMemberCheck(pc, ms, u)
		if !ok || chk.State != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, chk.State, chk.Note, c.want)
		}
	}
	if _, ok := pcMemberCheck(pc, ms, map[string]float64{"mds-b1/fc1/1": 0.9}); ok {
		t.Error("one member read: nothing to compare")
	}
}

func TestBetweenText(t *testing.T) {
	same := []topology.PathRow{{Switch: "mds-a1", Targets: []topology.Target{{Switch: "mds-a1"}}}}
	cross := []topology.PathRow{{Switch: "mds-a1", Targets: []topology.Target{{Switch: "mds-a2"}}}}
	for _, c := range []struct {
		paths []topology.PathRow
		isl   bool
	}{{same, false}, {cross, true}} {
		d := &Diagnosis{hf: &hostFabDiag{isl: pathISL(c.paths)}}
		text, next := betweenText(d)
		if strings.Contains(text+strings.Join(next, " "), "ISL") != c.isl {
			t.Errorf("isl %t: %q %q", c.isl, text, next)
		}
		if !c.isl && !strings.Contains(text, "FI") {
			t.Errorf("no ISL: the FI is not named: %q", text)
		}
	}
}

// The new causes and their order: each rule fires on its own check, and the
// more precise host rules come first.
func TestHostFabVerdicts(t *testing.T) {
	hops := []DiagHop{
		{Key: "host-esx", Items: []DiagItem{{Name: "naa.600009700001979001235330303031", Sub: "RDM, on this host", Checks: []Check{
			{Label: "DAVG (device)", Now: f64(40), State: "bad"}, {Label: "QAVG (queued)", Now: f64(0.1), State: "ok"},
			{Label: "Against the VM's other LUNs (DAVG + KAVG)", Now: f64(20), State: "bad", Note: "40 ms; the VM's other 2 LUNs: 2 ms"}}}}},
		{Key: "host-hba", Items: []DiagItem{{Name: "vmhba3 …00:01", Sub: "path: mds-b1 fc1/5", Checks: []Check{{Label: "Latency through this HBA (worse of read and write)", Now: f64(22), State: "bad", Note: "×24 the other HBA"}}}}},
		{Key: "fi", Items: []DiagItem{{Name: "FI-B ucs-dc3", Checks: []Check{{Label: "Busiest member of port-channel20 (MDS)", Now: f64(80), State: "bad", Note: "fc1/1 at 80%, the other 7 at 10%"}}}}},
		{Key: "host-port", Items: []DiagItem{{Name: "mds-b1 port-channel20", Checks: []Check{{Label: "RxWait (switch holding credits back from the FI)", Now: f64(12), State: "bad"}}}}},
		{Key: "flows", Items: []DiagItem{{Name: "HBA …00:01 to FA-1D:4", Sub: "seen on mds-b1 fc1/5", Checks: []Check{{Label: "Busiest other host on this array port", Now: f64(67), State: "bad", Note: "esx-07: 61k IOPS of 92k on the port (this host 266)"}}}}},
	}
	find := func(k, label string, states ...string) (*DiagItem, *Check) {
		for i := range hops {
			if hops[i].Key != k {
				continue
			}
			for j := range hops[i].Items {
				it := &hops[i].Items[j]
				for x := range it.Checks {
					if strings.HasPrefix(it.Checks[x].Label, label) && in(it.Checks[x].State, states...) {
						return it, &it.Checks[x]
					}
				}
			}
		}
		return nil, nil
	}
	var got []string
	set := func(key, code, title, detail string, next ...string) {
		got = append(got, code)
		if title == "" || detail == "" || len(next) == 0 || whereOf(code) == "" {
			t.Errorf("%s: title %q detail %q next %v where %q", code, title, detail, next, whereOf(code))
		}
	}
	hostFabHostVerdict(f64(8), find, set)
	hostFabFabricVerdict(&Diagnosis{}, true, find, set)
	want := []string{"host-lun-one", "host-hba-one", "fi-pc-imbalance", "fab-rxwait-host", "fab-noisy-neighbour"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("got %v, want %v", got, want)
	}
}
