package topology

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestReverseApply(t *testing.T) {
	cur := ObjState{fExists: "yes", fHost: "esx-02", fDevices: "naa.1, naa.2", pLogin + "w1": "mds-a1 fc1/1 (up)"}
	tests := []struct {
		name   string
		deltas []Delta
		at     string
		want   ObjState
		unsure []string
	}{
		{"no history: as now", nil, "2026-12-01T10:00:00Z", cur, nil},
		{"change before T is kept", []Delta{{Until: "2026-12-01T09:00:00Z", Since: "2026-12-01T08:00:00Z", Old: ObjState{fHost: "esx-01"}}},
			"2026-12-01T10:00:00Z", cur, nil},
		{"change after T is undone", []Delta{{Until: "2026-12-01T11:00:00Z", Since: "2026-12-01T10:30:00Z", Old: ObjState{fHost: "esx-01"}}},
			"2026-12-01T10:00:00Z", ObjState{fExists: "yes", fHost: "esx-01", fDevices: "naa.1, naa.2", pLogin + "w1": "mds-a1 fc1/1 (up)"}, nil},
		{"newest first: the oldest undo wins", []Delta{
			{Until: "2026-12-01T11:00:00Z", Since: "2026-12-01T10:30:00Z", Old: ObjState{fHost: "esx-01"}},
			{Until: "2026-12-01T12:00:00Z", Since: "2026-12-01T11:00:00Z", Old: ObjState{fHost: "esx-09"}},
		}, "2026-12-01T10:00:00Z", ObjState{fExists: "yes", fHost: "esx-01", fDevices: "naa.1, naa.2", pLogin + "w1": "mds-a1 fc1/1 (up)"}, nil},
		{"path lost then restored: T between the builds is unsure", []Delta{
			{Until: "2026-12-01T11:00:00Z", Since: "2026-12-01T10:30:00Z", Old: ObjState{pLogin + "w1": "mds-a1 fc1/1 (up)"}},
			{Until: "2026-12-01T12:00:00Z", Since: "2026-12-01T11:00:00Z", Old: ObjState{pLogin + "w1": "not logged in"}},
		}, "2026-12-01T11:30:00Z", ObjState{fExists: "yes", fHost: "esx-02", fDevices: "naa.1, naa.2", pLogin + "w1": "not logged in"}, []string{pLogin + "w1"}},
		{"a field new since T is dropped", []Delta{{Until: "2026-12-01T11:00:00Z", Since: "2026-12-01T10:30:00Z", Old: ObjState{pLogin + "w1": ""}}},
			"2026-12-01T10:00:00Z", ObjState{fExists: "yes", fHost: "esx-02", fDevices: "naa.1, naa.2"}, nil},
		{"object added after T did not exist", []Delta{{Until: "2026-12-01T11:00:00Z", Since: "2026-12-01T10:30:00Z", Old: ObjState{fExists: "no"}}},
			"2026-12-01T10:00:00Z", ObjState{fExists: "no"}, nil},
		{"object removed after T comes back whole", []Delta{{Until: "2026-12-01T11:00:00Z", Since: "2026-12-01T10:30:00Z", Old: ObjState{fExists: "yes", fHost: "esx-07"}}},
			"2026-12-01T10:00:00Z", ObjState{fExists: "yes", fHost: "esx-07"}, nil},
		{"change in the window holding T is unsure", []Delta{{Until: "2026-12-01T11:00:00Z", Since: "2026-12-01T09:00:00Z", Old: ObjState{fHost: "esx-01"}}},
			"2026-12-01T10:00:00Z", ObjState{fExists: "yes", fHost: "esx-01", fDevices: "naa.1, naa.2", pLogin + "w1": "mds-a1 fc1/1 (up)"}, []string{fHost}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			now := ObjState{fExists: "yes", fHost: "esx-02", fDevices: "naa.1, naa.2", pLogin + "w1": "mds-a1 fc1/1 (up)"}
			if tc.name == "object removed after T comes back whole" {
				now = ObjState{fExists: "no"}
			}
			got, unsure := ReverseApply(now, tc.deltas, tc.at)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
			var uf []string
			for _, u := range unsure {
				uf = append(uf, u.Field)
			}
			if !reflect.DeepEqual(uf, tc.unsure) {
				t.Errorf("unsure %v, want %v", uf, tc.unsure)
			}
		})
	}
}

