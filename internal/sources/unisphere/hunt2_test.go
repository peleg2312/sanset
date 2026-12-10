package unisphere

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sim"
)

// Ranged per-device answers as a real Unisphere may send them: one row
// without a device must not cost the chunk (and switch device numbers off
// for an hour); ids in other spellings still match; text timestamps are
// read; -1 and NaN are not stored.
func TestParseDeviceRowsOdd(t *testing.T) {
	ts := float64(1765000200000)
	for _, tc := range []struct {
		name    string
		rows    []map[string]any
		start   string
		end     string
		wantErr error
		want    map[string]float64 // device/metric -> value
	}{
		{"summary row without device", []map[string]any{
			{"timestamp": ts, "volumeId": "00A1F", "IoRate": 10.0},
			{"timestamp": ts, "IoRate": 999.0},
		}, "00A00", "00AFF", nil, map[string]float64{"00A1F/IoRate": 10}},
		{"lower case, no leading zeros, text timestamp", []map[string]any{
			{"timestamp": "1765000200000", "volumeId": "a1f", "IoRate": "12.5", "ReadResponseTime": -1.0, "WriteResponseTime": "NaN"},
		}, "00A00", "00AFF", nil, map[string]float64{"00A1F/IoRate": 12.5}},
		{"device as number", []map[string]any{
			{"timestamp": ts, "volumeId": 123.0, "HostMBs": 4.0},
		}, "00100", "00200", nil, map[string]float64{"00123/HostMBs": 4}},
		{"no row names a device", []map[string]any{
			{"timestamp": ts, "IoRate": 1.0}, {"timestamp": ts, "IoRate": 2.0},
		}, "00A00", "00AFF", ErrNoDeviceID, nil},
		{"single device needs no name", []map[string]any{
			{"timestamp": ts, "IoRate": 3.0},
		}, "00A1F", "00A1F", nil, map[string]float64{"00A1F/IoRate": 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := parseDeviceRows(tc.rows, tc.start, tc.end)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err %v, want %v", err, tc.wantErr)
			}
			got := map[string]float64{}
			for _, r := range rows {
				for k, v := range r.Values {
					got[r.Device+"/"+k] = v
				}
			}
			if tc.want != nil && len(got) != len(tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Errorf("%s = %v, want %v (all %v)", k, got[k], v, got)
				}
			}
		})
	}
	// The inventory spells the id "00A1F": the row "a1f" is that device.
	rows, _ := parseDeviceRows([]map[string]any{{"timestamp": ts, "volumeId": "a1f", "IoRate": 1.0}}, "00A00", "00AFF")
	s, _, miss := deviceSamples("u", "000120000001", []Volume{{ID: "00A1F", NAA: "naa.x", SGs: []string{"SG"}}}, rows, time.Time{})
	if len(s) != 1 || miss != 0 {
		t.Errorf("samples %d, missing %d", len(s), miss)
	}
}

