package vast

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sim"
)

func source(t *testing.T, url string, token bool) config.Source {
	t.Helper()
	dir := t.TempDir()
	pw := filepath.Join(dir, "pw")
	if err := os.WriteFile(pw, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := config.Source{Name: "v", Type: config.TypeVAST, URL: url, Username: "sim", PasswordFile: pw,
		Interval: config.Duration{Duration: 5 * time.Minute}, Budget: config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}}
	if token {
		tok := filepath.Join(dir, "tok")
		os.WriteFile(tok, []byte(sim.VASTToken+"\n"), 0o600)
		s.Username, s.PasswordFile, s.TokenFile = "", "", tok
	}
	return s
}

// Each simulated release (5.x JWT and paging, 4.x /api basic auth with plain
// arrays and no volume analytics, 5.3 API token with comma ids and ms
// latency) is found on its own and gives the same picture.
func TestEveryRelease(t *testing.T) {
	e := sim.New(sim.Small, 1)
	for k, want := range []struct {
		base, mode, mapping, volHow string
	}{
		{"/api/latest", modeBearer, "blockmappings", "ad hoc"},
		{"/api", modeBasic, "per host", "top 100 (monitors/topn)"},
		{"/api/v7", modeAPIToken, "per host", "ad hoc"},
	} {
		t.Run(sim.VASTName(k), func(t *testing.T) {
			srv := httptest.NewServer(e.VAST(k))
			defer srv.Close()
			c, err := New(source(t, srv.URL, k == 2), nil)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			col := NewCollector(c, dir)
			now := time.Now()
			r, err := col.Cycle(context.Background(), now)
			if err != nil {
				t.Fatalf("cycle: %v", err)
			}
			if c.Base() != want.base || c.Mode() != want.mode {
				t.Errorf("found %s %s, want %s %s", c.Base(), c.Mode(), want.base, want.mode)
			}
			inv := r.Inventory
			if inv == nil || inv.Cluster != sim.VASTName(k) || len(inv.Volumes) != 30 || len(inv.Views) != 5 || len(inv.CNodes) != 4 {
				t.Fatalf("inventory %+v", inv)
			}
			if inv.Mapping != want.mapping {
				t.Errorf("mapping read %q, want %q", inv.Mapping, want.mapping)
			}
			if inv.Capacity.PhysicalBytes == 0 || inv.Capacity.LogicalUsedBytes == 0 || inv.Capacity.DRR == 0 {
				t.Errorf("capacity %+v", inv.Capacity)
			}
			mapped := 0
			for _, v := range inv.Volumes {
				if len(v.Hosts) > 0 {
					mapped++
				}
				if len(v.DeviceIDs()) == 0 {
					t.Errorf("volume %s: no device id from nguid %q", v.Name, v.NGUID)
				}
			}
			if mapped < 10 {
				t.Errorf("%d volumes mapped", mapped)
			}
			if col.How[ObjVolume] != want.volHow {
				t.Errorf("volumes read by %q, want %q", col.How[ObjVolume], want.volHow)
			}
			// Every release reads all it can give: 4.x has no per-view or
			// per-volume ad hoc query, so its expected count leaves those out
			// (vast-02 read "late, 16%" every cycle).
			if r.Pull.Progress < 0.999 {
				t.Errorf("progress %.2f (objects %d), want 1: how %v", r.Pull.Progress, r.Pull.Objects, col.How)
			}
			if k == 1 { // more volumes than topn gives (site: thousands over 100): still complete
				col.TopN = 3
				r2, err := col.Cycle(context.Background(), now.Add(5*time.Minute))
				if err != nil || r2.Pull.Progress < 0.999 || r2.Pull.Objects == 0 {
					t.Errorf("4.x with top 3: progress %.2f objects %d err %v", r2.Pull.Progress, r2.Pull.Objects, err)
				}
			}
			byName := map[string][]float64{}
			for _, s := range r.Samples {
				byName[s.Name] = append(byName[s.Name], s.Value)
				if s.Time.After(now) {
					t.Fatalf("sample in the future: %v", s)
				}
			}
			for _, n := range []string{"sanset_vast_cluster_read_iops", "sanset_vast_cluster_write_latency_ms", "sanset_vast_cluster_read_bytes_per_second", "sanset_vast_volume_write_latency_ms"} {
				if len(byName[n]) == 0 {
					t.Errorf("no %s (have %d names)", n, len(byName))
				}
			}
			// Units found from the numbers: latency in ms between 0.1 and 20,
			// bandwidth about 16 KB per I/O.
			for _, v := range byName["sanset_vast_volume_write_latency_ms"] {
				if v < 0.1 || v > 20 {
					t.Fatalf("volume latency %v ms: unit not found", v)
				}
			}
			if k == 1 {
				for _, v := range byName["sanset_vast_volume_read_bytes_per_second"] {
					if v < 1e6 {
						t.Fatalf("MB/s not found: %v", v)
					}
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "vast-v.json")); err != nil {
				t.Errorf("inventory not saved: %v", err)
			}
			st := map[string]bool{}
			for _, s := range r.State {
				st[s.Name] = true
			}
			for _, n := range []string{"sanset_vast_cluster_physical_bytes", "sanset_vast_node_up", "sanset_vast_quota_used_bytes", "sanset_vast_volume_size_bytes"} {
				if !st[n] {
					t.Errorf("no state %s", n)
				}
			}
		})
	}
}

