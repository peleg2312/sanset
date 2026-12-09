package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sim"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/topology"
)

// pmaxRig is the sim estate run through the real kuparashit loader, the MDS
// and Unisphere collectors, the topology build and the API handlers
// (docs/vendor/powermax-e2e.md).
type pmaxRig struct {
	e       *sim.Estate
	h       http.Handler
	snap    *topology.Snapshot
	res     []unisphere.Result
	errs    []error
	invs    []*unisphere.Inventory
	samples promFake
}

// newPmaxRig runs one Unisphere cycle per server with the given sansim
// fault modes (cycles: how many cycles in a row) and builds everything.
func newPmaxRig(t *testing.T, faults string, cycles int) *pmaxRig {
	t.Helper()
	e := sim.New(sim.Small, 1)
	if faults != "" {
		if err := e.SetFaults(faults); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	if err := e.WriteExports(dir); err != nil {
		t.Fatal(err)
	}
	ex, err := kuparashit.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	rig := &pmaxRig{e: e}
	invDir := t.TempDir()
	t.Setenv("SIM_PW", "x")
	var in topology.Inputs
	for i := 0; i < e.Scale.Unispheres; i++ {
		srv := httptest.NewServer(e.Unisphere(i))
		t.Cleanup(srv.Close)
		src := config.Source{Name: "u4p-" + string(rune('1'+i)), Type: config.TypeUnisphere, URL: srv.URL, Username: "ro", PasswordEnv: "SIM_PW"}
		src.Interval.Duration = 5 * time.Minute
		src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000, Retries: new(int)}
		src.Unisphere.Categories = []string{"Array", "StorageGroup", "FEDirector", "FEPort"}
		src.Unisphere.DeviceMetrics = true
		c, err := unisphere.New(src, nil)
		if err != nil {
			t.Fatal(err)
		}
		col := unisphere.NewCollector(c)
		col.Dir = invDir
		for n := 0; n < max(cycles, 1); n++ {
			r, err := col.Cycle(context.Background(), time.Now())
			if err != nil && !sched.IsPartial(err) {
				t.Fatalf("%s cycle %d: %v", src.Name, n, err)
			}
			if n == max(cycles, 1)-1 {
				rig.res = append(rig.res, r)
				rig.errs = append(rig.errs, err)
				for _, s := range append(slices.Clone(r.Samples), r.State...) {
					l := map[string]string{}
					for _, x := range s.Labels {
						l[x.Name] = x.Value
					}
					rig.samples = append(rig.samples, promSeries{name: s.Name, labels: l, v: s.Value})
				}
			}
		}
	}
	if in.PowerMax, err = unisphere.LoadDir(invDir); err != nil {
		t.Fatal(err)
	}
	rig.invs = in.PowerMax
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
	for i := 0; i < e.Scale.Switches; i++ {
		srv := httptest.NewServer(e.MDS(i))
		t.Cleanup(srv.Close)
		name, fabric := e.SwitchName(i)
		cfg, err := config.Parse([]byte("sources:\n  - {name: " + name + ", type: mds, url: https://sw.example, username: ro, password_file: " + pw + ", mds: {fabric: " + fabric + "}}\n"))
		if err != nil {
			t.Fatal(err)
		}
		src := cfg.Sources[0]
		src.URL = srv.URL
		src.Budget.MaxCallsPerSecond = 1000
		c, err := mds.New(src, nil)
		if err != nil {
			t.Fatal(err)
		}
		r, err := mds.NewCollector(c, "").Cycle(context.Background(), time.Now())
		if err != nil || r.Inventory == nil {
			t.Fatalf("mds %d: %v", i, err)
		}
		in.Fabric = append(in.Fabric, r.Inventory)
	}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, ex, in); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(rig.samples)
	t.Cleanup(vm.Close)
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	rig.snap, _ = topology.Open(db)
	rig.h = (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	return rig
}

func (r *pmaxRig) raw(t *testing.T, path string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	var m map[string]any
	json.Unmarshal(rec.Body.Bytes(), &m)
	return rec.Code, m
}

