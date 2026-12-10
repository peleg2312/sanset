package powerflex

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

func TestIsGen2(t *testing.T) {
	for _, tc := range []struct {
		genType, versionInfo, systemVersion string
		want                                bool
	}{
		{"", "", "DellEMC PowerFlex Version: R4_6.0.0", false},
		{"", "", "DellEMC ScaleIO Version: R3_6.700.103", false},
		{"", "R3_8.0.0", "DellEMC PowerFlex Version: R3_8.0.0", false},
		{"", "R5_0.0.0", "", true},
		{"EC", "", "", true},
		{"ec", "", "DellEMC PowerFlex Version: R4_5.2100.0", true},
		// A 4.5 system behind a 5.x PowerFlex Manager: API 5.x, system 4.5.
		{"", "R4_5.6000.162", "DellEMC PowerFlex Version: R4_5.6000.162", false},
		{"", "", "5.0.0.123", true},
		{"", "", "", false},
	} {
		if got := isGen2(tc.genType, tc.versionInfo, tc.systemVersion); got != tc.want {
			t.Errorf("isGen2(%q, %q, %q) = %v", tc.genType, tc.versionInfo, tc.systemVersion, got)
		}
	}
}

// gen2Gateway answers like a PowerFlex 5.x gateway, with the shapes from
// Dell's Ansible storagepool_v2 sample and PyPowerFlex gen2 objects.
type gen2Gateway struct {
	t          *testing.T
	legacy     atomic.Int32 // querySelectedStatistics calls (must stay 0)
	metricsN   atomic.Int32
	activity   atomic.Int32 // pool activity asks
	refuseAct  bool
	lastBodies []string
}

const gen2TS = "2026-12-08T10:00:00Z"

