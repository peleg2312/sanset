package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/topology"
)

// Three flows on mds-a1: one slow in the array (DAL near ECT), one slow in
// the fabric (ECT far above DAL), one normal. mds-a2 has no analytics.
func TestFlows(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	fab := []*mds.Inventory{
		{Switch: "mds-a1", Fabric: "A", AnalyticsPorts: []string{"fc1/1"}, Logins: []mds.Login{
			{Port: "fc1/1", VSAN: 10, FCID: "0x010000", WWPN: "20:00:00:25:b5:aa:00:01"},
			{Port: "fc1/9", VSAN: 10, FCID: "0x010900", WWPN: "50:00:09:73:00:00:00:01"}}},
		{Switch: "mds-a2", Fabric: "A", AnalyticsNote: "analytics not enabled: % Invalid command"},
	}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, ex, topology.Inputs{Fabric: fab, PowerMax: []*unisphere.Inventory{{Source: "u1",
		Arrays: []unisphere.ArrayInventory{{Array: "000197900123", Ports: []unisphere.Port{{ID: "FA-1D:4", WWPN: "50:00:09:73:00:00:00:01"}}}}}}}); err != nil {
		t.Fatal(err)
	}
	// rate() per metric: read/write time, I/Os and DAL per flow.
	flows := map[string][6]float64{ // rt, wt, ri, wi, rdal, wdal (µs/s, IO/s)
		"0x010000|0x010900": {10 * 12000, 10 * 14000, 10, 10, 10 * 11500, 10 * 13000}, // 13 ms, DAL 12.25: array
		"0x010001|0x010900": {10 * 8000, 10 * 9000, 10, 10, 10 * 400, 10 * 500},       // 8.5 ms, DAL 0.45: fabric
		"0x010002|0x010900": {10 * 700, 10 * 900, 10, 10, 10 * 600, 10 * 800},         // 0.8 ms: normal
	}
	idx := map[string]int{"read_time_us_total": 0, "write_time_us_total": 1, "read_ios_total": 2, "write_ios_total": 3, "read_dal_us_total": 4, "write_dal_us_total": 5}
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		var res []string
		for k, v := range flows {
			p := strings.Split(k, "|")
			lab := fmt.Sprintf(`{"instance":"mds-a1","fabric":"A","side":"initiator","port":"fc1/1","vsan":"10","initiator":%q,"target":%q}`, p[0], p[1])
			var val float64
			switch {
			case strings.Contains(q, "[7d] offset 1h"):
				val = 1.0 // every flow's normal is 1 ms
			case strings.Count(q, "rate(") > 1: // the trend: ECT expression
				val = (v[0] + v[1]) / (v[2] + v[3]) / 1000
			default:
				for m, i := range idx {
					if strings.Contains(q, "sanset_mds_flow_"+m) {
						val = v[i]
					}
				}
			}
			res = append(res, fmt.Sprintf(`{"metric":%s,"values":[[%s,"%g"]]}`, lab, r.FormValue("end"), val))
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

	var out flowsResp
	if code := get(t, h, "/api/flows", &out); code != 200 {
		t.Fatalf("code %d", code)
	}
	if len(out.Switches) != 2 || !out.Switches[0].Available || out.Switches[1].Available || !strings.Contains(out.Switches[1].Note, "not enabled") {
		t.Errorf("switches %+v", out.Switches)
	}
	if out.Total != 2 || out.Off != 2 || len(out.Rows) != 2 || len(out.Scatter) != 3 {
		t.Fatalf("total %d off %d rows %d scatter %d %v", out.Total, out.Off, len(out.Rows), len(out.Scatter), out.Errors)
	}
	a, f := out.Rows[0], out.Rows[1]
	if a.Verdict != "array" || *a.ECTMs != 13 || a.Initiator.Host != "esx-a1" || a.Target.WWPN != "50:00:09:73:00:00:00:01" ||
		a.Target.Array != "000197900123" || a.Target.FEPort != "FA-1D:4" || a.Initiator.Array != "" || len(a.Trend) == 0 {
		t.Errorf("array row %+v", a)
	}
	if f.Verdict != "fabric" || *f.DALMs > 1 {
		t.Errorf("fabric row %+v", f)
	}
	if code := get(t, h, "/api/flows?show=all&switch=mds-a1", &out); code != 200 || out.Total != 3 || out.Rows[2].Verdict != "normal" {
		t.Errorf("all flows: %d %+v", out.Total, out.Rows)
	}
	// The filter matches the array port's name too.
	if code := get(t, h, "/api/flows?show=all&q=fa-1d:4", &out); code != 200 || out.Total != 3 {
		t.Errorf("q=fa-1d:4: total %d", out.Total)
	}
	for _, show := range []string{"array", "fabric"} {
		if code := get(t, h, "/api/flows?show="+show, &out); code != 200 || out.Total != 1 || out.Rows[0].Verdict != show || out.Off != 2 {
			t.Errorf("show=%s: total %d off %d rows %+v", show, out.Total, out.Off, out.Rows)
		}
	}
}

func TestFlowShown(t *testing.T) {
	tests := []struct {
		show, verdict string
		want          bool
	}{
		{"", "array", true}, {"", "fabric", true}, {"", "normal", false}, {"", "idle", false},
		{"all", "normal", true}, {"all", "idle", true},
		{"array", "array", true}, {"array", "fabric", false}, {"array", "normal", false},
		{"fabric", "fabric", true}, {"fabric", "array", false}, {"fabric", "idle", false},
		{"bogus", "array", true}, {"bogus", "normal", false},
	}
	for _, tc := range tests {
		if got := flowShown(tc.show, tc.verdict); got != tc.want {
			t.Errorf("flowShown(%q, %q) = %v, want %v", tc.show, tc.verdict, got, tc.want)
		}
	}
}

// A slow flow whose switch exports no DAL is not blamed on the fabric.
func TestFlowVerdictNoDAL(t *testing.T) {
	ect, dal := 12.0, 1.0
	if v := verdict(FlowRow{ECTMs: &ect, IOPS: 50}); v != "unsplit" {
		t.Errorf("no DAL: %q", v)
	}
	if v := verdict(FlowRow{ECTMs: &ect, DALMs: &dal, IOPS: 50}); v != "fabric" {
		t.Errorf("low DAL: %q", v)
	}
	if !flowShown("", "unsplit") || flowShown("fabric", "unsplit") || flowShown("array", "unsplit") || !flowShown("unsplit", "unsplit") || flowShown("unsplit", "fabric") {
		t.Error("unsplit is listed by default and under its own filter, not under fabric or array")
	}
}
