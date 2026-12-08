package powerflex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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

// fakeGateway serves the fixtures. v3 answers like a 3.x gateway (no /rest/auth/login).
type fakeGateway struct {
	t        *testing.T
	v3       bool
	calls    atomic.Int32
	expired  atomic.Bool // next authenticated call gets 401
	dropVol  string      // left out of the first statistics answer
	noVols   atomic.Bool // Volume/instances answers [] (MDM switchover)
	lastBody string
	login4   int    // if set, /rest/auth/login answers this status
	bulkCode int    // if set, the bulk statistics query answers this status
	version  string // if set, replaces systemVersionName
	perType  atomic.Int32
}

func (g *fakeGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.calls.Add(1)
	switch {
	case r.URL.Path == "/rest/auth/login":
		if g.login4 != 0 {
			w.WriteHeader(g.login4)
			return
		}
		if g.v3 {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"access_token": "tok4"})
		return
	case r.URL.Path == "/api/login":
		if u, p, _ := r.BasicAuth(); u != "sanset-ro" || p != "secret" {
			w.WriteHeader(401)
			return
		}
		json.NewEncoder(w).Encode("tok3")
		return
	}
	a := r.Header.Get("Authorization")
	_, p, _ := r.BasicAuth()
	if g.expired.Swap(false) || !(a == "Bearer tok4" || p == "tok3") {
		w.WriteHeader(401)
		return
	}
	if r.Method == http.MethodPost {
		b, _ := io.ReadAll(r.Body)
		g.lastBody = string(b)
		raw, _ := os.ReadFile("testdata/stats.json")
		var st Stats
		json.Unmarshal(raw, &st)
		var req struct {
			List []selected `json:"selectedStatisticsList"`
		}
		if typ, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/api/types/"), "/instances/action/querySelectedStatistics"); ok && typ != r.URL.Path {
			g.perType.Add(1)
			var one selected
			json.Unmarshal(b, &one)
			out := map[string]map[string]json.RawMessage{}
			for _, id := range one.IDs {
				if v, ok := st[typ][id]; ok {
					out[id] = v
				}
			}
			json.NewEncoder(w).Encode(out)
			return
		}
		if r.URL.Path != "/api/instances/querySelectedStatistics" {
			g.t.Errorf("POST %s", r.URL.Path)
		}
		if g.bulkCode != 0 {
			w.WriteHeader(g.bulkCode)
			return
		}
		json.Unmarshal(b, &req)
		out := Stats{}
		for _, s := range req.List {
			out[s.Type] = map[string]map[string]json.RawMessage{}
			for _, id := range s.IDs {
				if id == g.dropVol {
					g.dropVol = ""
					continue
				}
				if v, ok := st[s.Type][id]; ok {
					out[s.Type][id] = v
				}
			}
		}
		json.NewEncoder(w).Encode(out)
		return
	}
	typ := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/types/"), "/instances")
	if typ == "Volume" && g.noVols.Load() {
		w.Write([]byte("[]"))
		return
	}
	raw, err := os.ReadFile(filepath.Join("testdata", typ+".json"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if typ == "System" && g.version != "" {
		var sys []map[string]any
		json.Unmarshal(raw, &sys)
		for _, x := range sys {
			x["systemVersionName"] = g.version
		}
		raw, _ = json.Marshal(sys)
	}
	w.Write(raw)
}

func source(t *testing.T, url string) config.Source {
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("secret\n"), 0o600)
	cfg, err := config.Parse([]byte("sources:\n  - {name: pflex-dc1, type: powerflex, url: https://gw, username: sanset-ro, password_file: " + pw + "}\n"))
	if err != nil {
		t.Fatal(err)
	}
	s := cfg.Sources[0]
	s.URL = url
	s.Budget.MaxCallsPerSecond = 1000
	return s
}

