package sim

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/topology"
)

// Each third-round PowerFlex mode changes what the fake gateway answers.
func TestSimPF3FaultModesChangeAnswer(t *testing.T) {
	pool := `{"resource_type":"storage_pool","ids":["a1b2c3d400000001"],"metrics":["physical_used","raw_used"]}`
	for _, tc := range []struct {
		mode, method, path, body, want string
		gen2                           bool
	}{
		{FaultPFMapAll, "GET", "/api/types/Volume/instances", "", `"mappingToAllSdcsEnabled":true`, false},
		{FaultPFGen2PlainSystem, "GET", "/api/types/System/instances", "", `"systemVersionName":"PowerFlex"`, true},
		{FaultPFGen2StrictMetrics, "POST", "/dtapi/rest/v1/metrics/query", pool, `Invalid metric name(s) for resource type storage_pool: raw_used`, true},
	} {
		e := New(Small, 1)
		if tc.gen2 {
			e.PFGen2 = "all"
		}
		before := pfAnswer(t, e.PowerFlex(0), tc.method, tc.path, tc.body)
		e.SetFaults(tc.mode)
		after := pfAnswer(t, e.PowerFlex(0), tc.method, tc.path, tc.body)
		if strings.Contains(before, tc.want) || !strings.Contains(after, tc.want) {
			t.Errorf("%s: want %s only with the mode:\nafter %.400s", tc.mode, tc.want, after)
		}
	}
	// No metric list: every metric of the type (goscaleio GetMetrics form).
	e := New(Small, 1)
	e.PFGen2 = "all"
	all := pfAnswer(t, e.PowerFlex(0), "POST", "/dtapi/rest/v1/metrics/query", `{"resource_type":"storage_pool","ids":["a1b2c3d400000001"]}`)
	if !strings.Contains(all, `"physical_free"`) {
		t.Errorf("no-list pool query: %.300s", all)
	}
}

// pflex-map-all: a volume mapped to all SDCs with mappedSdcInfo null is
// mapped to every SDC, and the LUN page never calls it safe to remove.
func TestSimPFMapAll(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	e := New(Small, 1)
	e.SetFaults(FaultPFMapAll)
	r, err := pfCycle(t, e, 0)
	if err != nil || r.Inventory == nil {
		t.Fatal(err)
	}
	id := PFVolumeID(0, pfMapAllVolume)
	var vol *powerflex.Volume
	for i, v := range r.Inventory.Volumes {
		if v.ID == id {
			vol = &r.Inventory.Volumes[i]
		}
	}
	if vol == nil || !vol.AllSDCs || len(vol.SDCs) < 40 {
		t.Fatalf("volume %s: %+v", id, vol)
	}
	dir := t.TempDir()
	if err := e.WriteExports(dir); err != nil {
		t.Fatal(err)
	}
	ex, err := kuparashit.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(ctx, path, ex, topology.Inputs{PowerFlex: []*powerflex.Inventory{r.Inventory}}); err != nil {
		t.Fatal(err)
	}
	snap, err := topology.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	d, err := snap.LUN(ctx, "eui."+PFSystemID(0)+id)
	if err != nil || d.PowerFlex == nil {
		t.Fatalf("LUN: %v %+v", err, d)
	}
	if d.Delete.Verdict == "safe_to_unmask" || len(d.PowerFlex.SDCs) == 0 {
		t.Errorf("volume mapped to all SDCs: verdict %s, %d SDCs", d.Delete.Verdict, len(d.PowerFlex.SDCs))
	}
}

// pflex-gen2-plain-system: a 5.x system whose System object has no genType
// and an unreadable version is still read as 5.x from its pools' genType.
func TestSimPFGen2PlainSystem(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	e := New(Small, 1)
	e.PFGen2 = "all"
	e.SetFaults(FaultPFGen2PlainSystem)
	r, err := pfCycle(t, e, 0)
	if err != nil || !r.Pull.OK || r.Pull.Progress != 1 {
		t.Fatalf("ok=%v progress=%v err=%v", r.Pull.OK, r.Pull.Progress, err)
	}
	if !r.Inventory.Gen2 || sampleNames(r)["sanset_powerflex_volume_read_iops"] == 0 {
		t.Errorf("gen2=%v samples %v", r.Inventory.Gen2, sampleNames(r))
	}
}

