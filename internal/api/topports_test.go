package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestPortHistStep(t *testing.T) {
	for _, tc := range []struct {
		rng  time.Duration
		want time.Duration
	}{
		{time.Hour, 5 * time.Minute},
		{24 * time.Hour, 5 * time.Minute},
		{7 * 24 * time.Hour, 35 * time.Minute},
		{30 * 24 * time.Hour, 145 * time.Minute},
	} {
		got := portHistStep(tc.rng)
		if got != tc.want {
			t.Errorf("%v: step %v, want %v", tc.rng, got, tc.want)
		}
		if n := int(tc.rng / got); n > portHistPoints {
			t.Errorf("%v: %d points", tc.rng, n)
		}
	}
}

// A small fabric: a host port, an array port, an ISL port-channel and an
// idle port on mds-a1; one host port on mds-b1.
func topPortsServer(t *testing.T) *Server {
	t.Helper()
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	fab := []*mds.Inventory{
		{Switch: "mds-a1", Fabric: "A", Ports: []mds.Port{
			{Name: "fc1/1", State: "up", Mode: "F", Speed: "32G"},
			{Name: "fc1/9", State: "up", Mode: "F", Speed: "32G"},
			{Name: "fc1/48", State: "down", Speed: "32G"},
			{Name: "port-channel1", State: "up", Mode: "TE", Speed: "128G"},
		}, Logins: []mds.Login{
			{Port: "fc1/1", VSAN: 10, FCID: "0x010000", WWPN: "20:00:00:25:b5:aa:00:01"},
			{Port: "fc1/9", VSAN: 10, FCID: "0x010900", WWPN: "50:00:09:73:00:00:00:01"}}},
		{Switch: "mds-b1", Fabric: "B", Ports: []mds.Port{{Name: "fc1/1", State: "up", Mode: "F", Speed: "16G"}},
			Logins: []mds.Login{{Port: "fc1/1", VSAN: 20, FCID: "0x020000", WWPN: "20:00:00:25:b5:bb:00:01"}}},
	}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, ex, topology.Inputs{Fabric: fab, PowerMax: []*unisphere.Inventory{{Source: "u1",
		Arrays: []unisphere.ArrayInventory{{Array: "000197900123", Ports: []unisphere.Port{{ID: "FA-1D:4", WWPN: "50:00:09:73:00:00:00:01"}}}}}}}); err != nil {
		t.Fatal(err)
	}
	pt := func(sw, port, v string) map[string]string {
		return map[string]string{"instance": sw, "fabric": "A", "port": port, "value": v}
	}
	ticks := func(pct float64) string { // TxWait ticks over 24 h for pct % of the time
		return formatG(pct / 100 * 86400 / 2.5e-6)
	}
	vm := httptest.NewServer(fakeVM{
		"avg_over_time(sanset_mds_port_rx_bytes_per_second": {pt("mds-a1", "fc1/1", "1e8"), pt("mds-a1", "fc1/9", "3e9"), pt("mds-a1", "port-channel1", "5e9"), pt("mds-b1", "fc1/1", "1e9")},
		"max_over_time(sanset_mds_port_rx_bytes_per_second": {pt("mds-a1", "fc1/1", "2e8"), pt("mds-a1", "fc1/9", "3.5e9"), pt("mds-a1", "port-channel1", "9e9"), pt("mds-b1", "fc1/1", "1.9e9")},
		"avg_over_time(sanset_mds_port_tx_bytes_per_second": {pt("mds-a1", "fc1/1", "4e8"), pt("mds-a1", "fc1/9", "1e9")},
		"max_over_time(sanset_mds_port_tx_bytes_per_second": {pt("mds-a1", "fc1/1", "6e8")},
		"avg_over_time(sanset_mds_port_utilization_ratio":   {pt("mds-a1", "fc1/1", "0.1"), pt("mds-a1", "fc1/9", "0.75"), pt("mds-a1", "port-channel1", "0.31"), pt("mds-b1", "fc1/1", "0.5")},
		"max_over_time(sanset_mds_port_utilization_ratio":   {pt("mds-a1", "fc1/9", "0.88")},
		"sanset_mds_port_txwait_total":                      {pt("mds-a1", "fc1/1", ticks(12))},
		"sanset_mds_port_crc_errors_total":                  {pt("mds-b1", "fc1/1", "42")},
	})
	t.Cleanup(vm.Close)
	s := &Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}}
	if err := s.Snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Snaps.Close)
	return s
}

func formatG(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }

