package sim

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/ontaprest"
)

// directCycle reads cluster idx of e through its ONTAP REST fake twice, two
// minutes apart inside one 5-minute bucket, and returns the second cycle.
func directCycle(t *testing.T, e *Estate, idx int, t0 time.Time) (ontaprest.Result, *ontaprest.Client) {
	t.Helper()
	_, r, c := directCycles(t, e, idx, t0)
	return r, c
}

// directCycles is directCycle that also returns the first cycle.
func directCycles(t *testing.T, e *Estate, idx int, t0 time.Time) (ontaprest.Result, ontaprest.Result, *ontaprest.Client) {
	t.Helper()
	clock := t0
	old := ontapRestNow
	ontapRestNow = func() time.Time { return clock }
	t.Cleanup(func() { ontapRestNow = old })
	srv := httptest.NewTLSServer(e.ONTAPRest(idx))
	t.Cleanup(srv.Close)
	pw := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(pw, []byte("sim\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse([]byte(fmt.Sprintf("sources:\n  - {name: ontap-%02d, type: ontap-rest, url: %q, username: sim, password_file: %s, budget: {max_calls_per_second: 1000, max_sessions: 4}}\n", idx+1, srv.URL, pw)))
	if err != nil {
		t.Fatal(err)
	}
	c, err := ontaprest.New(cfg.Sources[0], srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	c.SetClock(func() time.Time { return clock })
	col := ontaprest.NewCollector(c)
	ctx := context.Background()
	r0, err := col.Cycle(ctx, clock)
	if err != nil {
		t.Fatalf("first cycle: %v", err)
	}
	clock = t0.Add(2 * time.Minute)
	r, err := col.Cycle(ctx, clock)
	if err != nil {
		t.Fatalf("second cycle: %v", err)
	}
	return r0, r, c
}

// TestONTAPRestClaimsPerfOnlyWithRates: the first cycle only sets the
// counter base, so its marker must not claim perf (that would hide Harvest's
// numbers for a cycle after every start or failover); the second, with
// rates, claims it.
func TestONTAPRestClaimsPerfOnlyWithRates(t *testing.T) {
	r0, r1, _ := directCycles(t, New(Small, 1), 0, time.Date(2026, 12, 10, 10, 5, 30, 0, time.UTC))
	kinds := func(r ontaprest.Result) string {
		for _, s := range r.State {
			if s.Name != "sanset_ontap_direct_info" {
				continue
			}
			for _, l := range s.Labels {
				if l.Name == "kinds" {
					return l.Value
				}
			}
		}
		return "<no marker>"
	}
	if k := kinds(r0); strings.Contains(k, "perf") || !strings.Contains(k, "inventory") {
		t.Errorf("first cycle (no rates, %d samples) claims %q", len(r0.Samples), k)
	}
	if k := kinds(r1); !strings.Contains(k, "perf") || len(r1.Samples) == 0 {
		t.Errorf("second cycle (%d samples) claims %q, want perf", len(r1.Samples), k)
	}
}

// looseLIF: compare fcp_lif_* by SVM and LIF only. The Harvest fake's
// RestPerf LIFs sit on other nodes and ports than its fc_lif_labels; a 9.8
// read takes them from the inventory (as real Harvest would, consistently).
var looseLIF bool

func seriesKey(name string, l map[string]string) string {
	ks := make([]string, 0, len(l))
	for k, v := range l {
		switch {
		case k == "datacenter", k == "sanset_source", k == "instance":
			continue
		case name == "volume_labels" && k == "state": // real Harvest has it; the fake does not
			continue
		// Labels the direct read adds that stock Harvest has not (docs/netapp-health.md), and disk labels it does not read.
		case name == "aggr_labels" && (k == "state" || k == "type" || k == "raid_type" || k == "raid_status"),
			name == "volume_labels" && k == "space_guarantee", name == "lun_labels" && k == "space_reserve",
			name == "disk_labels" && (k == "state" || k == "aggr" || k == "model" || k == "failed"), name == "node_labels" && k == "healthy":
			continue
		case looseLIF && strings.HasPrefix(name, "fcp_lif_") && (k == "node" || k == "port"):
			continue
		}
		ks = append(ks, k+"="+v)
	}
	sort.Strings(ks)
	return name + "{" + strings.Join(ks, ",") + "}"
}

// harvestWant is what the fake Harvest exporter of cluster idx serves at at:
// its inventory series and its RestPerf numbers of that 5-minute bucket.
func harvestWant(e *Estate, idx int, at time.Time) map[string]float64 {
	perf := map[string]bool{}
	want := map[string]float64{}
	vols := e.ONTAPVolumes(idx)
	var lunLines []promLine
	e.harvestPerf(vols, at.Unix(), func(name string, l map[string]string, v float64) {
		perf[name] = true
		want[seriesKey(name, l)] = v
		if strings.HasPrefix(name, "lun_") {
			lunLines = append(lunLines, promLine{name: name, l: l, v: v})
		}
	})
	// Volume perf folded from those LUNs (harvest_volperf.go), at the same bucket.
	// The fixed QoS policies are Harvest's qos_policy_fixed template, which the
	// direct read does not cover: left out of the comparison.
	harvestVolPerf(vols, lunLines, func(name string, l map[string]string, v float64) {
		perf[name] = true
		if !strings.HasPrefix(name, "qos_policy_") && name != "qos_workload_labels" {
			want[seriesKey(name, l)] = v
		}
	})
	// Inside the node (faults_ontap_deep.go): the exporter writes it with the
	// perf part, at its own clock; here at the bucket compared.
	e.ontapDeepPerf(idx, vols, at.Unix(), func(name string, l map[string]string, v float64) {
		if name != "snapmirror_labels" { // labels: the base part has the others
			perf[name] = true
		}
		want[seriesKey(name, l)] = v
	})
	rec := httptest.NewRecorder()
	e.harvestBase(idx).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, p := range parseProm(rec.Body.Bytes()) {
		if perf[p.name] || p.name == "ems_events" || p.name == "snapmirror_last_transfer_end_timestamp" {
			continue
		}
		want[seriesKey(p.name, p.l)] = p.v
	}
	return want
}

func gotSeries(ss ...[]metrics.Sample) map[string]float64 {
	got := map[string]float64{}
	for _, s := range ss {
		for _, x := range s {
			l := map[string]string{}
			for _, kv := range x.Labels {
				l[kv.Name] = kv.Value
			}
			got[seriesKey(x.Name, l)] = x.Value
		}
	}
	return got
}

// TestONTAPRestMatchesHarvest: for the same estate, the direct ontap-rest
// collector writes the series the Harvest fake serves (names, labels and
// values within rounding), on the counter tables and on 9.8's statistics.
func TestONTAPRestMatchesHarvest(t *testing.T) {
	for _, ver := range []string{"", "9.8"} {
		t.Run("version="+cmpOrS(ver, "9.14"), func(t *testing.T) { matchHarvest(t, New(Small, 1), ver) })
	}
}

// TestONTAPRestDeepFaults: with the ontap-deep faults planted, the direct
// read shows them as the Harvest fake does (CPU kahuna, back-to-back CPs, a
// slow disk, FC link errors, a noisy neighbour, a SnapMirror transfer).
func TestONTAPRestDeepFaults(t *testing.T) {
	e := New(Small, 1)
	if err := e.SetFaults(strings.Join([]string{FaultONTAPDeepKahuna, FaultONTAPDeepB2B, FaultONTAPDeepSlowDisk, FaultONTAPDeepFcpErrors,
		FaultONTAPDeepNeighbour, FaultONTAPDeepSnapMirror, FaultONTAPHeadNode, FaultONTAPHeadAggr, FaultONTAPCPNVLogFull}, ",")); err != nil {
		t.Fatal(err)
	}
	matchHarvest(t, e, "")
}

func matchHarvest(t *testing.T, e *Estate, ver string) {
	t.Helper()
	e.ONTAPRestVersion = ver
	looseLIF = ver != ""
	defer func() { looseLIF = false }()
	t0 := time.Date(2026, 12, 10, 10, 5, 30, 0, time.UTC)
	r, _ := directCycle(t, e, 0, t0)
	if r.Pull.Warn != "" {
		t.Logf("warn: %s", r.Pull.Warn)
	}
	got := gotSeries(r.Samples, r.State)
	want := harvestWant(e, 0, t0.Add(2*time.Minute))
	var missing, diff []string
	names := map[string]int{}
	for k, v := range want {
		name := k[:strings.IndexByte(k, '{')]
		if ver != "" && oldSkip(name) {
			continue
		}
		g, ok := got[k]
		if !ok {
			missing = append(missing, k)
			names[name]++
			continue
		}
		if math.Abs(g-v) > 0.02+0.003*math.Abs(v) {
			diff = append(diff, fmt.Sprintf("%s: direct %g, Harvest %g", k, g, v))
			names[name]++
		}
	}
	sort.Strings(missing)
	sort.Strings(diff)
	if len(missing)+len(diff) > 0 {
		t.Errorf("%d of %d Harvest series missing, %d differ; by name %v", len(missing), len(want), len(diff), names)
		for i, m := range missing {
			if i < 15 {
				t.Logf("missing %s", m)
			}
		}
		for i, d := range diff {
			if i < 15 {
				t.Logf("diff %s", d)
			}
		}
		for _, k := range sortedKeys(got) {
			if strings.HasPrefix(k, os.Getenv("SHOW")) && os.Getenv("SHOW") != "" {
				t.Log(k)
			}
		}
	}
}

// oldSkip: what a 9.8 cluster cannot give over REST (no counter manager):
// the delay centers, headroom and the per-LUN counters without a statistics
// block.
func oldSkip(name string) bool {
	for _, p := range []string{"qos_detail_", "headroom_", "lun_remote_ops", "lun_queue_full", "lun_write_partial_blocks", "fcp_threshold_full", "fcp_lif_avg_latency", "lun_map_labels",
		// Inside the node: cpu_busy, domain_busy, the WAFL and disk:constituent
		// counters and the FC port error counts are counter-manager only (9.8's
		// nodes give processor_utilization, KeyPerf's node_avg_processor_busy,
		// which is read; fc/ports only throughput).
		"node_cpu_", "wafl_", "aggr_disk_", "fcp_invalid_", "fcp_link_failure", "fcp_loss_of_",
		// The volume's read/write split: 9.8's volume statistics block is not read by the direct collector.
		"volume_read_", "volume_write_"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func cmpOrS(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// TestONTAPRestEMS: the raised events the Harvest fake shows come out of the
// direct read as ems_events 1 with the same labels.
func TestONTAPRestEMS(t *testing.T) {
	e := New(Small, 1)
	t0 := time.Date(2026, 12, 10, 10, 25, 30, 0, time.UTC)
	r, _ := directCycle(t, e, 0, t0)
	if r.Pull.Warn != "" {
		t.Logf("warn: %s", r.Pull.Warn)
	}
	got := gotSeries(r.State)
	n := 0
	harvestEMS(0, t0.Add(2*time.Minute).Unix(), func(name string, l map[string]string, v float64) {
		k := seriesKey(name, l)
		g, ok := got[k]
		if strings.HasPrefix(l["message"], "callhome.battery") { // not a storage event: neither path keeps it
			if ok {
				t.Errorf("%s read directly", k)
			}
			return
		}
		if !ok && v < 0.5 {
			return // cleared: the direct read wrote its 0 once, when the bookend came
		}
		if !ok {
			var have []string
			for x := range got {
				if strings.HasPrefix(x, "ems_events{") && strings.Contains(x, l["message"]) {
					have = append(have, x)
				}
			}
			t.Errorf("missing %s (direct has %v)", k, have)
			return
		}
		n++
		if (v >= 0.5) != (g >= 0.5) {
			t.Errorf("%s: direct %g, Harvest %g", k, g, v)
		}
	})
	if n == 0 {
		t.Fatal("no events compared")
	}
}

// TestONTAPRestSkipsWhatHarvestHas: Harvest is the main NetApp source. A
// cluster whose numbers and events Harvest already has is not asked for them
// directly (only the inventory, which fills what Harvest lacks), and the
// marker claims neither.
func TestONTAPRestSkipsWhatHarvestHas(t *testing.T) {
	e := New(Small, 1)
	t0 := time.Date(2026, 12, 10, 10, 5, 30, 0, time.UTC)
	_, full, _ := directCycles(t, e, 0, t0)
	cluster := ""
	for _, s := range full.State {
		if s.Name == "sanset_ontap_direct_info" {
			for _, l := range s.Labels {
				if l.Name == "cluster" {
					cluster = l.Value
				}
			}
		}
	}
	if cluster == "" || len(full.Samples) == 0 {
		t.Fatalf("baseline: cluster %q, %d samples", cluster, len(full.Samples))
	}
	metrics.SetNetAppHarvestHas(map[string]map[string]bool{strings.ToUpper(cluster): {"perf": true, "events": true}})
	t.Cleanup(func() { metrics.SetNetAppHarvestHas(nil) })
	_, r, _ := directCycles(t, e, 0, t0)
	if len(r.Samples) != 0 {
		t.Errorf("%d perf samples read although Harvest has them", len(r.Samples))
	}
	for _, s := range r.State {
		if s.Name == "sanset_ontap_direct_info" {
			for _, l := range s.Labels {
				if l.Name == "kinds" && (strings.Contains(l.Value, "perf") || strings.Contains(l.Value, "events")) {
					t.Errorf("marker kinds %q claim what Harvest has", l.Value)
				}
			}
		}
		if strings.HasPrefix(s.Name, "ems_") {
			t.Errorf("EMS read although Harvest has events: %s", s.Name)
		}
	}
	if r.Pull.Objects == 0 {
		t.Errorf("0 objects: the Sources page would call the source late")
	}
	if r.Pull.Calls >= full.Pull.Calls {
		t.Errorf("calls %d, want fewer than a full read's %d", r.Pull.Calls, full.Pull.Calls)
	}
}