// pflex-error-details with pflex-delete: a refusal naming a deleted volume
// only by its MDM code (VOL_NOT_FOUND) still drops it, the source stays OK.
func TestSimPFErrorDetails(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	scale := Small
	scale.PFVolumes = 300 // about 1 in 40 is deleted
	e := New(scale, 1)
	if err := e.SetFaults(FaultPFlexDelete + "," + FaultPFErrorDetails); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.PowerFlex(1)) // 4.6
	defer srv.Close()
	c, err := powerflex.New(pfSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := powerflex.NewCollector(c, "")
	now := time.Now()
	if _, err := col.Cycle(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	e.AgeFaults(time.Hour)
	r, err := col.Cycle(context.Background(), now.Add(5*time.Minute))
	if err != nil || !r.Pull.OK || r.Pull.Progress != 1 || r.Inventory == nil {
		t.Fatalf("ok=%v progress=%v inventory=%v err=%v", r.Pull.OK, r.Pull.Progress, r.Inventory != nil, err)
	}
	for _, v := range r.Inventory.Volumes {
		if e.pfDeleted(v.ID) {
			t.Errorf("deleted volume %s kept", v.ID)
		}
	}
}

// pflex-gen2-strict-metrics: a refused pool metric name does not lose the
// pools' capacity: the collector asks for all pool metrics instead, once.
func TestSimPFGen2StrictMetrics(t *testing.T) {
	t.Setenv("SIM_PW", "x")
	e := New(Small, 1)
	e.PFGen2 = "all"
	e.SetFaults(FaultPFGen2StrictMetrics)
	srv := httptest.NewServer(e.PowerFlex(0))
	defer srv.Close()
	c, err := powerflex.New(pfSource(srv.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	col := powerflex.NewCollector(c, "")
	now := time.Now()
	var calls [2]int64
	for i := range 2 {
		r, err := col.Cycle(context.Background(), now.Add(time.Duration(i)*5*time.Minute))
		if err != nil || !r.Pull.OK {
			t.Fatalf("cycle %d: %v", i, err)
		}
		n := sampleNames(r)
		if n["sanset_powerflex_pool_capacity_bytes"] != 1 || n["sanset_powerflex_pool_used_bytes"] != 1 {
			t.Errorf("cycle %d: pool capacity missing: %v", i, n)
		}
		calls[i] = r.Pull.Calls
	}
	if calls[1] > 4 {
		t.Errorf("second cycle made %d calls: the refused names are asked again", calls[1])
	}
}

func TestSimSameArrayNames(t *testing.T) {
	e := New(Small, 1)
	before := pfAnswer(t, e.PowerFlex(0), "GET", "/api/types/System/instances", "")
	e.SetFaults(FaultSameArrayNames)
	after := pfAnswer(t, e.PowerFlex(0), "GET", "/api/types/System/instances", "")
	if strings.Contains(before, `"name":"`+ONTAPName(0)+`"`) || !strings.Contains(after, `"name":"`+ONTAPName(0)+`"`) {
		t.Errorf("system 1 should take the NetApp cluster's name only with the mode:\nbefore %.200s\nafter %.200s", before, after)
	}
}

func TestSimSameNamesSites(t *testing.T) {
	e := New(Small, 1)
	e.SetFaults(FaultSameNamesSites)
	a := pfAnswer(t, e.PowerFlex(0), "GET", "/api/types/System/instances", "")
	b := pfAnswer(t, e.PowerFlex(1), "GET", "/api/types/System/instances", "")
	if !strings.Contains(a, `"name":"pflex-01"`) || !strings.Contains(b, `"name":"pflex-01"`) {
		t.Errorf("both systems should be named pflex-01:\n%.200s\n%.200s", a, b)
	}
}
