package ontaprest

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// fixtureClient serves testdata files by path (and query) through h.
func fixtureClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	pw := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(pw, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse([]byte("sources:\n  - {name: cl-a, type: ontap-rest, url: \"" + srv.URL + "\", username: ro, password_file: " + pw + ", budget: {max_calls_per_second: 1000}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(cfg.Sources[0], srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func fixture(t *testing.T, w http.ResponseWriter, name string, code int) {
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Error(err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	w.Write(b)
}

func TestReadClusterAndRows(t *testing.T) {
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/cluster":
			fixture(t, w, "cluster.json", 200)
		case r.URL.Path == "/api/cluster/counter/tables/lun/rows" && r.URL.Query().Get("start.id") != "":
			fixture(t, w, "lun_rows_2.json", 200)
		case r.URL.Path == "/api/cluster/counter/tables/lun/rows":
			if got := r.URL.Query().Get("counters.name"); got != "read_ops|write_ops" {
				t.Errorf("counters.name = %q", got)
			}
			fixture(t, w, "lun_rows_1.json", 200)
		case r.URL.Path == "/api/cluster/counter/tables/fcp/rows":
			fixture(t, w, "fcp_rows.json", 200)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	cl, _, err := c.ReadCluster(ctx)
	if err != nil || cl.Name != "cl-a" || cl.Version.Major != 13 {
		t.Fatalf("cluster %+v, %v", cl, err)
	}
	s, err := c.readRows(ctx, "lun", []string{"read_ops", "write_ops"})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Rows) != 2 {
		t.Fatalf("rows %d, want 2 (two pages)", len(s.Rows))
	}
	r1 := s.Rows["/vol/vol_a/lun_1:aaaa-1"]
	if r1 == nil || r1.Vals["read_ops"] != 1000 || r1.Props["svm.name"] != "svm1" {
		t.Errorf("row 1 %+v", r1)
	}
	if _, ok := r1.Vals["read_align_histo"]; ok {
		t.Error("a histogram counter was read as a number")
	}
	r2 := s.Rows["/vol/vol_b/qt1/lun_2:bbbb-2"]
	if r2 == nil || r2.Vals["read_ops"] != 7 || !r2.Partial {
		t.Errorf("row 2 %+v", r2)
	}
	if got := lunPathOf(r2); got != "/vol/vol_b/qt1/lun_2" {
		t.Errorf("lun path %q", got)
	}
	f, err := c.readRows(ctx, "fcp", []string{"read_data", "link.speed"})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Rows["n1:0e"].Strs["link.speed"]; got != "32000000" {
		t.Errorf("link.speed %q (a string counter)", got)
	}
	// A table this release does not have is remembered for an hour: no second call.
	if _, err := c.readRows(ctx, "headroom_cpu", []string{"x"}); err == nil {
		t.Fatal("want not here")
	}
	if !c.isMissingPath(pathTables + "headroom_cpu") {
		t.Error("missing table not remembered")
	}
}

// TestRefusedFieldDropped: a 400 naming an optional field is answered by
// asking again without it, and the field is not asked again for an hour.
func TestRefusedFieldDropped(t *testing.T) {
	var calls atomic.Int32
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if strings.Contains(r.URL.Query().Get("fields"), "anti_ransomware.state") {
			fixture(t, w, "bad_field.json", 400)
			return
		}
		fixture(t, w, "volumes.json", 200)
	})
	ctx := context.Background()
	recs, fields, _, err := list[volRec](ctx, c, pathVolumes, []string{"name", "svm.name"}, []string{"anti_ransomware.state", "type"}, nil)
	if err != nil || len(recs) != 1 {
		t.Fatalf("%v %v", recs, err)
	}
	if strings.Contains(strings.Join(fields, ","), "anti_ransomware") || !strings.Contains(strings.Join(fields, ","), "type") {
		t.Errorf("fields %v", fields)
	}
	n := calls.Load()
	if _, _, _, err := list[volRec](ctx, c, pathVolumes, []string{"name", "svm.name"}, []string{"anti_ransomware.state", "type"}, nil); err != nil {
		t.Fatal(err)
	}
	if calls.Load()-n != 1 {
		t.Errorf("second read took %d calls, want 1 (refusal remembered)", calls.Load()-n)
	}
	if got := c.Refused(); len(got) != 1 {
		t.Errorf("refused %v", got)
	}
}

