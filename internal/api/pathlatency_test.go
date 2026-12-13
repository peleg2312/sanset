package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/topology"
)

// One host HBA, two array ports of the same array: the path to FA-2D:4 is
// 10x slower than its sibling with DAL normal, so the path is at fault.
func TestPathLatency(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	fab := []*mds.Inventory{{Switch: "mds-a1", Fabric: "A", AnalyticsPorts: []string{"fc1/1"}, Logins: []mds.Login{
		{Port: "fc1/1", VSAN: 10, FCID: "0x010000", WWPN: "20:00:00:25:b5:aa:00:01"},
		{Port: "fc1/9", VSAN: 10, FCID: "0x010900", WWPN: "50:00:09:73:00:00:00:01"},
		{Port: "fc1/10", VSAN: 10, FCID: "0x010a00", WWPN: "50:00:09:73:00:00:00:02"}}}}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, ex, topology.Inputs{Fabric: fab, PowerMax: []*unisphere.Inventory{{Source: "u1",
		Arrays: []unisphere.ArrayInventory{{Array: "000197900123", Ports: []unisphere.Port{
			{ID: "FA-1D:4", WWPN: "50:00:09:73:00:00:00:01"}, {ID: "FA-2D:4", WWPN: "50:00:09:73:00:00:00:02"}}}}}}}); err != nil {
		t.Fatal(err)
	}
	// Per path, rates: ios, timed r, timed w, ect r, ect w, dal, bytes, errors, active.
	paths := map[string][9]float64{
		"0x010900": {100, 60, 40, 60 * 900, 40 * 1100, 100 * 700, 100 * 16384, 0, 0.1},
		"0x010a00": {100, 60, 40, 60 * 9500, 40 * 10500, 100 * 750, 100 * 16384, 0.1, 1.0},
	}
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		var res []string
		add := func(tgt, op, lun string, v float64) {
			lab := fmt.Sprintf(`{"instance":"mds-a1","fabric":"A","proto":"scsi","side":"initiator","vsan":"10","initiator":"0x010000","target":%q`, tgt)
			if op != "" {
				lab += fmt.Sprintf(`,"op":%q`, op)
			}
			if lun != "" {
				lab += fmt.Sprintf(`,"lun":%q`, lun)
			}
			res = append(res, fmt.Sprintf(`{"metric":%s},"values":[[%s,"%g"]]}`, lab, r.FormValue("end"), v))
		}
		lun := ""
		if strings.Contains(q, "sanset_mds_itl_") {
			lun = "7"
		}
		for tgt, v := range paths {
			if lun != "" && tgt != "0x010a00" {
				continue
			}
			switch {
			case strings.Contains(q, "_ios_total[") && !strings.Contains(q, "timed"):
				add(tgt, "", lun, v[0])
			case strings.Contains(q, "timed_ios_total"):
				add(tgt, "read", lun, v[1])
				add(tgt, "write", lun, v[2])
			case strings.Contains(q, "ect_us_total"):
				add(tgt, "read", lun, v[3])
				add(tgt, "write", lun, v[4])
			case strings.Contains(q, "dal_us_total"):
				add(tgt, "", lun, v[5])
			case strings.Contains(q, "bytes_total"):
				add(tgt, "", lun, v[6])
			case strings.Contains(q, "errors_total"):
				add(tgt, "", lun, v[7])
			case strings.Contains(q, "active_ios"):
				add(tgt, "", lun, v[8])
			}
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, strings.Join(res, ","))
	}))
	defer vm.Close()
	s := &Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}}
	if err := s.Snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Snaps.Close)
	h := s.Handler()

	var out PathLatencyResult
	if code := get(t, h, "/api/paths/latency", &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	if out.Total != 1 || len(out.Paths) != 1 || out.Imbalanced != 1 || out.Owner != "path" {
		t.Fatalf("estate: total %d imbalanced %d owner %q %+v %v", out.Total, out.Imbalanced, out.Owner, out.Paths, out.Errors)
	}
	p := out.Paths[0]
	if !p.Imbalanced || p.Verdict != "path" || p.Target.FEPort != "FA-2D:4" || p.Initiator.Host != "esx-a1" {
		t.Errorf("degraded path %+v", p)
	}
	approx := func(what string, got *float64, want float64) {
		t.Helper()
		if got == nil || *got < want-0.01 || *got > want+0.01 {
			t.Errorf("%s = %v, want %v", what, pathDeref(got), want)
		}
	}
	approx("ECT", p.ECTMs, 9.9) // (60*9.5 + 40*10.5) / 100
	approx("read", p.ReadMs, 9.5)
	approx("DAL", p.DALMs, 0.75)
	approx("path part", p.PathMs, 9.15)
	approx("sibling", p.SiblingMs, 0.98)
	approx("I/O KB", p.IOKB, 16)
	approx("errors/min", p.ErrorsPerMin, 6)
	approx("outstanding", p.Outstanding, 1)
	if len(out.LUNs) != 1 || out.LUNs[0].LUN != "7" || out.LUNs[0].Host != "vc01/esx-a1" && !strings.HasSuffix(out.LUNs[0].Host, "esx-a1") {
		t.Errorf("LUNs %+v", out.LUNs)
	}

	// The host's page: both paths, the healthy one normal.
	if code := get(t, h, "/api/paths/latency?host="+p.Initiator.VC+"/esx-a1", &out); code != 200 || out.Total != 2 || out.Covered != 2 {
		t.Fatalf("host: %d total %d %+v", code, out.Total, out)
	}
	if out.Paths[1].Verdict != "normal" || out.Paths[1].Imbalanced {
		t.Errorf("healthy path %+v", out.Paths[1])
	}
	if code := get(t, h, "/api/paths/latency?vm=nobody/none", &out); code == 200 && out.Total != 0 {
		t.Errorf("unknown VM: %d paths", out.Total)
	}
}