// A refill asks the window from the gap, and the samples carry the source's
// times (bucket ends), never the collection time.
func TestRefillWindow(t *testing.T) {
	e := sim.New(sim.Small, 1)
	srv := httptest.NewServer(e.VAST(0))
	defer srv.Close()
	c, _ := New(source(t, srv.URL, false), nil)
	col := NewCollector(c, "")
	now := time.Now().Truncate(5 * time.Minute).Add(70 * time.Second)
	col.RefillFrom(now.Add(-40 * time.Minute).Truncate(5 * time.Minute))
	r, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	times := map[time.Time]bool{}
	for _, s := range r.Samples {
		if s.Name == "sanset_vast_cluster_read_iops" {
			times[s.Time] = true
			if s.Time.Sub(s.Time.Truncate(5*time.Minute)) != 0 {
				t.Fatalf("sample at %v: not a bucket end", s.Time)
			}
		}
	}
	if len(times) != 8 {
		t.Errorf("%d buckets refilled, want 8", len(times))
	}
}

// Only GETs, plus the one sign-in POST: SANset never changes a VAST cluster.
func TestReadOnly(t *testing.T) {
	e := sim.New(sim.Small, 1)
	h := e.VAST(0)
	var writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && !(r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/token/")) {
			writes.Add(1)
		}
		h.ServeHTTP(w, r)
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL, false), nil)
	if _, err := NewCollector(c, "").Cycle(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if writes.Load() != 0 {
		t.Fatalf("%d calls that are not reads", writes.Load())
	}
}

func TestClassify(t *testing.T) {
	for in, want := range map[string]propUnit{
		"ProtoMetrics,proto_name=ProtoCommon,rd_latency": {"read_latency_ms", 0},
		"wr_latency_ms": {"write_latency_ms", 1},
		"rd_bw_mb":      {"read_bytes_per_second", 1e6},
		"write_iops":    {"write_iops", 1},
		"rd_md_iops":    {},
	} {
		got, ok := classify(in)
		if got != want || ok != (want.metric != "") {
			t.Errorf("%s: %+v %v", in, got, ok)
		}
	}
}

func TestDeviceIDs(t *testing.T) {
	v := Volume{NGUID: "D1A2B3C4-0011-2233-4455-66778899aabb"}
	ids := v.DeviceIDs()
	if len(ids) != 2 || ids[0] != "eui.d1a2b3c400112233445566778899aabb" || ids[1] != "eui.c4b3a2d111003322445566778899aabb" {
		t.Fatalf("%v", ids)
	}
}

func TestDecodePage(t *testing.T) {
	items, next, paged, err := decodePage(json.RawMessage(`{"count":3,"next":"x","results":[{"id":1}]}`))
	if err != nil || !next || !paged || len(items) != 1 {
		t.Fatal(items, next, paged, err)
	}
	items, next, _, _ = decodePage(json.RawMessage(`[{"id":1},{"id":2}]`))
	if next || len(items) != 2 {
		t.Fatal(items)
	}
}

// An analytics answer with no prop_list: the columns are the metrics asked.
func TestParseMonitorWithoutPropList(t *testing.T) {
	asked := []string{"ProtoMetrics,proto_name=ProtoCommon,rd_iops", "ProtoMetrics,proto_name=ProtoCommon,rd_latency"}
	for name, raw := range map[string]string{
		"with object id": `{"data":[["2026-12-12T10:05:00Z","7",120,350]]}`,
		"no object id":   `{"data":[["2026-12-12T10:05:00Z",120,350]]}`,
		"with prop_list": `{"prop_list":["timestamp","object_id","` + asked[0] + `","` + asked[1] + `"],"data":[["2026-12-12T10:05:00Z","7",120,350]]}`,
	} {
		pts, _, err := parseMonitor([]byte(raw), asked...)
		if err != nil || len(pts) != 1 {
			t.Fatalf("%s: %v %v", name, pts, err)
		}
		p := pts[0]
		if p.Values[asked[0]] != 120 || p.Values[asked[1]] != 350 {
			t.Errorf("%s: values %v", name, p.Values)
		}
		if name != "no object id" && p.Object != "7" {
			t.Errorf("%s: object %q", name, p.Object)
		}
	}
}

// A VMS downgraded from /api/v7 to /api/v6 under a running client: the first
// 404 finds the new root once; a path that is simply missing does not loop.
func TestRootFoundAgainAfter404(t *testing.T) {
	var root atomic.Value
	root.Store("/api/v7")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		p := r.URL.Path
		cur := root.Load().(string)
		if !strings.HasPrefix(p, cur+"/") || strings.HasSuffix(p, "/nothere/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[{"id":1}]`))
	}))
	defer srv.Close()
	c, _ := New(source(t, srv.URL, true), nil)
	var raw json.RawMessage
	if err := c.get(context.Background(), "/views/", &raw); err != nil || c.Base() != "/api/v7" {
		t.Fatal(err, c.Base())
	}
	root.Store("/api/v6")
	if err := c.get(context.Background(), "/views/", &raw); err != nil || c.Base() != "/api/v6" {
		t.Fatal(err, c.Base())
	}
	n := calls.Load()
	for i := 0; i < 3; i++ {
		if err := c.get(context.Background(), "/nothere/", &raw); err == nil {
			t.Fatal("want 404")
		}
	}
	if d := calls.Load() - n; d != 3 {
		t.Errorf("%d calls for 3 missing paths, want 3 (no rediscovery within the hour)", d)
	}
}