func TestCook(t *testing.T) {
	schema := map[string]counterSchema{
		"ops":     sch("ops", "rate", ""),
		"latency": sch("latency", "average", "ops"),
		"busy":    sch("busy", "percent", "elapsed"),
		"elapsed": sch("elapsed", "delta", ""),
		"opt":     sch("opt", "raw", ""),
	}
	mk := func(v map[string]float64) *row { return &row{Vals: v} }
	tests := []struct {
		name       string
		prev, cur  map[string]float64
		dt         float64
		want       map[string]float64
		wantAbsent []string
	}{
		{"rates and averages", map[string]float64{"ops": 1000, "latency": 0, "busy": 0, "elapsed": 0, "opt": 1},
			map[string]float64{"ops": 31000, "latency": 15e6, "busy": 30, "elapsed": 100, "opt": 80}, 300,
			map[string]float64{"ops": 100, "latency": 500, "busy": 30, "elapsed": 20, "opt": 80}, nil}, // delta per Harvest's 1-minute poll
		{"latency under 5 ops/s is 0", map[string]float64{"ops": 0, "latency": 0}, map[string]float64{"ops": 600, "latency": 9e6}, 300,
			map[string]float64{"ops": 2, "latency": 0}, nil},
		{"counter went down: nothing", map[string]float64{"ops": 5000, "latency": 10}, map[string]float64{"ops": 10, "latency": 20}, 300,
			map[string]float64{}, []string{"ops", "latency"}},
		{"no previous: only raw", nil, map[string]float64{"ops": 10, "opt": 7}, 300, map[string]float64{"opt": 7}, []string{"ops"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var prev *row
			if tc.prev != nil {
				prev = mk(tc.prev)
			}
			got := cook(prev, mk(tc.cur), schema, []string{"ops", "latency", "busy", "elapsed", "opt"}, tc.dt)
			for k, v := range tc.want {
				if g, ok := got[k]; !ok || math.Abs(g-v) > 1e-9 {
					t.Errorf("%s = %v (%v), want %v", k, g, ok, v)
				}
			}
			for _, k := range tc.wantAbsent {
				if _, ok := got[k]; ok {
					t.Errorf("%s present", k)
				}
			}
		})
	}
	if got := need(schema, []string{"latency", "busy"}); strings.Join(got, ",") != "busy,elapsed,latency,ops" {
		t.Errorf("need %v", got)
	}
}