func TestDeltaScope(t *testing.T) {
	old := &objRec{f: ObjState{fExists: "yes", fCluster: "c1", pLogin + "w1": "mds-a1 fc1/1 (up)"}, vc: "vc1"}
	cur := &objRec{f: ObjState{fExists: "yes", fCluster: "c2", pLogin + "w1": "not logged in"}, vc: "vc1"}
	skipped := map[string]bool{}
	// The switches differed: the login is not compared, the cluster is.
	d := delta("host", old, cur, sameSources{"vc:vc1": true}, skipped)
	if !reflect.DeepEqual(d, ObjState{fCluster: "c1"}) || !skipped["fabric"] {
		t.Errorf("delta %v, skipped %v", d, skipped)
	}
	// A port spelled another way is no change.
	cur.f[pLogin+"w1"] = "mds-a1 fc01/01 (up)"
	cur.f[fCluster] = "c1"
	if d := delta("host", old, cur, sameSources{"vc:vc1": true, "fabric": true}, skipped); d != nil {
		t.Errorf("respelled port: %v", d)
	}
	// A vCenter missing from one build: its VMs neither added nor removed.
	if d := delta("vm", nil, &objRec{f: ObjState{fExists: "yes"}, vc: "vc9"}, sameSources{}, skipped); d != nil || !skipped["vc:vc9"] {
		t.Errorf("vm of a new vCenter: %v", d)
	}
}

