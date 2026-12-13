package api

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/topology"
)

// harvestEval is a tiny PromQL stand-in over fixed series: it applies the
// first selector's matchers, then each "max|sum [by (...)] (" from the
// innermost out, then "/ 1000". Enough to tell a query that folds a LUN's
// label variants or two pollers' copies from one that does not.
type harvestEval struct{ series map[string][]Series } // metric -> raw series

var (
	reAgg     = regexp.MustCompile(`\b(max|sum)(?: by \(([^)]*)\))? ?\(`)
	reMatcher = regexp.MustCompile(`(\w+)(=~|=)("(?:[^"\\]|\\.)*")`)
)

func (f harvestEval) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]Series, error) {
	var metric string
	for m := range f.series {
		if strings.Contains(q, m+"{") || strings.Contains(q, m+"[") {
			metric = m
		}
	}
	if metric == "" {
		return nil, nil
	}
	var in []Series
	sel := ""
	if i := strings.Index(q, metric+"{"); i >= 0 {
		sel = q[i+len(metric)+1:]
		sel = sel[:strings.Index(sel, "}")]
	}
	for _, s := range f.series[metric] {
		ok := true
		for _, m := range reMatcher.FindAllStringSubmatch(sel, -1) {
			v, _ := strconv.Unquote(m[3])
			if m[2] == "=" {
				ok = ok && s.Labels[m[1]] == v
			} else {
				ok = ok && regexp.MustCompile("^(?:"+v+")$").MatchString(s.Labels[m[1]])
			}
		}
		if ok {
			in = append(in, s)
		}
	}
	aggs := reAgg.FindAllStringSubmatch(q[:strings.Index(q, metric)], -1)
	for i := len(aggs) - 1; i >= 0; i-- {
		var by []string
		for _, b := range strings.Split(aggs[i][2], ",") {
			if b = strings.TrimSpace(b); b != "" {
				by = append(by, b)
			}
		}
		groups := map[string]*Series{}
		var order []string
		for _, s := range in {
			l := map[string]string{}
			var k []string
			for _, b := range by {
				if v := s.Labels[b]; v != "" {
					l[b] = v
				}
				k = append(k, s.Labels[b])
			}
			key := strings.Join(k, "\x00")
			g := groups[key]
			if g == nil {
				g = &Series{Labels: l, Points: [][2]float64{{0, s.Points[0][1]}}}
				groups[key] = g
				order = append(order, key)
				continue
			}
			if aggs[i][1] == "sum" {
				g.Points[0][1] += s.Points[0][1]
			} else if s.Points[0][1] > g.Points[0][1] {
				g.Points[0][1] = s.Points[0][1]
			}
		}
		sort.Strings(order)
		in = in[:0:0]
		for _, k := range order {
			in = append(in, *groups[k])
		}
	}
	if strings.Contains(q, "/ 1000") {
		for i := range in {
			in[i].Points = [][2]float64{{0, in[i].Points[0][1] / 1000}}
		}
	}
	return in, nil
}

func ser(v float64, kv ...string) Series {
	l := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		l[kv[i]] = kv[i+1]
	}
	return Series{Labels: l, Points: [][2]float64{{0, v}}}
}

// A site whose perf template names LUNs differently from lun_labels (full
// path in lun, vserver for svm: sansim -fault ontap-perf-lun-path): the
// LUN list's per-LUN numbers were empty for every NetApp LUN.
func TestLUNStatsNetAppPerfLabelVariants(t *testing.T) {
	perf := func(v float64, lun string) Series {
		return ser(v, "cluster", "ntap-01", "vserver", "svm1", "volume", "vol1", "lun", lun, "datacenter", "dc1")
	}
	for _, tc := range []struct {
		name string
		lun  string
	}{
		{"full path", "/vol/vol1/lun_a"},
		{"full path with qtree", "/vol/vol1/q1/lun_a"},
		{"short name", "lun_a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := harvestEval{series: map[string][]Series{
				"lun_avg_write_latency": {perf(2000, tc.lun), perf(9000, "/vol/vol1/lun_b")},
				"lun_avg_read_latency":  {perf(1000, tc.lun)},
				"lun_total_ops":         {perf(150, tc.lun), perf(999, "/vol/vol1/lun_b")},
			}}
			s := &Server{Metrics: &VMClient{Direct: f}}
			k := topology.LUNStatKey{NAA: "naa.x", Platform: "netapp", Cluster: "ntap-01", SVM: "svm1", Volume: "vol1", LUN: "lun_a"}
			got, err := s.loadFamilyStats(context.Background(), lunFamilies[0], []topology.LUNStatKey{k})
			if err != nil {
				t.Fatal(err)
			}
			st, ok := got[lunFamilies[0].statKey(k)]
			if !ok || st.IOPS == nil || *st.IOPS != 150 || st.Write == nil || *st.Write != 2 || st.Read == nil || *st.Read != 1 {
				t.Fatalf("stats %+v (keys %v)", st, got)
			}
		})
	}
}