func TestSmallParsers(t *testing.T) {
	for _, tc := range []struct{ in, vol, qt, lun string }{
		{"/vol/v1/l1", "v1", "", "l1"}, {"/vol/v1/q1/l1", "v1", "q1", "l1"}, {"odd", "", "", "odd"},
	} {
		v, q, l := lunParts(tc.in)
		if v != tc.vol || q != tc.qt || l != tc.lun {
			t.Errorf("lunParts(%q) = %q %q %q", tc.in, v, q, l)
		}
	}
	for _, tc := range []struct {
		in   string
		want float64
		ok   bool
	}{{"PT1H2M3S", 3723, true}, {"P1DT2H", 93600, true}, {"PT0S", 0, true}, {"1h", 0, false}, {"PT5X", 0, false}} {
		got, ok := isoDuration(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("isoDuration(%q) = %v %v", tc.in, got, ok)
		}
	}
	for in, want := range map[string]string{"00000001h": "1", "0000000ah": "10", "7": "7", "h": "h"} {
		if got := nsid(in); got != want {
			t.Errorf("nsid(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"DISK_SSD_aggr1_0a1b": "disk", "CPU_dblade": "cpu_dblade", "CPU_nblade_2": "cpu_nblade",
		"DELAY_CENTER_NETWORK": "network", "DELAY_CENTER_CLUSTER_INTERCONNECT": "cluster_interconnect", "Nvlog_Transfer": "nvlog_transfer"} {
		if got := resourceName(in); got != want {
			t.Errorf("resourceName(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string][2]string{"n1:vol1-wid123.DISK_SSD_a": {"vol1-wid123", "DISK_SSD_a"}, "vol.x-wid1.CPU_dblade": {"vol.x-wid1", "CPU_dblade"}} {
		w, r, ok := detailID(in)
		if !ok || w != want[0] || r != want[1] {
			t.Errorf("detailID(%q) = %q %q %v", in, w, r, ok)
		}
	}
	if got := serialHex("80Fq5+Oa3/9b"); got != "38304671352b4f61332f3962" {
		t.Errorf("serialHex %q", got)
	}
}

func TestEMSBookend(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 30, 0, 0, time.UTC)
	body := `{"records":[
 {"time":"2026-12-10T10:00:00Z","node":{"name":"n1"},"message":{"name":"LUN.offline","severity":"error"},"parameters":[{"name":"lun_path","value":"/vol/v/l"},{"name":"vserver_name","value":"s"}]},
 {"time":"2026-12-10T10:05:00Z","node":{"name":"n1"},"message":{"name":"wafl.vol.full","severity":"alert"},"parameters":[{"name":"volume_name","value":"v"},{"name":"vserver_name","value":"s"}]},
 {"time":"2026-12-10T10:10:00Z","node":{"name":"n1"},"message":{"name":"LUN.online","severity":"notice"},"parameters":[{"name":"lun_path","value":"/vol/v/l"},{"name":"vserver_name","value":"s"}]}
],"num_records":3}`
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Query().Get("time"), ">") || !strings.Contains(r.URL.Query().Get("message.name"), "LUN.*") {
			t.Errorf("query %v", r.URL.Query())
		}
		w.Write([]byte(body))
	})
	var st emsState
	if err := c.readEMS(context.Background(), &st, now); err != nil {
		t.Fatal(err)
	}
	vals := map[string]float64{}
	for _, s := range emsSamples(&st, "cl-a", "dc", "cl-a", now) {
		for _, l := range s.Labels {
			if l.Name == "message" {
				vals[l.Value] = s.Value
			}
		}
	}
	if vals["LUN.offline"] != 0 || vals["wafl.vol.full"] != 1 {
		t.Errorf("ems %v", vals)
	}
	if _, ok := vals["LUN.online"]; ok {
		t.Error("the bookend itself was written")
	}
	// The cleared event is written once, then dropped.
	for _, s := range emsSamples(&st, "cl-a", "dc", "cl-a", now) {
		for _, l := range s.Labels {
			if l.Name == "message" && l.Value == "LUN.offline" {
				t.Error("cleared event written twice")
			}
		}
	}
}