func TestCycle(t *testing.T) {
	for _, v3 := range []bool{false, true} {
		g := &fakeGateway{t: t, v3: v3, dropVol: "4a1b3c2d00000006"}
		srv := httptest.NewServer(g)
		c, _ := New(source(t, srv.URL), nil)
		dir := t.TempDir()
		col := NewCollector(c, dir)
		now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
		r, err := col.Cycle(context.Background(), now)
		if err != nil {
			t.Fatalf("v3=%v: %v", v3, err)
		}
		inv := r.Inventory
		if inv == nil || inv.SystemID != "7b2f7c3a3fa1e00f" || len(inv.Volumes) != 4 || len(inv.SDCs) != 3 || strings.Join(inv.Volumes[0].SDCs, ",") != "sdc0000000000001,sdc0000000000002" {
			t.Fatalf("inventory %+v", inv)
		}
		// Space held: alone in its VTree gives the VTree's; a VTree shared with
		// a snapshot gives nothing (the two cannot be told apart).
		if a := inv.Volumes[0].AllocBytes; a == nil || *a != 268435456*1024 {
			t.Errorf("v3=%v vmfs-pflex-01 allocated %v, want 256 GiB", v3, a)
		}
		if inv.Volumes[1].AllocBytes != nil || inv.Volumes[2].AllocBytes != nil || inv.Volumes[3].AllocBytes != nil {
			t.Errorf("v3=%v allocated set without a VTree of its own", v3)
		}
		if inv.Volumes[3].Ancestor != "4a1b3c2d00000007" {
			t.Errorf("v3=%v snapshot ancestor %q", v3, inv.Volumes[3].Ancestor)
		}
		if saved, _ := LoadDir(dir); len(saved) != 1 {
			t.Error("inventory not saved")
		}
		if r.Pull.Progress != 1 {
			t.Errorf("progress %v: the dropped volume was not re-fetched", r.Pull.Progress)
		}
		vals := map[string]float64{}
		for _, s := range r.Samples {
			vol := ""
			for _, l := range s.Labels {
				if l.Name == "volume" {
					vol = l.Value
				}
			}
			if vol == "vmfs-pflex-01" || strings.HasPrefix(s.Name, "sanset_powerflex_pool_") {
				vals[s.Name] = s.Value
			}
		}
		want := map[string]float64{
			"sanset_powerflex_volume_read_iops":              1000,
			"sanset_powerflex_volume_read_bytes_per_second":  8000 * 1024,
			"sanset_powerflex_volume_read_latency_ms":        0.5,
			"sanset_powerflex_pool_used_bytes":               2147483648 * 1024 / 2, // usable: one mirror copy
			"sanset_powerflex_pool_raw_used_bytes":           2147483648 * 1024,
			"sanset_powerflex_pool_read_iops":                4000,
			"sanset_powerflex_pool_rebuild_bytes_per_second": 2 * 512000 * 1024 / 5,
			"sanset_powerflex_pool_degraded_bytes":           1048576 * 1024,
		}
		for k, w := range want {
			if vals[k] != w {
				t.Errorf("v3=%v %s = %v, want %v", v3, k, vals[k], w)
			}
		}
		disk := map[string]float64{}
		for _, s := range r.Samples {
			if s.Name == "sanset_powerflex_sds_disk_write_latency_ms" {
				for _, l := range s.Labels {
					if l.Name == "sds" {
						disk[l.Value] = s.Value
					}
				}
			}
		}
		if disk["sds-a-01"] != 38 || disk["sds-a-02"] != 0.4 {
			t.Errorf("v3=%v slowest disk per SDS %v, want sds-a-01 38 ms (its worst disk), sds-a-02 0.4", v3, disk)
		}
		if _, ok := vals["sanset_powerflex_volume_write_latency_ms"]; ok {
			t.Error("latency with zero operations must be skipped")
		}

		// Five minutes later, token expired: one re-login, no inventory.
		g.expired.Store(true)
		calls := g.calls.Load()
		r, err = col.Cycle(context.Background(), now.Add(5*time.Minute))
		if err != nil || r.Inventory != nil {
			t.Fatalf("second cycle: %v %v", err, r.Inventory)
		}
		if n := g.calls.Load() - calls; n != 4 { // 401, login, retry, disk latency
			t.Errorf("v3=%v: second cycle %d calls, want 4", v3, n)
		}
		srv.Close()
	}
}