func pathDeref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestPathOwnerAndVerdict(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		p    PathLat
		want string
	}{
		{PathLat{}, "idle"},
		{PathLat{ECTMs: f(1), IOPS: 0.01}, "idle"},
		{PathLat{ECTMs: f(1), DALMs: f(0.8), IOPS: 10}, "normal"},
		{PathLat{ECTMs: f(20), DALMs: f(18), IOPS: 10}, "array"},
		{PathLat{ECTMs: f(20), DALMs: f(2), IOPS: 10}, "path"},
		{PathLat{ECTMs: f(3), DALMs: f(0.5), IOPS: 10, Imbalanced: true}, "path"},
	} {
		if got := pathVerdict(tc.p); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.p, got, tc.want)
		}
	}
	if pathOwner(20, 18, 0) != "array" || pathOwner(20, 2, 0) != "path" || pathOwner(1, 0.9, 0) != "none" || pathOwner(1, 0.9, 1) != "path" {
		t.Error("owner")
	}
}

// The demo estate's degraded path shows on the estate list, on its host
// and on its VMs; its sibling is normal.
func TestDemoPathLatency(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	if e.DegradedFlow < 0 {
		t.Fatal("the demo has no degraded path")
	}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var out PathLatencyResult
	if code := get(t, h, "/api/paths/latency?limit=500", &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	df := e.Flows[e.DegradedFlow]
	var deg *PathLat
	for i, p := range out.Paths {
		if p.Initiator.FCID == df.Init && p.Target.FCID == df.Tgt && p.Fabric == df.Fabric {
			deg = &out.Paths[i]
		}
	}
	if deg == nil {
		t.Fatalf("degraded path %s->%s not listed (%d paths, %v)", df.Init, df.Tgt, out.Total, out.Errors)
	}
	if !deg.Imbalanced || deg.Verdict != "path" || deg.Initiator.Host == "" || deg.MBps == nil || deg.WriteHostDelayMs == nil {
		t.Errorf("degraded %+v", *deg)
	}
	if len(out.LUNs) == 0 {
		t.Error("no slow ITLs")
	}
	var host PathLatencyResult
	if code := get(t, h, "/api/paths/latency?host="+deg.Initiator.VC+"/"+deg.Initiator.Host, &host); code != 200 || host.Imbalanced != 1 || host.Owner != "path" {
		t.Fatalf("host %s: code %d imbalanced %d owner %q", deg.Initiator.Host, code, host.Imbalanced, host.Owner)
	}
	// A VM on that host: its SAN path includes the degraded path.
	var vmName string
	for _, v := range e.VMs {
		if v.Host == deg.Initiator.Host && v.VC == deg.Initiator.VC {
			vmName = v.Name
			break
		}
	}
	if vmName == "" {
		t.Skip("no VM on the degraded host")
	}
	var vmOut PathLatencyResult
	if code := get(t, h, "/api/paths/latency?vm="+deg.Initiator.VC+"/"+vmName, &vmOut); code != 200 {
		t.Fatalf("vm: %d", code)
	}
	found := false
	for _, p := range vmOut.Paths {
		found = found || p.Imbalanced
	}
	if !found || vmOut.Owner != "path" {
		t.Errorf("VM %s: owner %q, %d of %d paths, no imbalanced path; %s", vmName, vmOut.Owner, vmOut.Covered, vmOut.Wanted, vmOut.Note)
	}
	// The function other features call answers the same.
	res, err := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).PathLatency(context.Background(), nil, PathQuery{VC: deg.Initiator.VC, VM: vmName})
	if err != nil || res.Owner != "path" {
		t.Errorf("PathLatency: %v %+v", err, res)
	}
}