func (g *gen2Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/rest/auth/login" {
		json.NewEncoder(w).Encode(map[string]string{"access_token": "tok5"})
		return
	}
	if r.Header.Get("Authorization") != "Bearer tok5" {
		w.WriteHeader(401)
		return
	}
	out := func(s string) { w.Write([]byte(s)) }
	switch r.URL.Path {
	case "/api/types/System/instances":
		out(`[{"id":"5e3c00000000000a","name":"pf5","systemVersionName":"DellEMC PowerFlex Version: R5_0.0.1","genType":"EC","mdmCluster":{"master":{"versionInfo":"R5_0.0.1"}}}]`)
	case "/api/types/StoragePool/instances":
		out(`[{"id":"5dabf3f800000000","name":"SP-EC","protectionDomainId":"pd1","deviceGroupId":"39a898be00000000","protectionScheme":"TwoPlusTwo","spHealthState":"Protected","rawSizeGB":10240,"physicalSizeGB":5120,"genType":"EC"},
		      {"id":"5dabf3f800000001","name":"SP-EC2","protectionDomainId":"pd1","deviceGroupId":"39a898be00000000","protectionScheme":"EightPlusTwo","spHealthState":"Degraded","rawSizeGB":10240,"genType":"EC"}]`)
	case "/api/types/Volume/instances":
		out(`[{"id":"a67d41050000001d","name":"vol1","sizeInKb":104857600,"storagePoolId":"5dabf3f800000000","volumeType":"ThinProvisioned","genType":"EC","mappedSdcInfo":[{"sdcId":"sdc1","hostType":"SdcHost"},{"sdcId":"nvme1","hostType":"NVMeHost"}]},
		      {"id":"a67d41050000001e","name":"vol2","sizeInKb":104857600,"storagePoolId":"5dabf3f800000001","volumeType":"ThinProvisioned","genType":"EC","mappedSdcInfo":[]}]`)
	case "/api/types/Sdc/instances":
		out(`[{"id":"sdc1","name":"esx01","sdcIp":"10.0.0.1","osType":"Esx","mdmConnectionState":"Connected","hostType":"SdcHost"},
		      {"id":"nvme1","name":"lnx-nvme","hostType":"NVMeHost","nqn":"nqn.2014-08.org.nvmexpress:uuid:1234"}]`)
	case "/api/types/Node/instances":
		out(`[{"id":"node1","name":"sn-01","protectionDomainId":"pd1"},{"id":"node2","name":"sn-02","protectionDomainId":"pd1"}]`)
	case "/api/types/Device/instances":
		out(`[{"id":"dev1","name":"/dev/nvme0n1","nodeId":"node1","deviceGroupId":"39a898be00000000","maxCapacityInKb":1000},
		      {"id":"dev2","name":"/dev/nvme0n1","nodeId":"node2","deviceGroupId":"39a898be00000000","maxCapacityInKb":1000}]`)
	case "/api/types/ProtectionDomain/instances":
		out(`[{"id":"pd1","name":"PD1","protectionDomainState":"Active","genType":"EC"}]`)
	case "/api/version":
		out(`"5.0"`)
	case pathQuery, "/api/types/Volume/instances/action/querySelectedStatistics":
		g.legacy.Add(1)
		w.WriteHeader(400)
		out(`{"message":"Object of type Volume with id a67d41050000001d has GenType EC, which is not supported by this API","httpStatusCode":400}`)
	case pathMetrics:
		g.metricsN.Add(1)
		var q struct {
			Type    string   `json:"resource_type"`
			IDs     []string `json:"ids"`
			Metrics []string `json:"metrics"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		if q.Type == "storage_pool" && strings.Contains(strings.Join(q.Metrics, ","), "rebuild_bandwidth") {
			g.activity.Add(1)
			if g.refuseAct {
				w.WriteHeader(400)
				out(`{"message":"unknown metric rebuild_bandwidth"}`)
				return
			}
		}
		val := map[string]any{
			// volume (strings and numbers both occur)
			"host_read_iops": "100", "host_write_iops": 50, "host_read_bandwidth": 800, "host_write_bandwidth": 400,
			"avg_host_read_latency": 500, "avg_host_write_latency": "2000", "logical_used": 3 << 30,
			// pool
			"physical_total": float64(5120 << 30), "physical_used": float64(1024 << 30), "physical_free": float64(4096 << 30), "raw_used": float64(2048 << 30),
			"rebuild_bandwidth": 0, "rebalance_bandwidth": 1024,
			// node
			"avg_device_read_latency": 300, "avg_device_write_latency": 4500,
		}
		type metric struct {
			Name   string `json:"name"`
			Values []any  `json:"values"`
		}
		type res struct {
			ID      string   `json:"id"`
			Metrics []metric `json:"metrics"`
		}
		var rs []res
		for _, id := range q.IDs {
			x := res{ID: id}
			for _, m := range q.Metrics {
				if v, ok := val[m]; ok {
					x.Metrics = append(x.Metrics, metric{m, []any{v}})
				}
			}
			rs = append(rs, x)
		}
		json.NewEncoder(w).Encode(map[string]any{"format": "ID_TIMESTAMP_METRIC", "resource_type": q.Type, "timestamps": []string{gen2TS}, "resources": rs})
	default:
		http.NotFound(w, r)
	}
}

func TestGen2Cycle(t *testing.T) {
	g := &gen2Gateway{t: t}
	srv := httptest.NewServer(g)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	now, _ := time.Parse(time.RFC3339, "2026-12-08T10:03:00Z")
	col := NewCollector(c, t.TempDir())
	r, err := col.Cycle(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	inv := r.Inventory
	if inv == nil || !inv.Gen2 || inv.System != "pf5" {
		t.Fatalf("inventory %+v", inv)
	}
	if g.legacy.Load() != 0 {
		t.Fatalf("5.x system asked querySelectedStatistics %d times", g.legacy.Load())
	}
	if len(inv.SDSs) != 2 || inv.SDSs[0].Name != "sn-01" || inv.SDSs[0].PDID != "pd1" {
		t.Fatalf("nodes %+v", inv.SDSs)
	}
	// Both pools share the device group: each disk counts once per pool.
	if len(inv.Devices) != 4 {
		t.Fatalf("devices %+v", inv.Devices)
	}
	if inv.Pools[0].Scheme != "TwoPlusTwo" || inv.Pools[0].Health == nil || inv.Pools[0].Health.DegradedBytes != 0 || inv.Pools[0].Health.RawBytes != 10240<<30 {
		t.Fatalf("pool 0 %+v %+v", inv.Pools[0], inv.Pools[0].Health)
	}
	if h := inv.Pools[1].Health; h == nil || h.DegradedBytes <= 0 {
		t.Fatalf("degraded pool health %+v", h)
	}
	if v := inv.Volumes[0]; v.AllocBytes == nil || *v.AllocBytes != 3<<30 || len(v.SDCs) != 2 {
		t.Fatalf("volume %+v", v)
	}
	if inv.SDCs[0].HostType != "NVMeHost" || inv.SDCs[0].NQN == "" {
		t.Fatalf("sdcs %+v", inv.SDCs)
	}
	want := map[string]float64{
		"sanset_powerflex_volume_read_iops/vol1":                 100,
		"sanset_powerflex_volume_write_iops/vol1":                50,
		"sanset_powerflex_volume_read_bytes_per_second/vol1":     800 * 1024,
		"sanset_powerflex_volume_read_latency_ms/vol1":           0.5,
		"sanset_powerflex_volume_write_latency_ms/vol1":          2,
		"sanset_powerflex_pool_capacity_bytes/SP-EC":             5120 << 30,
		"sanset_powerflex_pool_used_bytes/SP-EC":                 1024 << 30,
		"sanset_powerflex_pool_raw_used_bytes/SP-EC":             2048 << 30,
		"sanset_powerflex_pool_allocatable_bytes/SP-EC":          4096 << 30,
		"sanset_powerflex_pool_read_iops/SP-EC":                  100,
		"sanset_powerflex_pool_rebalance_bytes_per_second/SP-EC": 1024 * 1024,
		"sanset_powerflex_sds_disk_write_latency_ms/sn-01":       4.5,
		// From spHealthState: Protected is 0, Degraded counts its used data.
		"sanset_powerflex_pool_degraded_bytes/SP-EC":  0,
		"sanset_powerflex_pool_degraded_bytes/SP-EC2": 3 << 30,
	}
	ts, _ := time.Parse(time.RFC3339, gen2TS)
	got := map[string]float64{}
	for _, s := range r.Samples {
		k := s.Name + "/" + cmpOr(label(s, "volume"), label(s, "pool"))
		if strings.HasPrefix(s.Name, "sanset_powerflex_sds_") {
			k = s.Name + "/" + label(s, "sds")
		}
		got[k] = s.Value
		if !s.Time.Equal(ts) {
			t.Fatalf("%s at %v, want the source time %v", s.Name, s.Time, ts)
		}
	}
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			t.Errorf("%s = %v (present %v), want %v", k, g, ok, v)
		}
	}
	if r.Pull.Progress != 1 {
		t.Fatalf("progress %v", r.Pull.Progress)
	}
}

func label(s metrics.Sample, k string) string {
	for _, l := range s.Labels {
		if l.Name == k {
			return l.Value
		}
	}
	return ""
}

// Unknown pool activity names: asked once, then not again; capacity stays.
func TestGen2PoolActivityRefused(t *testing.T) {
	g := &gen2Gateway{t: t, refuseAct: true}
	srv := httptest.NewServer(g)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	col := NewCollector(c, "")
	now := time.Now()
	for i := 0; i < 3; i++ {
		r, err := col.Cycle(context.Background(), now.Add(time.Duration(i)*5*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		cap := false
		for _, s := range r.Samples {
			cap = cap || s.Name == "sanset_powerflex_pool_capacity_bytes"
		}
		if !cap {
			t.Fatalf("cycle %d: no pool capacity", i)
		}
	}
	if g.activity.Load() != 1 {
		t.Fatalf("pool activity asked %d times, want 1", g.activity.Load())
	}
}

func TestGen2Probe(t *testing.T) {
	g := &gen2Gateway{t: t}
	srv := httptest.NewServer(g)
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	r := c.Probe(context.Background(), time.Now())
	if r.Err != "" {
		t.Fatal(r.Err)
	}
	for k, want := range map[string]string{
		"generation":            "Gen2",
		"statistics query":      "5.x /dtapi",
		"5.x volume metrics":    "all",
		"5.x capacity unit":     "bytes",
		"5.x pool activity":     "answered",
		"5.x node disk latency": "answered",
		"5.x NVMe hosts":        "CHECK: 1",
		"api version":           "5.0",
	} {
		if !strings.Contains(r.Notes[k], want) {
			t.Errorf("note %q = %q, want %q", k, r.Notes[k], want)
		}
	}
}