func TestDeviceIDs(t *testing.T) {
	inv := &Inventory{SystemID: "7B2F7C3A3FA1E00F"}
	got := inv.DeviceIDs("4A1B3C2D00000005")
	if got[0] != "eui.7b2f7c3a3fa1e00f4a1b3c2d00000005" || got[1] != "eui.4a1b3c2d000000057b2f7c3a3fa1e00f" {
		t.Errorf("%v", got)
	}
}

func TestProbe(t *testing.T) {
	srv := httptest.NewServer(&fakeGateway{t: t})
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	r := c.Probe(context.Background(), time.Now())
	if r.Err != "" || r.Notes["auth"] != "4.x /rest/auth/login" || r.Notes["volumes"] != "4" || r.Version == "" {
		t.Errorf("%+v", r)
	}
	steps := map[string]bool{}
	for _, s := range r.Steps {
		steps[s.Name] = s.Err == ""
	}
	for _, s := range []string{"pool net capacity (field check)", "vtrees (field check)", "vtree net capacity (field check)"} {
		if !steps[s] {
			t.Errorf("step %q missing or failed: %+v", s, r.Steps)
		}
	}
}

// Pool capacity is usable (one mirror copy), from the net fields when the
// gateway has them, else raw / 2.
func TestPoolCapacity(t *testing.T) {
	tests := []struct {
		name       string
		props      string
		total, use float64 // bytes
	}{
		{"net fields", `{"maxCapacityInKb":1000,"capacityInUseInKb":600,"netCapacityInUseInKb":300,"netUnusedCapacityInKb":150}`, 450 * 1024, 300 * 1024},
		{"raw only: half", `{"maxCapacityInKb":1000,"capacityInUseInKb":600}`, 500 * 1024, 300 * 1024},
		{"nothing", `{}`, 0, 0},
	}
	for _, tt := range tests {
		var props map[string]json.RawMessage
		if err := json.Unmarshal([]byte(tt.props), &props); err != nil {
			t.Fatal(err)
		}
		got := map[string]float64{}
		for _, c := range poolCapacity(props) {
			got[c.name] = c.bytes
		}
		if got["sanset_powerflex_pool_capacity_bytes"] != tt.total || got["sanset_powerflex_pool_used_bytes"] != tt.use {
			t.Errorf("%s: %v", tt.name, got)
		}
		if tt.total > 0 && got["sanset_powerflex_pool_raw_capacity_bytes"] != 1000*1024 {
			t.Errorf("%s: raw kept as %v", tt.name, got["sanset_powerflex_pool_raw_capacity_bytes"])
		}
	}
}

func TestLoginFallback(t *testing.T) {
	tests := []struct {
		name     string
		login4   int
		wantNote string
		wantErr  bool
	}{
		{"4.x", 0, "4.x /rest/auth/login", false},
		{"404", 404, "3.x /api/login", false},
		{"405", 405, "3.x /api/login", false},
		{"400", 400, "3.x /api/login", false},
		{"401", 401, "3.x /api/login", false},
		{"403", 403, "3.x /api/login", false},
		{"500 is not a fallback", 500, "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := &fakeGateway{t: t, login4: tc.login4}
			srv := httptest.NewServer(g)
			defer srv.Close()
			src := source(t, srv.URL)
			src.Budget.Retries = new(int) // no retries
			c, _ := New(src, nil)
			err := c.Login(context.Background())
			if (err != nil) != tc.wantErr {
				t.Fatalf("err %v", err)
			}
			if err == nil {
				if got := map[string]string{"bearer": "4.x /rest/auth/login", "basic": "3.x /api/login"}[c.mode]; got != tc.wantNote {
					t.Fatalf("mode %q, want %q", got, tc.wantNote)
				}
			}
		})
	}
	// Both refused: the error names both, and 3.x is not remembered.
	g := &fakeGateway{t: t, login4: 401}
	srv := httptest.NewServer(g)
	defer srv.Close()
	src := source(t, srv.URL)
	src.PasswordFile, src.PasswordEnv = "", "SANSET_TEST_PF_PW"
	t.Setenv("SANSET_TEST_PF_PW", "wrong")
	c, _ := New(src, nil)
	err := c.Login(context.Background())
	if err == nil || !strings.Contains(err.Error(), "4.x") || !strings.Contains(err.Error(), "3.x") || c.v3 {
		t.Fatalf("err %v v3 %v", err, c.v3)
	}
}

