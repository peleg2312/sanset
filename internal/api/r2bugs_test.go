package api

import (
	"context"
	"github.com/peleg2312/sanset/internal/metrics"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

func nearly(a, b float64) bool { return math.Abs(a-b) < 1e-6*math.Max(1, math.Abs(b)) }

// Bug: the LUN page's Total IOPS showed read IOPS only and the device's
// MB/s showed "190 B/s": both came from PromQL arithmetic ("a + b",
// "x * 1048576") a store that answers per metric does not apply. Totals and
// units are now done in Go, so every store gives the same numbers.
func TestLUNPageLoadTotalsInGo(t *testing.T) {
	vm := httptest.NewServer(fakeVM{
		"sanset_powerflex_volume_read_iops":              {{"system": "s1", "volume": "v1", "value": "600"}},
		"sanset_powerflex_volume_write_iops":             {{"system": "s1", "volume": "v1", "value": "400"}},
		"sanset_powerflex_volume_read_bytes_per_second":  {{"system": "s1", "volume": "v1", "value": "6000000"}},
		"sanset_powerflex_volume_write_bytes_per_second": {{"system": "s1", "volume": "v1", "value": "4000000"}},
		"sanset_powermax_storage_group_host_ios":         {{"array": "a1", "id": "SG1", "value": "24000"}},
		"sanset_powermax_storage_group_host_mbs":         {{"array": "a1", "id": "SG1", "value": "190"}},
	})
	defer vm.Close()
	s := &Server{Metrics: &VMClient{URL: vm.URL}}
	ctx := context.Background()

	pf, err := s.loadLUNPageLoad(ctx, &topology.LUNDetail{LUNRow: topology.LUNRow{NAA: "eui.1"}, PowerFlex: &topology.PFVolume{System: "s1", Name: "v1"}}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if pf.IOPS == nil || pf.IOPS.Now == nil || !nearly(*pf.IOPS.Now, 1000) {
		t.Fatalf("PowerFlex total IOPS = %v, want read 600 + write 400", pf.IOPS)
	}
	if pf.Bps == nil || pf.Bps.Now == nil || !nearly(*pf.Bps.Now, 10e6) {
		t.Fatalf("PowerFlex total bytes/s = %v, want 10e6", pf.Bps)
	}
	if len(pf.Series["iops"]) == 0 || len(pf.Series["bps"]) == 0 {
		t.Fatalf("no total series: %v", pf.Series)
	}

	pm, err := s.loadLUNPageLoad(ctx, &topology.LUNDetail{LUNRow: topology.LUNRow{NAA: "naa.6"}, PowerMax: &topology.PMVolume{Array: "a1", StorageGroups: []string{"SG1"}}}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if pm.Bps == nil || pm.Bps.Now == nil || !nearly(*pm.Bps.Now, 190*(1<<20)) {
		t.Fatalf("PowerMax MB/s = %v, want 190 MB/s in bytes/s", pm.Bps)
	}
}

// Bug: a PowerFlex pool showed 900k IOPS on an array of 51k: the pool,
// system and array pages each read other numbers. All now add the same
// per-volume read + write, in Go.
func TestPFTotalsAgree(t *testing.T) {
	v := func(pool, vol, val string) map[string]string {
		return map[string]string{"system": "pf1", "pool": pool, "volume": vol, "value": val}
	}
	vm := httptest.NewServer(fakeVM{
		"sanset_powerflex_volume_read_iops":  {v("P1", "a", "300"), v("P1", "b", "100"), v("P2", "c", "50")},
		"sanset_powerflex_volume_write_iops": {v("P1", "a", "200"), v("P2", "c", "25"), v("P2", "d", "5")}, // d: writes only
	})
	defer vm.Close()
	s := &Server{Metrics: &VMClient{URL: vm.URL}}
	sys, pool, vol := pfIOPSRollup(s.pfVolIOPS(context.Background(), ""))
	if !nearly(sys["pf1"], 680) {
		t.Errorf("system %v, want 680", sys["pf1"])
	}
	if !nearly(pool["pf1\x00P1"], 600) || !nearly(pool["pf1\x00P2"], 80) {
		t.Errorf("pools %v", pool)
	}
	if !nearly(vol["pf1\x00a"], 500) || !nearly(vol["pf1\x00d"], 5) {
		t.Errorf("volumes %v", vol)
	}
	sum := 0.0
	for _, x := range pool {
		sum += x
	}
	if !nearly(sum, sys["pf1"]) {
		t.Errorf("pools add to %v, system says %v", sum, sys["pf1"])
	}
}

// Bug: "B2B credits hit zero" showed a count on every port. The count alone
// is no fault on a busy link: it shows only with TxWait starvation.
func TestB2BZeroOnlyWhenStarved(t *testing.T) {
	n := 18.0
	if c := b2bZeroCheck(&n, "ok"); c.Now != nil || c.State != "ok" {
		t.Errorf("healthy port shows %v (%s)", c.Now, c.State)
	}
	if c := b2bZeroCheck(&n, "bad"); c.Now == nil || *c.Now != 18 || c.State != "bad" {
		t.Errorf("starved port: %+v", c)
	}
	if c := b2bZeroCheck(nil, "bad"); c.State != "nodata" {
		t.Errorf("no counter: %+v", c)
	}
}

// Bug: the port page said "No traffic samples" on a busy port: the window
// ended at now truncated to the step, a whole step early.
func TestPortHistEndRoundsUp(t *testing.T) {
	at := time.Date(2026, 12, 11, 9, 14, 46, 0, time.UTC)
	if e := portHistEnd(at, 5*time.Minute); !e.Equal(time.Date(2026, 12, 11, 9, 15, 0, 0, time.UTC)) {
		t.Errorf("end %v", e)
	}
	exact := time.Date(2026, 12, 11, 9, 15, 0, 0, time.UTC)
	if e := portHistEnd(exact, 5*time.Minute); !e.Equal(exact) {
		t.Errorf("exact end moved: %v", e)
	}
}

// Bug: a VM whose disks are all PowerFlex (SDC over IP) showed its host's FC
// HBAs as a step of its path, and its latency split named "HBA, FI, fabric".
func TestIPOnlyVMNoHBAs(t *testing.T) {
	ip := []topology.PathRow{{NAA: "eui.1", Platform: "powerflex"}}
	f := func(v float64) *float64 { return &v }
	hbas := []ESXHBA{{HBA: "vmhba1", WWPN: "w1", WriteMs: f(9), WriteIOPS: f(500)}, {HBA: "vmhba2", WWPN: "w2", WriteMs: f(1), WriteIOPS: f(500)}}
	if h := hbaHopOf("esx1", hbas, ip); h != nil {
		t.Errorf("IP-only VM got an HBA step: %+v", h)
	}
	if !ipOnlyPaths(ip) || ipOnlyPaths(nil) || ipOnlyPaths(append(ip, topology.PathRow{WWPN: "w1"})) {
		t.Error("ipOnlyPaths")
	}
	sp := splitLayers(layerIn{VM: 4, Array: f(1), IP: true})
	p := sp.layer(layerPath)
	if p.Name != ipPathTitle || strings.Contains(p.Source, "SAN Analytics") {
		t.Errorf("IP path layer: %+v", p)
	}
	if u := sp.layer(layerUnexplained); strings.Contains(u.Source, "HBA") {
		t.Errorf("unexplained names the HBA on an IP-only VM: %s", u.Source)
	}
	if fc := splitLayers(layerIn{VM: 4, Array: f(1)}); fc.layer(layerPath).Name != layerTitle[layerPath] {
		t.Error("FC VM lost its path name")
	}
}

// Bug: both nodes of an HA pair read "node owning the LUN".
func TestNANodeSubNamesItsLUNs(t *testing.T) {
	na := []naLun{{cluster: "c", lun: "l1", node: "n1"}, {cluster: "c", lun: "l2", node: "n2"}, {cluster: "c", lun: "l3", node: "n2"}}
	if s := naNodeSub(na, "c", "n1"); s != "owns LUN l1, cluster c" {
		t.Errorf("n1: %q", s)
	}
	if s := naNodeSub(na, "c", "n2"); s != "owns LUNs l2 and l3, cluster c" {
		t.Errorf("n2: %q", s)
	}
}

// Bug: "Node CPU headroom used" was ranked as lower-is-worse.
func TestHeadroomUsedNotLowerIsWorse(t *testing.T) {
	for _, l := range lowerIsWorse {
		if strings.HasPrefix("Node CPU headroom used", l) {
			t.Errorf("%q makes headroom used lower-is-worse", l)
		}
	}
}

// Bug: aggregate "headroom used" read the raw current utilization, not % of
// the optimal point the column says.
func TestNAHeadUsedIsOfOptimal(t *testing.T) {
	vm := httptest.NewServer(fakeVM{
		"headroom_aggr_current_utilization":       {{"aggr": "a1", "value": "60"}},
		"headroom_aggr_optimal_point_utilization": {{"aggr": "a1", "value": "80"}},
	})
	defer vm.Close()
	s := &Server{Metrics: &VMClient{URL: vm.URL}}
	if h := s.naHeadUsed(context.Background(), "aggr", "", "aggr")["a1"]; !nearly(h, 75) {
		t.Errorf("headroom used %v, want 60/80 = 75%%", h)
	}
}

// Bug: PowerMax reads: the time not explained by drive misses was named
// "reads from cache", so a slow front end read as an 8.6 ms cache hit.
func TestPmaxReadPartsNotSlowCache(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	d := &Diagnosis{VM: DiagVM{SlowRead: true}, Hops: []DiagHop{{Key: "group", Items: []DiagItem{{Name: "SG", Checks: []Check{
		{Label: "Write response", Now: f(1)}, {Label: "Read cache hits", Now: f(96)}, {Label: "Read miss response time", Now: f(1)}, {Label: "Read response", Now: f(9)},
	}}}}}}
	parts := pmaxDeepParts(d, 9)
	if len(parts) != 2 || !strings.Contains(parts[0].Part, "miss") {
		t.Fatalf("parts %+v", parts)
	}
	for _, p := range parts {
		if strings.Contains(p.Part, "from cache") {
			t.Errorf("slow reads named a cache part: %+v", p)
		}
	}
}

// Bug: the host page said "slow drain" where the port page said "Busy link".
// One rule (txWaitCause at the busy threshold) for both.
func TestBusyLinkOneRule(t *testing.T) {
	w := lim().PortWarn
	hi, lo := w+1, w-10
	if !busyLink(Check{Now: &hi}) || txWaitCause(hi/100, w/100) != "over-utilization" {
		t.Fatal("a link over the busy threshold is a busy link")
	}
	if busyLink(Check{Now: &lo}) || busyLink(Check{}) {
		t.Fatal("a link under the threshold (or not read) is not a busy link")
	}
}

// Bug: the multipathing step showed empty cells yet "all within limits"
// with a green tick. What the export lacks reads "not read".
func TestMPNotReadIsNoPass(t *testing.T) {
	it := mpItem(topology.MPRow{NAA: "naa.1", Platform: "NetApp", PSP: "VMW_PSP_RR", RRIOPS: 1, Paths: -1, Active: -1, QueueDepth: -1})
	if it.Checks[1].Note != "not read" || it.Checks[2].Note != "not read" {
		t.Fatalf("missing cells: %+v", it.Checks)
	}
	if got := mpNotRead([]DiagItem{it}); !strings.Contains(got, "not read") || strings.Contains(got, "all within") {
		t.Fatalf("summary %q", got)
	}
	full := mpItem(topology.MPRow{NAA: "naa.2", Platform: "NetApp", PSP: "VMW_PSP_RR", RRIOPS: 1, Paths: 4, Active: 4, SATP: "VMW_SATP_ALUA", QueueDepth: 64})
	if mpNotRead([]DiagItem{full}) != "" {
		t.Fatal("a fully read LUN has nothing not read")
	}
}

// Bug: a PowerMax FE port's way up read "PowerMax PowerMax 0001..." and sat
// under the pool SRP_1. A port, director or masking object sits on the array.
func TestPmaxUpIsTheArray(t *testing.T) {
	up := (&Server{}).pmaxUp(context.Background(), "000197900782")
	if len(up) != 1 || up[0].Kind != "PowerMax" || up[0].Name != "000197900782" {
		t.Fatalf("up %+v", up)
	}
}

// Bug: "normal 141%" beside 44% now: the normal summed the series of a
// max(...) query while the line took their max. One fold for both.
func TestObjNormalFoldsLikeTheLine(t *testing.T) {
	ser := []metrics.Series{{Points: [][2]float64{{1, 40}, {2, 44}}}, {Points: [][2]float64{{1, 30}, {2, 20}}}}
	got := objMerge(metricSpec{Q: "max(x)"})(ser, 1)
	if got[1][1] != 44 {
		t.Fatalf("max query folds to %v, want the max", got)
	}
	if sum := objMerge(metricSpec{Q: "sum(x)"})(ser, 1); sum[1][1] != 64 {
		t.Fatalf("sum query folds to %v", sum)
	}
}

// Bug: a node's CPU headroom card disagreed with the same node's headroom
// elsewhere: the ratio was PromQL arithmetic that not every store applies.
// It is divided in Go, point by point.
func TestLinePctOf(t *testing.T) {
	got := linePctOf([][2]float64{{1, 40}, {2, 30}, {3, 5}}, [][2]float64{{1, 80}, {2, 0}})
	if len(got) != 1 || got[0][1] != 50 {
		t.Fatalf("got %v, want [[1 50]]", got)
	}
}

// Bug: "UCS FI-A: uplinks 117% busy". A share of line rate is at most 100%.
func TestLineShareCapped(t *testing.T) {
	if v := lineShare(5e9, 32); v != 1 {
		t.Fatalf("over line rate reads %v, want 1", v)
	}
	if v := lineShare(0, 0); v != 0 {
		t.Fatalf("no speed reads %v", v)
	}
}