// Two Harvest pollers for one cluster export each LUN twice (another
// datacenter or instance label): a sum over a volume's LUNs counted it
// twice (sansim -fault ontap-two-pollers).
func TestNetAppSumsCountEachLUNOnce(t *testing.T) {
	var all []Series
	for _, dc := range []string{"dc1", "dc2"} {
		for _, l := range []string{"lun_a", "lun_b"} {
			all = append(all, ser(100, "cluster", "ntap-01", "svm", "svm1", "volume", "vol1", "lun", l, "datacenter", dc))
		}
	}
	s := &Server{Metrics: &VMClient{Direct: harvestEval{series: map[string][]Series{"lun_total_ops": all}}}}
	got, err := s.instant(context.Background(), "sum by (cluster, svm, volume) ("+naLUNOnce("avg_over_time", "lun_total_ops", "", "15m")+")",
		func(l map[string]string) string { return naKeyStr(l["cluster"], l["svm"], l["volume"]) })
	if err != nil {
		t.Fatal(err)
	}
	if v := got["ntap-01/svm1/vol1"]; v != 200 {
		t.Fatalf("volume IOPS %v, want 200 (two LUNs of 100)", v)
	}
	// Every NetApp sum over lun_total_ops in the package takes each LUN once.
	files, _ := filepath.Glob("*.go")
	bad := regexp.MustCompile(`sum(?: by \([^)]*\))? ?\((?:"\+)?\s*(?:avg\(|avg_over_time\(|quantile_over_time\(0\.5, |lun_total_ops)`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "lun_total_ops") && strings.Contains(line, "sum") && bad.MatchString(line) && !strings.Contains(line, "naLUNBy") && !strings.Contains(line, "naLUNOnce") {
				t.Errorf("%s:%d sums lun_total_ops without taking each LUN once: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// What-if: two volumes named vol1 in two SVMs of one cluster each keep
// their own IOPS (the sum by cluster and volume added them together).
func TestNetAppVolumeKeyBySVM(t *testing.T) {
	q := `max by (cluster, svm, vserver, volume) (volume_total_ops{cluster=~"ntap-01",volume=~"vol1"})`
	f := harvestEval{series: map[string][]Series{"volume_total_ops": {
		ser(100, "cluster", "ntap-01", "svm", "svm_a", "volume", "vol1", "datacenter", "dc1"),
		ser(100, "cluster", "ntap-01", "svm", "svm_a", "volume", "vol1", "datacenter", "dc2"),
		ser(7, "cluster", "ntap-01", "vserver", "svm_b", "volume", "vol1"),
	}}}
	s := &Server{Metrics: &VMClient{Direct: f}}
	got, err := s.instant(context.Background(), q, func(l map[string]string) string { return naVolKey(withSVMLabel(l)) })
	if err != nil {
		t.Fatal(err)
	}
	if got[naVolKey(map[string]string{"cluster": "ntap-01", "svm": "svm_a", "volume": "vol1"})] != 100 ||
		got[naVolKey(map[string]string{"cluster": "ntap-01", "svm": "svm_b", "volume": "vol1"})] != 7 {
		t.Fatalf("%v", got)
	}
}

// naLUNRE matches the short name and a full path ending in it, nothing else.
func TestNaLUNRE(t *testing.T) {
	re, err := strconv.Unquote(naLUNRE([]string{"lun.a", "lun_b"}))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("^(?:" + re + ")$")
	for v, want := range map[string]bool{"lun.a": true, "lun_b": true, "/vol/v1/lun.a": true, "/vol/v1/q1/lun_b": true,
		"lunxa": false, "/vol/v1/lun_bb": false, "xlun_b": false, "": false} {
		if m.MatchString(v) != want {
			t.Errorf("%q: %v", v, !want)
		}
	}
}

// maxByKey keeps the highest value when label variants fold into one key:
// a busy LUN is never reported idle because its twin read 0.
func TestMaxByKey(t *testing.T) {
	got := maxByKey([]Series{ser(90, "lun", "/vol/v/l"), ser(0, "lun", "l", "volume", "v")}, naLUNKey)
	if len(got) != 1 || got[naKeyStr("", "", "v", "l")] != 90 {
		t.Fatalf("%v", got)
	}
}

// The diagnosis and delete check find LUNs by serial in lun_labels; a
// template with the full path in lun or vserver for svm gives back the
// inventory's names, so the perf reads that follow match.
func TestLUNLabelsBySerialNormalizes(t *testing.T) {
	const sh = "80abcdef0123456789abcdef"
	f := harvestEval{series: map[string][]Series{"lun_labels": {
		ser(1, "cluster", "ntap-01", "vserver", "svm1", "lun", "/vol/vol1/q1/lun_a", "volume", "vol1", "serial_hex", sh, "node", "n1"),
	}}}
	s := &Server{Metrics: &VMClient{Direct: f}}
	got := lunLabelsBySerial(func(q string, key func(map[string]string) string) map[string]float64 {
		v, _ := s.instant(context.Background(), q, key)
		return v
	}, []string{sh}, "cluster", "svm", "volume", "lun", "node")
	if len(got) != 1 || got[0]["svm"] != "svm1" || got[0]["lun"] != "lun_a" || got[0]["volume"] != "vol1" || got[0]["node"] != "n1" {
		t.Fatalf("%v", got)
	}
}

// Reclaim (idle) list on a site whose lun_size has only path and vserver
// (sansim -fault ontap-lun-path) and whose perf lun_total_ops has the full
// path in lun (ontap-perf-lun-path): the two LUNs of vol1 folded into one
// nameless row and their I/O never matched their size, so a busy LUN could
// be listed idle.
func TestLoadIdleSiteLabels(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), p, ex, topology.Inputs{}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	size := func(name, v string) map[string]string {
		return map[string]string{"cluster": "na1", "vserver": "svm1", "volume": "vol1", "path": "/vol/vol1/" + name, "value": v}
	}
	perf := func(name, v string) map[string]string {
		return map[string]string{"cluster": "na1", "vserver": "svm1", "volume": "vol1", "lun": "/vol/vol1/" + name, "value": v}
	}
	vm := httptest.NewServer(fakeVM{
		"max_over_time(lun_total_ops":   {perf("idle_lun", "0.2"), perf("busy_lun", "500")},
		"count_over_time(lun_total_ops": {perf("idle_lun", "288"), perf("busy_lun", "288")},
		"last_over_time(lun_total_ops":  {{"cluster": "na1", "value": "2"}},
		"lun_size[":                     {size("idle_lun", "1099511627776"), size("busy_lun", "1099511627776")},
		"lun_labels": {{"cluster": "na1", "svm": "svm1", "volume": "vol1", "lun": "idle_lun", "serial_hex": "80ABCDEF0123456789ABCDEF", "value": "1"},
			{"cluster": "na1", "svm": "svm1", "volume": "vol1", "lun": "busy_lun", "serial_hex": "80ABCDEF0123456789ABCDE0", "value": "1"}},
	})
	defer vm.Close()
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	var r idleResp
	if code := get(t, h, "/api/reclaim/idle?platform=netapp&limit=50", &r); code != 200 {
		t.Fatalf("code %d", code)
	}
	if len(r.Rows) != 1 {
		t.Fatalf("rows %+v", r.Rows)
	}
	if l := r.Rows[0]; l.Name != "idle_lun" || l.Where != "svm1 / vol1" || l.Ref != "naa.600a098080abcdef0123456789abcdef" {
		t.Errorf("row %+v", l)
	}
}

// Harvest before 25.11 exports no lun_total_ops (docs/vendor/harvest.md):
// every NetApp IOPS read falls back to lun_read_ops + lun_write_ops.
func TestNAOpsOlderHarvest(t *testing.T) {
	got := naLUNOnce("avg_over_time", "lun_total_ops", `{cluster="c"}`, "15m")
	want := `max by (` + naLUNBy + `) ((avg_over_time(lun_total_ops{cluster="c"}[15m]) or (avg_over_time(lun_read_ops{cluster="c"}[15m]) + avg_over_time(lun_write_ops{cluster="c"}[15m]))))`
	if got != want {
		t.Errorf("naLUNOnce:\n got %s\nwant %s", got, want)
	}
	if q := naLUNOnce("avg_over_time", "lun_avg_write_latency", "", "15m"); strings.Contains(q, "lun_read_ops") {
		t.Errorf("latency read changed: %s", q)
	}
	for name, q := range idleQueries() {
		if strings.HasPrefix(name, "na.") && strings.Contains(q, "lun_total_ops") && !strings.Contains(q, "lun_read_ops") {
			t.Errorf("%s reads only lun_total_ops: %s", name, q)
		}
	}
}

// Harvest 22.02-22.08 RestPerf names LUN latencies lun_average_*_latency
// (sansim -harvest-version 22.08 serves them so): the LUN stats read them.
func TestLUNStatsNetAppOldLatencyNames(t *testing.T) {
	perf := func(v float64) Series {
		return ser(v, "cluster", "ntap-01", "svm", "svm1", "volume", "vol1", "lun", "lun_a")
	}
	f := harvestEval{series: map[string][]Series{
		"lun_average_write_latency": {perf(2000)},
		"lun_average_read_latency":  {perf(1000)},
		"lun_total_ops":             {perf(150)},
	}}
	s := &Server{Metrics: &VMClient{Direct: f}}
	k := topology.LUNStatKey{NAA: "naa.x", Platform: "netapp", Cluster: "ntap-01", SVM: "svm1", Volume: "vol1", LUN: "lun_a"}
	got, err := s.loadFamilyStats(context.Background(), lunFamilies[0], []topology.LUNStatKey{k})
	if err != nil {
		t.Fatal(err)
	}
	st := got[lunFamilies[0].statKey(k)]
	if st.Write == nil || *st.Write != 2 || st.Read == nil || *st.Read != 1 {
		t.Fatalf("no latency from lun_average_* names: %+v", st)
	}
}

func TestLatAlt(t *testing.T) {
	f := func(m string) string { return "avg_over_time(" + m + "[15m])" }
	if got, want := latAlt("lun_avg_read_latency", f), "(avg_over_time(lun_avg_read_latency[15m]) or avg_over_time(lun_average_read_latency[15m]))"; got != want {
		t.Errorf("got %s", got)
	}
	if got := latAlt("sanset_x", f); got != f("sanset_x") {
		t.Errorf("other metric changed: %s", got)
	}
	// norm28's age test must follow every quantile in an or-ed read.
	q := norm28(latAlt("lun_avg_write_latency", func(m string) string { return "quantile_over_time(0.5, " + m + "[28d])" }))
	if strings.Contains(q[strings.Index(q, ") and ("):], "quantile_over_time") || strings.Contains(q[strings.Index(q, ") and ("):], "[28d]") {
		t.Errorf("age test keeps a quantile: %s", q)
	}
}

// The LUN page's delete check reads NetApp I/O too (Harvest before 25.11:
// lun_read_ops + lun_write_ops).
func TestNetAppDeleteCheckIO(t *testing.T) {
	perf := func(v float64, lun string) Series {
		return ser(v, "cluster", "ntap-01", "vserver", "svm1", "volume", "vol1", "lun", lun)
	}
	f := harvestEval{series: map[string][]Series{"lun_total_ops": {perf(1037, "/vol/vol1/busy"), perf(0.2, "/vol/vol1/idle")}}}
	s := &Server{Metrics: &VMClient{Direct: f}}
	for _, tc := range []struct {
		lun  string
		hold bool
	}{{"busy", true}, {"idle", false}, {"unknown", false}} {
		d := &topology.LUNDetail{NetApp: &topology.NALUN{Cluster: "ntap-01", SVM: "svm1", Volume: "vol1", LUN: tc.lun}}
		d.Delete.Verdict = "safe_to_unmask"
		s.checkIO(d)
		if got := d.Delete.Verdict == "check_first"; got != tc.hold {
			t.Errorf("%s: verdict %s", tc.lun, d.Delete.Verdict)
		}
		if tc.hold && !strings.Contains(strings.Join(d.Delete.Hold, " "), "still does 1,037 IOPS (last hour)") {
			t.Errorf("hold %v", d.Delete.Hold)
		}
	}
}

// An NVMe namespace has namespace_* numbers (Harvest's Namespace perf object:
// labels svm, volume, namespace, path; no lun, no total_ops in stock RestPerf)
// in the LUN stats, in every spelling.
func TestLUNStatsNVMeNamespace(t *testing.T) {
	ns := func(v float64) Series {
		return ser(v, "cluster", "ntap-01", "svm", "svm1", "volume", "vol_nvme_00", "namespace", "ns_a", "path", "/vol/vol_nvme_00/ns_a")
	}
	for _, tc := range []struct {
		name string
		f    map[string][]Series
		iops bool
	}{
		{"stock RestPerf", map[string][]Series{"namespace_avg_write_latency": {ns(2000)}, "namespace_avg_read_latency": {ns(1000)},
			"namespace_read_ops": {ns(100)}}, false}, // read + write is one expression the fake store cannot add: the string is tested below
		{"average and total", map[string][]Series{"namespace_average_write_latency": {ns(2000)}, "namespace_average_read_latency": {ns(1000)},
			"namespace_total_ops": {ns(150)}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{Metrics: &VMClient{Direct: harvestEval{series: tc.f}}}
			k := topology.LUNStatKey{NAA: "eui.x", Platform: "netapp", Cluster: "ntap-01", SVM: "svm1", Volume: "vol_nvme_00", LUN: "ns_a"}
			got, err := s.loadFamilyStats(context.Background(), lunFamilies[0], []topology.LUNStatKey{k})
			if err != nil {
				t.Fatal(err)
			}
			st, ok := got[lunFamilies[0].statKey(k)]
			if !ok || st.Write == nil || *st.Write != 2 || st.Read == nil || *st.Read != 1 || tc.iops && (st.IOPS == nil || *st.IOPS != 150) {
				t.Fatalf("stats %+v", st)
			}
		})
	}
}

func TestNSSelAndNames(t *testing.T) {
	sel := naNSSel([]string{"c1"}, []string{"vol_nvme_00"}, []string{"ns_a"})
	m := regexp.MustCompile(`path=~"([^"]*)"`).FindStringSubmatch(sel)
	re := regexp.MustCompile("^(?:" + m[1] + ")$")
	for p, want := range map[string]bool{"/vol/vol_nvme_00/ns_a": true, "/vol/vol_nvme_00/q/ns_a": true, "/vol/vol_nvme_00/ns_ab": false, "/vol/other/ns_a": false} {
		if re.MatchString(p) != want {
			t.Errorf("%s: %v", p, !want)
		}
	}
	if got := nsNames("lun_avg_write_latency"); len(got) != 2 || got[0] != "namespace_avg_write_latency" || got[1] != "namespace_average_write_latency" {
		t.Errorf("names %v", got)
	}
	q := naBoth("lun_total_ops", func(m string, isNS bool) string { return "avg_over_time(" + m + "[15m])" })
	for _, w := range []string{"namespace_total_ops", "namespace_read_ops", "namespace_write_ops", "lun_read_ops"} {
		if !strings.Contains(q, w) {
			t.Errorf("total ops read lacks %s: %s", w, q)
		}
	}
	if got := nsNames("lun_read_data"); len(got) != 1 || got[0] != "namespace_read_data" {
		t.Errorf("names %v", got)
	}
}