func TestTopPorts(t *testing.T) {
	h := topPortsServer(t).Handler()
	for _, tc := range []struct {
		name, url string
		code      int
		want      []string // switch/port in order
		total     int
	}{
		{"load: utilization first", "/api/fabric/top", 200, []string{"mds-a1/fc1/9", "mds-b1/fc1/1", "mds-a1/port-channel1", "mds-a1/fc1/1"}, 4},
		{"hosts", "/api/fabric/top?kind=host", 200, []string{"mds-b1/fc1/1", "mds-a1/fc1/1"}, 2},
		{"storage", "/api/fabric/top?kind=storage", 200, []string{"mds-a1/fc1/9"}, 1},
		{"isl", "/api/fabric/top?kind=isl", 200, []string{"mds-a1/port-channel1"}, 1},
		{"fabric B", "/api/fabric/top?fabric=B", 200, []string{"mds-b1/fc1/1"}, 1},
		{"errors: only ports with errors", "/api/fabric/top?by=errors", 200, []string{"mds-b1/fc1/1"}, 1},
		{"txwait", "/api/fabric/top?by=txwait&window=24h", 200, []string{"mds-a1/fc1/1"}, 1},
		{"limit", "/api/fabric/top?limit=2", 200, []string{"mds-a1/fc1/9", "mds-b1/fc1/1"}, 4},
		{"search", "/api/fabric/top?q=port-channel", 200, []string{"mds-a1/port-channel1"}, 1},
		{"bad by", "/api/fabric/top?by=speed", 400, nil, 0},
		{"bad kind", "/api/fabric/top?kind=fi", 400, nil, 0},
		{"bad window", "/api/fabric/top?window=7d", 400, nil, 0},
		{"unknown site", "/api/fabric/top?site=nowhere", 400, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out TopPortsResp
			if code := get(t, h, tc.url, &out); code != tc.code {
				t.Fatalf("code %d, want %d", code, tc.code)
			}
			if tc.code != 200 {
				return
			}
			var got []string
			for _, p := range out.Ports {
				got = append(got, p.Switch+"/"+p.Port)
			}
			if len(got) != len(tc.want) || out.Total != tc.total {
				t.Fatalf("ports %v (total %d), want %v (total %d)", got, out.Total, tc.want, tc.total)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("ports %v, want %v", got, tc.want)
					break
				}
			}
		})
	}
	var out TopPortsResp
	get(t, h, "/api/fabric/top", &out)
	if out.Kinds["all"] != 4 || out.Kinds["host"] != 2 || out.Kinds["storage"] != 1 || out.Kinds["isl"] != 1 {
		t.Errorf("kinds %v", out.Kinds)
	}
	by := map[string]TopPort{}
	for _, p := range out.Ports {
		by[p.Switch+"/"+p.Port] = p
	}
	if p := by["mds-a1/fc1/9"]; p.Kind != "storage" || p.Attached != "PowerMax 000197900123 FA-1D:4" || p.Speed != "32G" || p.UtilPeak != 0.88 || p.RxPeak != 3.5e9 {
		t.Errorf("array port %+v", p)
	}
	if p := by["mds-a1/fc1/1"]; p.Kind != "host" || p.Host == "" || p.Hosts != 1 || p.Attached == "" {
		t.Errorf("host port %+v", p)
	}
	if p := by["mds-a1/port-channel1"]; p.Attached != "ISL" || p.Speed != "128G" {
		t.Errorf("ISL %+v", p)
	}
	var tw TopPortsResp
	get(t, h, "/api/fabric/top?by=txwait", &tw)
	if !tw.TxWait || len(tw.Ports) != 1 || tw.Ports[0].TxWaitPct != 12 {
		t.Errorf("txwait %+v", tw)
	}
}

func TestPortHistory(t *testing.T) {
	h := topPortsServer(t).Handler()
	for _, tc := range []struct {
		url  string
		code int
	}{
		{"/api/fabric/port-history?switch=mds-a1&port=fc1/1", 200},
		{"/api/fabric/port-history?switch=mds-a1&port=port-channel1&range=7d", 200},
		{"/api/fabric/port-history?switch=mds-a1&port=fc1/1&range=30d", 200},
		{"/api/fabric/port-history?switch=mds-a1&port=fc9/9", 404},
		{"/api/fabric/port-history?switch=nope&port=fc1/1", 404},
		{"/api/fabric/port-history?switch=mds-a1&port=fc1/1&range=1y", 400},
		{"/api/fabric/port-history?switch=mds-a1", 400},
	} {
		var out PortHistory
		if code := get(t, h, tc.url, &out); code != tc.code {
			t.Errorf("%s: code %d, want %d", tc.url, code, tc.code)
			continue
		}
		if tc.code != 200 {
			continue
		}
		if out.Fabric != "A" || out.Speed == "" || out.Step < 300 || out.End <= out.Start || len(out.Rx) != 1 || out.Rx[0][1] != 1e8 {
			t.Errorf("%s: %+v", tc.url, out)
		}
	}
	var out PortHistory
	get(t, h, "/api/fabric/port-history?switch=mds-a1&port=fc1/1", &out)
	if out.Range != "24h" || out.Step != 300 || len(out.TxWait) != 1 || out.TxWait[0][1] != 100 {
		// the fake answers 24 h of ticks for a 5-minute step: capped at 100 %
		t.Errorf("history %+v", out)
	}
}