func TestGen2Refused(t *testing.T) {
	tests := []struct {
		version string
		gen2    bool
	}{
		{"DellEMC PowerFlex Version: R4_6.0.0", false},
		{"DellEMC ScaleIO Version: R3_6.700.103", false},
		{"Dell PowerFlex Version: R5_0.0.0", true},
		{"5.0.0.123", true},
		{"", false},
	}
	for _, tc := range tests {
		if got := major(tc.version) >= 5; got != tc.gen2 {
			t.Errorf("major(%q) = %d", tc.version, major(tc.version))
		}
	}
	g := &fakeGateway{t: t, version: "Dell PowerFlex Version: R5_0.0.0"}
	srv := httptest.NewServer(g)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	_, err := c.ReadInventory(context.Background(), time.Now())
	if !errors.Is(err, ErrGen2) || !strings.Contains(err.Error(), "/dtapi") {
		t.Fatalf("err %v, want ErrGen2", err)
	}
}

func TestPerTypeStatisticsFallback(t *testing.T) {
	for _, code := range []int{404, 400} {
		g := &fakeGateway{t: t, bulkCode: code}
		srv := httptest.NewServer(g)
		c, _ := New(source(t, srv.URL), nil)
		r := c.Probe(context.Background(), time.Now())
		srv.Close()
		if r.Err != "" || r.Notes["statistics query"] != "per-type" || g.perType.Load() == 0 {
			t.Fatalf("%d: err %q notes %v per-type calls %d", code, r.Err, r.Notes, g.perType.Load())
		}
		if r.Notes["samples"] == "0" || r.Notes["samples"] == "" {
			t.Fatalf("%d: no samples through the per-type query: %v", code, r.Notes)
		}
	}
	g := &fakeGateway{t: t}
	srv := httptest.NewServer(g)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	if r := c.Probe(context.Background(), time.Now()); r.Notes["statistics query"] != "bulk" || g.perType.Load() != 0 {
		t.Fatalf("bulk gateway used per-type: %v", r.Notes)
	}
}

// An empty volume list (MDM switchover) must not replace the last good
// inventory, in memory or saved, until it repeats three reads in a row.
func TestEmptyVolumesKeepLastGood(t *testing.T) {
	for _, restart := range []bool{false, true} {
		g := &fakeGateway{t: t}
		srv := httptest.NewServer(g)
		c, _ := New(source(t, srv.URL), nil)
		dir := t.TempDir()
		col := NewCollector(c, dir)
		now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
		if _, err := col.Cycle(context.Background(), now); err != nil {
			t.Fatal(err)
		}
		if restart {
			col = NewCollector(c, dir) // new leader: only the saved file is known
		}
		g.noVols.Store(true)
		for i := 1; i <= 3; i++ {
			now = now.Add(time.Hour)
			r, _ := col.Cycle(context.Background(), now)
			saved, _ := LoadDir(dir)
			keep := i < 3
			if keep && (r.Inventory != nil || len(col.inv.Volumes) != 4 || len(saved[0].Volumes) != 4) {
				t.Fatalf("restart=%v read %d: last good not kept (mem %d)", restart, i, len(col.inv.Volumes))
			}
			if keep && r.Pull.Objects == 0 {
				t.Errorf("restart=%v read %d: statistics stopped", restart, i)
			}
			if !keep && (len(col.inv.Volumes) != 0 || len(saved[0].Volumes) != 0) {
				t.Fatalf("restart=%v: third empty read in a row not believed", restart)
			}
		}
		srv.Close()
	}
}