func TestInitiatorWWPNNames(t *testing.T) {
	for in, want := range map[string]string{
		"10000090fa123456":         "10:00:00:90:fa:12:34:56",
		"10:00:00:90:FA:12:34:56":  "10:00:00:90:fa:12:34:56",
		"FA-1D:4:10000090fa123456": "10:00:00:90:fa:12:34:56",
		"nqn.2014-08.org.nvmexpress:uuid:4c4c4544-0044-4b10-8052-b4c04f4e4d32": "",
		"iqn.1998-01.com.vmware:esx-5c3f0a1b2c3d4e5f":                          "",
		"eui.0123456789abcdef": "",
	} {
		if got := initiatorWWPN(in); got != want {
			t.Errorf("initiatorWWPN(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseViewEmptyHostID(t *testing.T) {
	for _, it := range []map[string]any{
		{"id": "MV1", "storage_group_id": "SG1", "port_group_id": "PG1", "host_id": "", "host_group_id": "HG1"},
		{"id": "MV1", "storage_group_id": "SG1", "port_group_id": "PG1", "host_id": nil, "host_group_id": "HG1"},
		{"id": "MV1", "storage_group_id": "SG1", "port_group_id": "PG1", "host": map[string]any{"id": ""}, "host_group": map[string]any{"id": "HG1"}},
	} {
		if v, ok := parseView(it); !ok || v.IG != "HG1" {
			t.Errorf("%v: %+v %v", it, v, ok)
		}
	}
}

func TestArrayIDsForms(t *testing.T) {
	var raw []json.RawMessage
	json.Unmarshal([]byte(`["000197900049", 197900050, " 000197900051 ", null, {}, "197900052"]`), &raw)
	got := strings.Join(arrayIDs(raw), ",")
	if got != "000197900049,000197900050,000197900051,000197900052" {
		t.Errorf("got %s", got)
	}
}

func TestParseRepForms(t *testing.T) {
	var o map[string]json.RawMessage
	json.Unmarshal([]byte(`{"label":"L","remoteSymmetrix":197900050,"remoteRdfgNumber":"10","numDevices":"24","async":"true","modes":["Asynchronous"]}`), &o)
	g := parseRDFGroup(10, o)
	if g.RemoteArray != "000197900050" || g.Devices != 24 || g.RemoteNumber != 10 || !g.Async {
		t.Errorf("%+v", g)
	}
	json.Unmarshal([]byte(`{"remoteSymmetrix":"N/A","states":["Suspended"]}`), &o)
	if s := parseSGRDF("SG", 10, o); s.RemoteArray != "" {
		t.Errorf("unknown partner: %+v", s)
	}
	json.Unmarshal([]byte(`{"numSnapVXSnapshots":"1,024"}`), &o)
	if n, ok := snapCount(o); !ok || n != 1024 {
		t.Errorf("snapshots %d %v", n, ok)
	}
}

func TestSGsWithVolumes(t *testing.T) {
	vols := []Volume{{ID: "1", SGs: []string{"A", "P"}}, {ID: "2", SGs: []string{"B"}}}
	got, empty := sgsWithVolumes([]string{"A", "B", "EMPTY", "P"}, vols)
	if strings.Join(got, ",") != "A,B,P" || empty != 1 {
		t.Errorf("%v %d", got, empty)
	}
	// No device names a group (no storage_groups attribute): keep them all.
	if got, _ := sgsWithVolumes([]string{"A", "B"}, []Volume{{ID: "1"}}); len(got) != 2 {
		t.Errorf("%v", got)
	}
}

// The collector against the second-pass sansim modes.
func TestCycleSimHunt2(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	type counts struct {
		sync.Mutex
		paths []string
	}
	for _, tc := range []struct {
		mode    string
		devices bool
		check   func(t *testing.T, first string, col *Collector, r Result, calls *counts)
	}{
		{sim.FaultUniEmptySG, false, func(t *testing.T, first string, col *Collector, r Result, c *counts) {
			for _, p := range c.paths {
				if strings.Contains(p, sim.SimEmptySG) {
					t.Errorf("second cycle re-fetched the empty group: %s", p)
				}
			}
			for _, s := range r.State {
				if s.Name == "sanset_pull_missing_objects" && s.Value > 0 {
					t.Errorf("missing %v: an empty group counted as missing", s.Value)
				}
			}
		}},
		{sim.FaultUniPerfMessage, false, func(t *testing.T, first string, col *Collector, r Result, c *counts) {
			n := 0
			for _, p := range c.paths {
				if strings.Contains(p, "/systems/"+first+"/performance-categories/StorageGroup") {
					n++
				}
			}
			if n != 1 {
				t.Errorf("%d StorageGroup calls on %s in one cycle, want 1 (no re-fetch of every group)", n, first)
			}
		}},
		{sim.FaultUniDeviceOdd, true, func(t *testing.T, first string, col *Collector, r Result, c *counts) {
			n := 0
			for _, s := range r.Samples {
				if strings.HasPrefix(s.Name, "sanset_powermax_device_") {
					n++
					if s.Value < 0 || s.Value >= 99999 {
						t.Errorf("bad value stored: %s %v", s.Name, s.Value)
					}
				}
			}
			if n == 0 {
				t.Error("no per-device samples (one summary row cost the whole answer)")
			}
		}},
		{sim.FaultUniMaskingForms, false, func(t *testing.T, first string, col *Collector, r Result, c *counts) {
			m := col.good[first].Masking
			if m == nil || len(m.Views) == 0 {
				t.Fatal("no masking")
			}
			for _, v := range m.Views {
				if v.IG == "" {
					t.Errorf("view %s lost its host group", v.ID)
				}
			}
			for _, ig := range m.Initiators {
				for _, w := range ig.WWPNs {
					if strings.HasPrefix(w, "80:52") || strings.HasPrefix(w, "5c:3f") {
						t.Errorf("ig %s: NVMe/iSCSI name read as WWPN %s", ig.ID, w)
					}
				}
			}
		}},
		{sim.FaultUniRepForms, false, func(t *testing.T, first string, col *Collector, r Result, c *counts) {
			rep := col.rep[first]
			if len(rep.Groups) == 0 || len(rep.SRDF) == 0 || len(rep.Snaps) == 0 {
				t.Fatalf("replication %d groups, %d srdf, %d snaps", len(rep.Groups), len(rep.SRDF), len(rep.Snaps))
			}
			for _, g := range rep.Groups {
				if g.Devices == 0 || len(g.RemoteArray) != 12 {
					t.Errorf("group %+v", g)
				}
			}
		}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			e := sim.New(sim.Small, 1)
			if err := e.SetFaults(tc.mode); err != nil {
				t.Fatal(err)
			}
			h := e.Unisphere(0)
			calls := &counts{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Lock()
				calls.paths = append(calls.paths, r.URL.String())
				calls.Unlock()
				h.ServeHTTP(w, r)
			}))
			defer srv.Close()
			first := ""
			for a := range e.ArrayIDs {
				if a%e.Scale.Unispheres == 0 {
					first = e.ArrayIDs[a]
					break
				}
			}
			src := testSource(srv.URL)
			src.Budget.Retries = new(int)
			src.Unisphere.Categories = []string{"StorageGroup", "FEPort"}
			src.Unisphere.DeviceMetrics = tc.devices
			c, err := New(src, nil)
			if err != nil {
				t.Fatal(err)
			}
			col := NewCollector(c)
			r, err := col.Cycle(context.Background(), time.Now())
			if err != nil && !sched.IsPartial(err) {
				t.Fatalf("first cycle: %v", err)
			}
			r.Commit()
			calls.Lock()
			calls.paths = nil
			calls.Unlock()
			r, err = col.Cycle(context.Background(), time.Now().Add(5*time.Minute))
			if err != nil && !sched.IsPartial(err) {
				t.Fatalf("second cycle: %v", err)
			}
			tc.check(t, first, col, r, calls)
		})
	}
}