func TestPmaxE2EDump(t *testing.T) {
	if os.Getenv("PMAX_DUMP") == "" {
		t.Skip()
	}
	r := newPmaxRig(t, os.Getenv("PMAX_DUMP_FAULTS"), 1)
	paths := []string{"/api/arrays/" + r.e.ArrayIDs[0], "/api/capacity", "/api/sources"}
	if v := r.pmaxVol(t, 0); v != nil {
		paths = append(paths, "/api/luns/"+v.NAA, "/api/luns/"+v.NAA+"/device-latency", "/api/lunstats?q="+v.ID)
	}
	paths = append(paths, strings.Split(os.Getenv("PMAX_DUMP_PATHS"), ",")...)
	for _, p := range paths {
		if p == "" {
			continue
		}
		code, m := r.raw(t, p)
		b, _ := json.MarshalIndent(m, "", " ")
		if len(b) > 6000 {
			b = b[:6000]
		}
		t.Logf("%s %d\n%s", p, code, b)
	}
}

func TestPmaxE2ESamples(t *testing.T) {
	if os.Getenv("PMAX_DUMP") == "" {
		t.Skip()
	}
	r := newPmaxRig(t, os.Getenv("PMAX_DUMP_FAULTS"), 1)
	n := map[string]int{}
	for _, s := range r.samples {
		n[s.name]++
		if s.name == "sanset_powermax_fe_director_percent_busy" || s.name == "sanset_powermax_srp_usable_total_tb" {
			t.Logf("%s %v %v", s.name, s.labels, s.v)
		}
	}
	t.Logf("%v", n)
}

// pmaxVol is a device of array a (index into ArrayIDs) in a storage group
// that ESXi hosts see.
func (r *pmaxRig) pmaxVol(t *testing.T, a int) *unisphere.Volume {
	for _, inv := range r.invs {
		for _, ai := range inv.Arrays {
			if ai.Array != r.e.ArrayIDs[a] {
				continue
			}
			for _, v := range ai.Volumes {
				if len(v.SGs) == 0 {
					continue
				}
				var d topology.LUNDetail
				if c := get(t, r.h, "/api/luns/"+v.NAA, &d); c == 200 && d.Hosts > 0 {
					return &v
				}
			}
		}
	}
	return nil
}

// sansim unisphere-repl-refused: the first array's replication answers 403.
// Its devices' delete check must not claim SRDF and SnapVX were checked (the
// other array's SRDF series made the whole store look read), and Reclaim
// must not call any of its devices safe.
func TestPmaxE2EReplRefused(t *testing.T) {
	r := newPmaxRig(t, sim.FaultUniReplRefused, 1)
	a0 := r.e.ArrayIDs[0]
	v := r.pmaxVol(t, 0)
	if v == nil {
		t.Fatal("no device of the first array seen by hosts")
	}
	var d topology.LUNDetail
	if c := get(t, r.h, "/api/luns/"+v.NAA, &d); c != 200 {
		t.Fatalf("LUN page %d", c)
	}
	if slices.ContainsFunc(d.Delete.Checked, func(s string) bool { return strings.Contains(s, "SRDF") || strings.Contains(s, "SnapVX") }) {
		t.Errorf("%s on %s: checked %q although its replication was refused", v.NAA, a0, d.Delete.Checked)
	}
	if !slices.ContainsFunc(d.Delete.Missing, func(s string) bool { return strings.Contains(s, "SRDF") }) {
		t.Errorf("%s: missing %q does not name SRDF", v.NAA, d.Delete.Missing)
	}
	// The other arrays are still checked.
	if v2 := r.pmaxVol(t, 2); v2 != nil {
		var d2 topology.LUNDetail
		get(t, r.h, "/api/luns/"+v2.NAA, &d2)
		if !slices.Contains(d2.Delete.Checked, "SRDF per storage group (Unisphere)") {
			t.Errorf("array %s: checked %q", r.e.ArrayIDs[2], d2.Delete.Checked)
		}
	}
	var rec struct {
		Items []topology.ReclaimItem
	}
	get(t, r.h, "/api/reclaim?limit=1000", &rec)
	n := 0
	for _, it := range rec.Items {
		if it.Array == a0 {
			n++
			if it.Safe {
				t.Errorf("reclaim %s on %s: safe although its replication was refused (%s)", it.Ref, a0, it.Reason)
			}
		}
	}
	t.Logf("%d reclaim items on %s", n, a0)
	var prot struct {
		Items      []ProtGap
		NotChecked []string
	}
	get(t, r.h, "/api/protection?limit=1000", &prot)
	for _, it := range prot.Items {
		if it.Platform == "powermax" && it.System == a0 {
			t.Errorf("protection: %s/%s called unprotected although its replication was not read", it.System, it.Object)
		}
	}
	if !slices.ContainsFunc(prot.NotChecked, func(s string) bool { return strings.Contains(s, a0) }) {
		t.Errorf("protection not-checked %q does not name %s", prot.NotChecked, a0)
	}
}
