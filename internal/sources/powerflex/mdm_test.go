package powerflex

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sim"
)

func TestMDMClusterParse(t *testing.T) {
	for _, tc := range []struct {
		name, raw   string
		state       string
		good        int // -1 = not read
		versions    int
		nilCluster  bool
		bad         bool
		maintenance bool
	}{
		{"3.6 normal", `{"clusterState":"ClusteredNormal","clusterMode":"ThreeNodes","goodNodesNum":3,"goodReplicasNum":2,
			"master":{"versionInfo":"R3_6.700.0"},"slaves":[{"versionInfo":"R3_6.700.0"}],"tieBreakers":[{"versionInfo":"R3_6.700.0"}]}`, "ClusteredNormal", 3, 1, false, false, false},
		{"4.6 degraded, mixed versions, text numbers", `{"clusterState":"ClusteredDegraded","clusterMode":"FiveNodes","goodNodesNum":"4",
			"master":{"versionInfo":"R4_6.0.0"},"slaves":[{"versionInfo":"R4_5.2.0"}]}`, "ClusteredDegraded", 4, 2, false, true, false},
		{"only a version", `{"master":{"versionInfo":"R4_6.0.0"}}`, "", -1, 0, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w struct {
				Master struct {
					VersionInfo string `json:"versionInfo"`
				} `json:"master"`
				wireMDM
			}
			if err := json.Unmarshal([]byte(tc.raw), &w); err != nil {
				t.Fatal(err)
			}
			m := w.wireMDM.cluster(w.Master.VersionInfo)
			if tc.nilCluster {
				if m != nil {
					t.Fatalf("want nil, got %+v", m)
				}
				return
			}
			if m == nil || m.State != tc.state || len(m.Versions) != tc.versions || (m.GoodNodes == nil) != (tc.good < 0) || m.GoodNodes != nil && *m.GoodNodes != tc.good {
				t.Fatalf("got %+v", m)
			}
			if MDMStateBad(m.State) != tc.bad {
				t.Errorf("bad = %v", !tc.bad)
			}
		})
	}
}

func TestSDSDeviceExtraFields(t *testing.T) {
	var s SDS
	if err := json.Unmarshal([]byte(`{"id":"s1","sdsState":"Normal","maintenanceState":"InMaintenance","softwareVersionInfo":"R4_6.0.0"}`), &s); err != nil {
		t.Fatal(err)
	}
	if !SDSInMaintenance(s.Maintenance) || s.Version != "R4_6.0.0" {
		t.Errorf("sds %+v", s)
	}
	for st, want := range map[string]bool{"NoMaintenance": false, "": false, "SetMaintenanceInProgress": true, "InMaintenance": true} {
		if SDSInMaintenance(st) != want {
			t.Errorf("%q", st)
		}
	}
	var d wireDevice
	if err := json.Unmarshal([]byte(`{"id":"d1","sdsId":"s1","maxCapacityInKb":1024,"errorState":"MediumError","deviceState":"Normal"}`), &d); err != nil {
		t.Fatal(err)
	}
	if !DeviceErrorBad(d.ErrorState) || DeviceErrorBad("NoError") || DeviceErrorBad("") {
		t.Errorf("device %+v", d.Device)
	}
}

func TestPoolProvisioned(t *testing.T) {
	inv := &Inventory{Name: "pf1", System: "sys1", Pools: []Pool{{ID: "p1", Name: "SP1"}, {ID: "p2", Name: "SP2"}},
		Volumes: []Volume{
			{ID: "v1", PoolID: "p1", SizeInKb: 1 << 20, VolumeType: "ThinProvisioned"},
			{ID: "v2", PoolID: "p1", SizeInKb: 2 << 20, VolumeType: "ThickProvisioned"},
			{ID: "s1", PoolID: "p1", SizeInKb: 1 << 20, VolumeType: "Snapshot", Ancestor: "v1"},
		}}
	got := map[string]float64{}
	for _, s := range poolProvisioned(inv, time.Now()) {
		for _, l := range s.Labels {
			if l.Name == "pool" {
				got[s.Name+"/"+l.Value] = s.Value
			}
		}
	}
	if got["sanset_powerflex_pool_subscribed_bytes/SP1"] != 3<<30 || got["sanset_powerflex_pool_thin_provisioned_bytes/SP1"] != 1<<30 ||
		got["sanset_powerflex_pool_thick_provisioned_bytes/SP1"] != 2<<30 {
		t.Errorf("SP1: %v", got)
	}
	if v, ok := got["sanset_powerflex_pool_subscribed_bytes/SP2"]; !ok || v != 0 {
		t.Errorf("SP2 (empty pool) reads 0: %v", got)
	}
}

// Against sansim: system 1's MDM cluster is degraded; system 0 has an SDS in
// maintenance and a disk with errors.
func TestMDMSim(t *testing.T) {
	e := sim.New(sim.Small, 1)
	for idx, want := range []string{"ClusteredNormal", "ClusteredDegraded"} {
		srv := httptest.NewServer(e.PowerFlex(idx))
		c, _ := New(source(t, srv.URL), nil)
		inv, err := c.ReadInventory(context.Background(), time.Now())
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if inv.MDM == nil || inv.MDM.State != want {
			t.Errorf("system %d: mdm %+v", idx, inv.MDM)
		}
		maint, bad := 0, 0
		for _, s := range inv.SDSs {
			if SDSInMaintenance(s.Maintenance) {
				maint++
			}
		}
		for _, d := range inv.Devices {
			if DeviceErrorBad(d.ErrorState) {
				bad++
			}
		}
		if idx == 0 && (maint != 1 || bad != 1) {
			t.Errorf("system 0: %d in maintenance, %d disk errors", maint, bad)
		}
	}
}