// Builds a few snapshots with a VM move, an HBA logout and return, a device
// moving storage group and a switch missing for one build, then reads the
// VM, its host and the device at times between them.
func TestTimeMachineBuilds(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const vm, oldHost, newHost = "vm-00-00001", "esx-00-000-01", "esx-00-000-05"
	var hostWWPN, dev string
	steps := []func(e *estate){
		func(e *estate) {}, // t0: base
		func(e *estate) { // t0+1h: VM moved, its new host's first HBA logged out, a device moved group
			v := e.ex[0].VMs[vm]
			v.Hostname = newHost
			e.ex[0].VMs[vm] = v
			hostWWPN = e.ex[0].ESX[newHost].PWWNs[0]
			for _, f := range e.in.Fabric {
				for i, l := range f.Logins {
					if l.WWPN == hostWWPN {
						f.Logins = append(f.Logins[:i], f.Logins[i+1:]...)
						break
					}
				}
			}
			for _, inv := range e.in.PowerMax {
				for a := range inv.Arrays {
					for i := range inv.Arrays[a].Volumes {
						if inv.Arrays[a].Volumes[i].NAA == dev {
							inv.Arrays[a].Volumes[i].SGs = []string{"SG_NEW"}
						}
					}
				}
			}
		},
		func(e *estate) { // t0+2h: login back, VM stays, group stays
			v := e.ex[0].VMs[vm]
			v.Hostname = newHost
			e.ex[0].VMs[vm] = v
			for _, inv := range e.in.PowerMax {
				for a := range inv.Arrays {
					for i := range inv.Arrays[a].Volumes {
						if inv.Arrays[a].Volumes[i].NAA == dev {
							inv.Arrays[a].Volumes[i].SGs = []string{"SG_NEW"}
						}
					}
				}
			}
		},
		func(e *estate) { // t0+3h: a switch did not answer
			v := e.ex[0].VMs[vm]
			v.Hostname = newHost
			e.ex[0].VMs[vm] = v
			e.in.Fabric = e.in.Fabric[1:]
			for _, inv := range e.in.PowerMax {
				for a := range inv.Arrays {
					for i := range inv.Arrays[a].Volumes {
						if inv.Arrays[a].Volumes[i].NAA == dev {
							inv.Arrays[a].Volumes[i].SGs = []string{"SG_NEW"}
						}
					}
				}
			}
		},
	}
	e := smallEstate()
	dev = e.ex[0].DS[e.ex[0].VMs[vm].Datastore].NAA
	if dev == "" {
		t.Fatal("VM has no device")
	}
	for i, mut := range steps {
		e := smallEstate()
		e.in.At = t0.Add(time.Duration(i) * time.Hour)
		mut(&e)
		if _, err := Build(ctx, path, e.ex, e.in); err != nil {
			t.Fatal(err)
		}
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	field := func(v *TimeView, kind, key, f string) TMField {
		for _, sec := range v.Sections {
			if sec.Kind == kind && sec.Key == key {
				for _, x := range sec.Fields {
					if x.Field == f {
						return x
					}
				}
			}
		}
		return TMField{}
	}

	// Before everything: the VM on its old host, the device in its old group.
	v, err := s.ObjectAt(ctx, "vm", "vc-00/"+vm, t0.Add(30*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if v.BeforeHistory || !v.Kept {
		t.Errorf("history: before %v kept %v from %s", v.BeforeHistory, v.Kept, v.HistoryFrom)
	}
	if f := field(v, "vm", "vc-00/"+vm, fHost); f.Then != oldHost || f.Now != newHost || !f.Changed {
		t.Errorf("host field %+v", f)
	}
	if len(v.Sections) < 3 || v.Sections[1].Key != "vc-00/"+oldHost {
		t.Fatalf("sections %+v", v.Sections)
	}
	if f := field(v, "lun", dev, fSGs); f.Then == "SG_NEW" || f.Now != "SG_NEW" {
		t.Errorf("device group %+v", f)
	}

	// Between the logout and the return: the new host's HBA not logged in.
	h, err := s.ObjectAt(ctx, "host", "vc-00/"+newHost, t0.Add(90*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if f := field(h, "host", "vc-00/"+newHost, pLogin+hostWWPN); f.Then != "not logged in" || !strings.Contains(f.Now, "mds-") {
		// The switch missing at t0+3h is not compared, so "now" may be that switch's last value: still logged in by state.
		t.Errorf("login at 90m %+v", f)
	}
	// Before the logout: logged in.
	h, _ = s.ObjectAt(ctx, "host", "vc-00/"+newHost, t0.Add(30*time.Minute))
	if f := field(h, "host", "vc-00/"+newHost, pLogin+hostWWPN); !strings.Contains(f.Then, "mds-") {
		t.Errorf("login at 30m %+v", f)
	}
	// The switch missing in the last build is a gap, not logouts.
	found := false
	for _, g := range h.Gaps {
		found = found || strings.Contains(g.What, "switches differed")
	}
	if !found {
		t.Errorf("gaps %+v", h.Gaps)
	}
	var n int
	_ = s.db.QueryRowContext(ctx, "SELECT count(*) FROM obj_history WHERE until = ?", t0.Add(3*time.Hour).Format(time.RFC3339)).Scan(&n)
	if n > 2 {
		rows, _ := s.db.QueryContext(ctx, "SELECT ref, state FROM obj_history WHERE until = ? LIMIT 5", t0.Add(3*time.Hour).Format(time.RFC3339))
		for rows.Next() {
			var a, b string
			_ = rows.Scan(&a, &b)
			t.Log(a, b)
		}
		rows.Close()
		t.Errorf("switch missing: %d objects recorded as changed", n)
	}
	// Before history: said so.
	v, _ = s.ObjectAt(ctx, "vm", "vc-00/"+vm, t0.Add(-time.Hour))
	if !v.BeforeHistory {
		t.Errorf("before history not flagged: from %s", v.HistoryFrom)
	}
	// Unknown object: not there then or now.
	v, _ = s.ObjectAt(ctx, "vm", "vc-00/nope", t0.Add(30*time.Minute))
	if len(v.Sections) != 1 || v.Sections[0].ThenExists || v.Sections[0].NowExists {
		t.Errorf("unknown VM %+v", v.Sections)
	}
}

// At site scale a rebuild with a few changes records only the changed
// objects, and a VM, host and device read at a past time stay under 300 ms.
func TestTimeMachineAtScale(t *testing.T) {
	if testing.Short() {
		t.Skip("scale test")
	}
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	ex := synthEstate(14, 2540, 36180, 83330)
	if _, err := Build(ctx, path, ex, Inputs{At: t0, Fabric: synthFabric(ex), PowerMax: synthPowerMax(ex)}); err != nil {
		t.Fatal(err)
	}
	ex = synthEstate(14, 2540, 36180, 83330)
	fab := synthFabric(ex)
	fab[0].Logins = fab[0].Logins[:len(fab[0].Logins)-50]
	h := ex[3].ESX["esx-03-002-04"]
	h.LUNs = h.LUNs[5:]
	ex[3].ESX["esx-03-002-04"] = h
	st, err := Build(ctx, path, ex, Inputs{At: t0.Add(time.Hour), Fabric: fab, PowerMax: synthPowerMax(ex)})
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	_ = s.db.QueryRowContext(ctx, "SELECT count(*) FROM obj_history").Scan(&n)
	t.Logf("changes took %v, %d objects recorded", st.ChangesTook, n)
	if n == 0 || n > 3000 {
		t.Errorf("%d objects recorded for 50 logouts and 5 devices", n)
	}
	at := t0.Add(30 * time.Minute)
	for _, o := range [][2]string{{"vm", "vc-03/vm-03-00100"}, {"host", "vc-03/esx-03-002-04"}, {"lun", ex[3].ESX["esx-03-002-04"].LUNs[0]}} {
		t1 := time.Now()
		v, err := s.ObjectAt(ctx, o[0], o[1], at)
		if err != nil {
			t.Fatal(err)
		}
		d := time.Since(t1)
		t.Logf("%s %s: %v, %d sections", o[0], o[1], d, len(v.Sections))
		if d > 300*time.Millisecond {
			t.Errorf("%s at T took %v, budget 300 ms", o[0], d)
		}
	}
	v, _ := s.ObjectAt(ctx, "host", "vc-03/esx-03-002-04", at)
	if f := v.Sections[0].Fields; !strings.Contains(fmtFields(f), "device count") {
		t.Errorf("host device count not changed: %v", fmtFields(f))
	}
}

func fmtFields(fs []TMField) string {
	var b strings.Builder
	for _, f := range fs {
		if f.Changed {
			b.WriteString(f.Field + ": " + f.Then + " -> " + f.Now + "; ")
		}
	}
	return b.String()
}