// TestInsideNode: the system:node, wafl, disk:constituent and fcp error rows
// (array counters included) cook into Harvest's names: domain_busy and
// cp_count per metric, cp_count and link errors per minute, the aggregate's
// mean and max disk busy (spares left out, the node its home node).
func TestInsideNode(t *testing.T) {
	files := map[string]string{"system:node": "node_rows.json", "wafl": "wafl_rows.json", "disk:constituent": "disk_rows.json", "fcp": "fcp_err_rows.json"}
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		tb := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, pathTables), "/rows")
		if f, ok := files[tb]; ok {
			fixture(t, w, f, 200)
			return
		}
		http.NotFound(w, r)
	})
	schema := map[string]map[string]counterSchema{
		"system:node": {"cpu_busy": sch("cpu_busy", "percent", "cpu_elapsed_time"), "average_processor_busy_percent": sch("average_processor_busy_percent", "percent", "cpu_elapsed_time"),
			"domain_busy": sch("domain_busy", "percent", "cpu_elapsed_time"), "cpu_elapsed_time": sch("cpu_elapsed_time", "delta", "")},
		"wafl": {"cp_count": sch("cp_count", "delta", ""), "cp_phase_times": sch("cp_phase_times", "percent", "total_cp_msecs"),
			"total_cp_msecs": sch("total_cp_msecs", "delta", ""), "total_cp_util": sch("total_cp_util", "percent", "cpu_elapsed_time"), "cpu_elapsed_time": sch("cpu_elapsed_time", "delta", "")},
		"disk:constituent": {"disk_busy_percent": sch("disk_busy_percent", "percent", "base_for_disk_busy"), "base_for_disk_busy": sch("base_for_disk_busy", "delta", "")},
		"fcp": {"invalid.crc": sch("invalid.crc", "delta", ""), "invalid.transmission_word": sch("invalid.transmission_word", "delta", ""),
			"link_failure": sch("link_failure", "delta", ""), "loss_of_sync": sch("loss_of_sync", "delta", ""), "loss_of_signal": sch("loss_of_signal", "delta", "")},
	}
	inv := &Inventory{Cluster: "cl-a", Aggrs: []aggrRec{{Name: "aggr1", HomeNode: named{Name: "n1"}}}}
	inv.index()
	in := perfInput{vals: map[string]map[string]map[string]float64{}, rows: map[string]map[string]*row{}, at: map[string]time.Time{}}
	for _, tr := range perfTables {
		sc, ok := schema[tr.Table]
		if !ok {
			continue
		}
		s, err := c.readRows(context.Background(), tr.Table, need(sc, tr.Want))
		if err != nil {
			t.Fatal(err)
		}
		in.vals[tr.Table], in.rows[tr.Table] = map[string]map[string]float64{}, s.Rows
		for id, r := range s.Rows {
			zero := &row{Vals: map[string]float64{}}
			for k := range r.Vals {
				zero.Vals[k] = 0
			}
			in.vals[tr.Table][id] = cook(zero, r, sc, tr.Want, 300)
		}
	}
	got := map[string]float64{}
	for _, x := range perfSamples(inv, in, "dc1", "cl-a") {
		var ls []string
		for _, l := range x.Labels {
			if l.Name == "node" || l.Name == "metric" || l.Name == "aggr" || l.Name == "port" {
				ls = append(ls, l.Name+"="+l.Value)
			}
		}
		got[x.Name+"{"+strings.Join(ls, ",")+"}"] = x.Value
	}
	for k, want := range map[string]float64{
		"node_cpu_busy{node=n1}": 50, "node_avg_processor_busy{node=n1}": 40,
		"node_cpu_domain_busy{metric=idle,node=n1}": 200, "node_cpu_domain_busy{metric=kahuna,node=n1}": 15,
		"wafl_cp_count{metric=timer,node=n1}": 4, "wafl_cp_count{metric=back_to_back,node=n1}": 5,
		"wafl_cp_phase_times{metric=P2_FLUSH,node=n1}": 55, "wafl_cp_phase_times{metric=P2V_INOFILE,node=n1}": 10, "wafl_total_cp_util{node=n1}": 30,
		"aggr_disk_busy{aggr=aggr1,node=n1}": (20 + 30 + 95) / 3.0, "aggr_disk_max_busy{aggr=aggr1,node=n1}": 95,
		"fcp_invalid_crc{node=n1,port=0e}": 2, "fcp_invalid_transmission_word{node=n1,port=0e}": 4, "fcp_link_failure{node=n1,port=0e}": 1,
		"fcp_loss_of_sync{node=n1,port=0e}": 1, "fcp_loss_of_signal{node=n1,port=0e}": 0,
	} {
		if g, ok := got[k]; !ok || math.Abs(g-want) > 1e-9*math.Max(1, want) {
			t.Errorf("%s = %v (present %v), want %v", k, g, ok, want)
		}
	}
	if n := len(got); n != 16 {
		t.Errorf("%d series, want 16: %v", n, got)
	}
}

// A next link that points at a page already read must not be followed again
// (a looping answer would cost 10000 calls on the cluster).
func TestPagesStopOnRepeatedNext(t *testing.T) {
	var calls atomic.Int32
	c := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"records":[{"name":"a"}],"num_records":1,"_links":{"next":{"href":"/api/storage/volumes?start.name=a&max_records=1"}}}`))
	})
	recs, _, err := pages[volRec](context.Background(), c, "/api/storage/volumes?max_records=1")
	if err != nil {
		t.Fatal(err)
	}
	if n := calls.Load(); n > 3 || len(recs) > 3 {
		t.Errorf("%d calls, %d records: followed a repeating next link", n, len(recs))
	}
}
