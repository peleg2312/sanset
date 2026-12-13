package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/topology"
)

// Storage object names repeat across systems: PowerMax storage groups
// across arrays, PowerFlex volumes across systems, ONTAP SVMs, volumes,
// LUNs, nodes and aggregates across clusters. These tests give two objects
// of the same name on two systems different numbers, and check every answer
// shows each its own.

// promSeries is one stored series of promFake.
type promSeries struct {
	name   string
	labels map[string]string
	v      float64
}

// promFake is a metrics store that, unlike fakeVM, applies the query's
// label matchers and its "by (...)" grouping (max, or sum for "sum by").
// Arithmetic is ignored: values are stored as the API wants them (ms, %).
type promFake []promSeries

var (
	promMatcher = regexp.MustCompile(`(\w+)\s*(=~|!~|!=|=)\s*"((?:[^"\\]|\\.)*)"`)
	promBy      = regexp.MustCompile(`\b(max|sum) by \(([^)]*)\)`)
)

func (f promFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.FormValue("query")
	type res struct {
		Metric map[string]string `json:"metric"`
		Values [][2]any          `json:"values"`
	}
	groups := map[string]*res{}
	var order []string
	var by []string
	sum := false
	if m := promBy.FindStringSubmatch(q); m != nil {
		sum = m[1] == "sum"
		for _, l := range strings.Split(m[2], ",") {
			by = append(by, strings.TrimSpace(l))
		}
	}
	for _, s := range f {
		i := strings.Index(q, s.name)
		if i < 0 {
			continue
		}
		// The selector right after the name (or the {__name__=~...} one).
		sel := ""
		if rest := q[i+len(s.name):]; strings.HasPrefix(rest, "{") {
			sel = rest[:strings.Index(rest, "}")+1]
		} else if j := strings.Index(q, "{__name__"); j >= 0 {
			sel = q[j : j+strings.Index(q[j:], "}")+1]
		}
		ok := true
		for _, m := range promMatcher.FindAllStringSubmatch(sel, -1) {
			if m[1] == "__name__" {
				continue
			}
			pat, _ := strconv.Unquote(`"` + m[3] + `"`)
			v := s.labels[m[1]]
			switch m[2] {
			case "=":
				ok = ok && v == pat
			case "!=":
				ok = ok && v != pat
			default:
				hit := regexp.MustCompile("^(?:" + pat + ")$").MatchString(v)
				ok = ok && hit == (m[2] == "=~")
			}
		}
		if !ok {
			continue
		}
		l := s.labels
		if by != nil {
			l = map[string]string{}
			for _, b := range by {
				if v, ok := s.labels[b]; ok {
					l[b] = v
				}
			}
		}
		kb, _ := json.Marshal(l)
		g := groups[string(kb)]
		if g == nil {
			g = &res{Metric: l, Values: [][2]any{{r.FormValue("end"), s.v}}}
			groups[string(kb)] = g
			order = append(order, string(kb))
			continue
		}
		old := g.Values[0][1].(float64)
		if sum {
			g.Values[0][1] = old + s.v
		} else if s.v > old {
			g.Values[0][1] = s.v
		}
	}
	out := []res{}
	for _, k := range order {
		g := groups[k]
		g.Values[0][1] = strconv.FormatFloat(g.Values[0][1].(float64), 'f', -1, 64)
		out = append(out, *g)
	}
	json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": out}})
}

// The aggregating fake itself: matchers and grouping, so the tests below
// prove what they claim.
func TestPromFake(t *testing.T) {
	vm := httptest.NewServer(promFake{
		{"lun_avg_write_latency", map[string]string{"cluster": "a", "svm": "s", "volume": "v", "lun": "l"}, 20},
		{"lun_avg_write_latency", map[string]string{"cluster": "b", "svm": "s", "volume": "v", "lun": "l"}, 1},
	})
	defer vm.Close()
	s := &Server{Metrics: &VMClient{URL: vm.URL}}
	for _, c := range []struct {
		q    string
		want map[string]float64
	}{
		{`max by (svm, volume, lun) (lun_avg_write_latency{svm=~"s"})`, map[string]float64{"": 20}},
		{`sum by (svm) (lun_avg_write_latency{svm=~"s"})`, map[string]float64{"": 21}},
		{`max by (cluster, lun) (lun_avg_write_latency{cluster=~"b|c"})`, map[string]float64{"b": 1}},
		{`max by (cluster) (lun_avg_write_latency{cluster!="a"})`, map[string]float64{"b": 1}},
	} {
		got, err := s.instant(context.Background(), c.q, func(l map[string]string) string { return l["cluster"] })
		if err != nil || len(got) != len(c.want) {
			t.Errorf("%s: %v %v", c.q, got, err)
			continue
		}
		for k, v := range c.want {
			if got[k] != v {
				t.Errorf("%s: %v, want %v", c.q, got, c.want)
			}
		}
	}
}

// ontapClash: the same SVM, volume, LUN, node and aggregate names on two
// clusters. ntap-a is hot (slow LUN, busy disks, full aggregate and FC
// port), ntap-b is healthy. Their LUN serials differ.
const (
	serialA = "38304b7630303030303030" + "31" // hex of the 12-char serial
	serialB = "38304b7630303030303030" + "32"
)

func ontapClash() promFake {
	var f promFake
	for _, c := range []struct {
		cluster, serial            string
		lat, ops, disk, aggr, fcpU float64
	}{
		{"ntap-a", serialA, 18, 900, 14, 120, 97},
		{"ntap-b", serialB, 0.6, 300, 0.2, 40, 25},
	} {
		lun := map[string]string{"cluster": c.cluster, "svm": "svm_san1", "volume": "vol_san_0000", "lun": "lun_0000_0", "node": "node-01"}
		labels := map[string]string{"serial_hex": c.serial}
		for k, v := range lun {
			labels[k] = v
		}
		vol := map[string]string{"cluster": c.cluster, "svm": "svm_san1", "volume": "vol_san_0000"}
		f = append(f,
			promSeries{"lun_labels", labels, 1},
			promSeries{"lun_avg_write_latency", lun, c.lat},
			promSeries{"lun_avg_read_latency", lun, c.lat / 2},
			promSeries{"lun_total_ops", lun, c.ops},
			promSeries{"qos_detail_volume_resource_latency", map[string]string{"cluster": c.cluster, "svm": "svm_san1", "volume": "vol_san_0000", "resource": "disk"}, c.disk},
			promSeries{"volume_labels", map[string]string{"cluster": c.cluster, "svm": "svm_san1", "volume": "vol_san_0000", "aggr": "aggr1_01"}, 1},
			promSeries{"headroom_aggr_current_utilization", map[string]string{"cluster": c.cluster, "aggr": "aggr1_01"}, c.aggr},
			promSeries{"fcp_util_percent", map[string]string{"cluster": c.cluster, "node": "node-01", "port": "0c"}, c.fcpU},
			// Trident FlexVol with the same name on both clusters, and one on ntap-b only.
			promSeries{"lun_avg_write_latency", map[string]string{"cluster": c.cluster, "svm": "svm_k8s", "volume": "trident_pvc_shared", "lun": "lun0"}, c.lat},
			promSeries{"lun_write_ops", map[string]string{"cluster": c.cluster, "svm": "svm_k8s", "volume": "trident_pvc_shared", "lun": "lun0"}, c.ops},
		)
		_ = vol
	}
	f = append(f, promSeries{"lun_avg_write_latency", map[string]string{"cluster": "ntap-b", "svm": "svm_k8s", "volume": "trident_pvc_only_b", "lun": "lun0"}, 2.5})
	return f
}

func hexSerialNAA(hexSerial string) string { return "naa.600a0980" + hexSerial }

// The VM diagnosis of a VM on the healthy cluster's LUN shows that LUN's,
// node's, aggregate's and FC port's numbers, not the hot same-named ones.
func TestDiagnosisONTAPClash(t *testing.T) {
	vm := httptest.NewServer(ontapClash())
	defer vm.Close()
	s := &Server{Metrics: &VMClient{URL: vm.URL}}
	for _, c := range []struct {
		serial, cluster       string
		lat, delay, aggr, fcp float64
	}{
		{serialB, "ntap-b", 0.6, 0.2, 40, 25},
		{serialA, "ntap-a", 18, 14, 120, 97},
	} {
		t.Run(c.cluster, func(t *testing.T) {
			q := &queries{s: s, ctx: context.Background(), sem: make(chan struct{}, 4)}
			p := s.platformQueries(q, nil, &topology.VMDetail{Name: "vm1", DatastoreNAA: hexSerialNAA(c.serial)})
			q.wg.Wait()
			if len(q.errs) > 0 {
				t.Fatal(q.errs)
			}
			if len(p.na) != 1 || p.na[0].cluster != c.cluster {
				t.Fatalf("LUNs found %+v", p.na)
			}
			hops := p.platformHops(&Diagnosis{})
			check := func(hop, item, label string, want float64) {
				t.Helper()
				for _, h := range hops {
					if h.Key != hop {
						continue
					}
					for _, it := range h.Items {
						if item != "" && it.Name != item {
							continue
						}
						for _, ch := range it.Checks {
							if strings.HasPrefix(ch.Label, label) {
								if ch.Now == nil || *ch.Now != want {
									t.Errorf("%s %s %s: %v, want %v", hop, it.Name, label, ch.Now, want)
								}
								return
							}
						}
					}
				}
				t.Errorf("%s %s %s: not found in %+v", hop, item, label, hops)
			}
			check("na-lun", "lun_0000_0", "Write latency", c.lat)
			check("na-where", "", "Time spent here", c.delay)
			check("na-node", "node-01", "Aggregate aggr1_01 headroom", c.aggr)
			check("na-node", "node-01", "FC target port utilisation", c.fcp)
		})
	}
}

// The VM hops (volumeHealth) read each LUN on its own cluster.
func TestVolumeHealthONTAPClash(t *testing.T) {
	vm := httptest.NewServer(ontapClash())
	defer vm.Close()
	s := &Server{Metrics: &VMClient{URL: vm.URL}}
	try := func(q string, key func(map[string]string) string) map[string]float64 {
		m, err := s.instant(context.Background(), q, key)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	d := &topology.VMDetail{Paths: []topology.PathRow{
		{NAA: hexSerialNAA(serialA), Platform: "netapp", NetAppSerial: serialA},
		{NAA: hexSerialNAA(serialB), Platform: "netapp", NetAppSerial: serialB},
	}}
	got := map[string]float64{}
	for _, v := range s.volumeHealth(context.Background(), d.Paths, nil, try) {
		if v.Now == nil {
			t.Fatalf("%+v: no number", v)
		}
		got[v.System] = *v.Now
	}
	if got["ntap-a"] != 18 || got["ntap-b"] != 0.6 {
		t.Errorf("per cluster %v, want ntap-a 18, ntap-b 0.6", got)
	}
}

// /api/ontapstats: a Trident FlexVol name on two clusters gets no numbers
// when asked by name alone (and says where it is), each its own when asked
// as cluster/svm/flexvol; a name on one cluster still answers by name.
func TestOntapStatsClash(t *testing.T) {
	vm := httptest.NewServer(ontapClash())
	defer vm.Close()
	s := &Server{Metrics: &VMClient{URL: vm.URL}}
	rec := httptest.NewRecorder()
	s.ontapStats(rec, httptest.NewRequest("GET", "/api/ontapstats?v=trident_pvc_shared&v=ntap-a/svm_k8s/trident_pvc_shared&v=ntap-b/svm_k8s/trident_pvc_shared&v=trident_pvc_only_b", nil))
	var out map[string]*OntapStat
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err, rec.Body.String())
	}
	for _, c := range []struct {
		key, cluster string
		write        float64 // 0: none
		ambiguous    int
	}{
		{"trident_pvc_shared", "", 0, 2},
		{"ntap-a/svm_k8s/trident_pvc_shared", "ntap-a", 18, 0},
		{"ntap-b/svm_k8s/trident_pvc_shared", "ntap-b", 0.6, 0},
		{"trident_pvc_only_b", "ntap-b", 2.5, 0},
	} {
		st := out[c.key]
		switch {
		case st == nil:
			t.Errorf("%s: missing", c.key)
		case len(st.Ambiguous) != c.ambiguous:
			t.Errorf("%s: ambiguous %v", c.key, st.Ambiguous)
		case c.write == 0 && (st.Write != nil || st.Kind != ""):
			t.Errorf("%s: numbers for an ambiguous name %+v", c.key, st)
		case c.write != 0 && (st.Write == nil || *st.Write != c.write || st.Cluster != c.cluster):
			t.Errorf("%s: %+v, want %v on %s", c.key, st, c.write, c.cluster)
		}
	}
}

func TestByFlexVol(t *testing.T) {
	for _, c := range []struct {
		name string
		in   map[string]float64
		want map[string]float64
	}{
		{"one place", map[string]float64{"a/s/v": 3}, map[string]float64{"v": 3}},
		{"two clusters", map[string]float64{"a/s/v": 3, "b/s/v": 1, "b/s/w": 2}, map[string]float64{"w": 2}},
		{"two SVMs", map[string]float64{"a/s1/v": 3, "a/s2/v": 1}, map[string]float64{}},
	} {
		got := byFlexVol(c.in)
		if len(got) != len(c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
		for k, v := range c.want {
			if got[k] != v {
				t.Errorf("%s: %v, want %v", c.name, got, c.want)
			}
		}
	}
}

// PowerFlex: the same volume name on two systems, one rebuilding.
func TestPflexStatsClash(t *testing.T) {
	vol := func(sys string) map[string]string {
		return map[string]string{"system": sys, "pool": "SP-SSD-1", "volume": "app-shared-01"}
	}
	vm := httptest.NewServer(promFake{
		{"sanset_powerflex_volume_write_latency_ms", vol("pflex-03"), 7.5},
		{"sanset_powerflex_volume_write_latency_ms", vol("pflex-04"), 0.3},
		{"sanset_powerflex_volume_write_iops", vol("pflex-03"), 100},
		{"sanset_powerflex_volume_write_iops", vol("pflex-04"), 4000},
	})
	defer vm.Close()
	s := &Server{Metrics: &VMClient{URL: vm.URL}}
	rec := httptest.NewRecorder()
	s.pflexStats(rec, httptest.NewRequest("GET", "/api/pflexstats?v=pflex-03/app-shared-01&v=pflex-04/app-shared-01", nil))
	var out map[string]*VMStat
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string][2]float64{"pflex-03/app-shared-01": {7.5, 100}, "pflex-04/app-shared-01": {0.3, 4000}} {
		st := out[k]
		if st == nil || st.Write == nil || *st.Write != want[0] || st.IOPS == nil || *st.IOPS != want[1] {
			t.Errorf("%s: %+v, want %v", k, st, want)
		}
	}
}

// PowerMax: the same storage group name on two arrays. The LUN list filter,
// the group numbers and the device page each keep to their own array.
func TestStorageGroupClash(t *testing.T) {
	ex, err := kuparashit.LoadDir("../sources/kuparashit/testdata")
	if err != nil {
		t.Fatal(err)
	}
	// Devices the fixture's hosts see (the third NAA is put on array 2 for the test).
	const a1, a2 = "000120000001", "000120000002"
	pm := &unisphere.Inventory{Source: "u4p-1", Arrays: []unisphere.ArrayInventory{
		{Array: a1, Volumes: []unisphere.Volume{
			{ID: "0012A", NAA: "naa.60000970000120000001533030303031", SizeBytes: 100 << 30, SGs: []string{"SG_SHARED_APP"}},
			{ID: "0012B", NAA: "naa.60000970000120000001533030303032", SizeBytes: 100 << 30, SGs: []string{"SG_SHARED_APP"}},
		}},
		{Array: a2, Volumes: []unisphere.Volume{
			{ID: "0012A", NAA: "naa.60000970000120000001533030303033", SizeBytes: 300 << 30, SGs: []string{"SG_SHARED_APP"}},
		}},
	}}
	pf := []*powerflex.Inventory{
		{Name: "pf-3", System: "pflex-03", SystemID: "7b2f7c3a00000003", Volumes: []powerflex.Volume{{ID: "4a1b000200000001", Name: "app-shared-01", SizeInKb: 1 << 20}}},
		{Name: "pf-4", System: "pflex-04", SystemID: "7b2f7c3a00000004", Volumes: []powerflex.Volume{{ID: "4a1b000300000001", Name: "app-shared-01", SizeInKb: 1 << 20}}},
	}
	p := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), p, ex, topology.Inputs{PowerMax: []*unisphere.Inventory{pm}, PowerFlex: pf}); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	sg := func(arr string) map[string]string { return map[string]string{"array": arr, "id": "SG_SHARED_APP"} }
	vm := httptest.NewServer(promFake{
		{"sanset_powermax_storage_group_write_response_time", sg(a1), 12},
		{"sanset_powermax_storage_group_write_response_time", sg(a2), 0.4},
		{"sanset_powermax_storage_group_host_ios", sg(a1), 900},
		{"sanset_powermax_storage_group_host_ios", sg(a2), 50},
	})
	defer vm.Close()
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()

	type lunPage struct {
		Rows  []topology.LUNRow
		Total int
	}
	for _, c := range []struct {
		url   string
		total int
		array string
	}{
		{"/api/luns?group=" + a1 + "/SG_SHARED_APP", 2, a1},
		{"/api/luns?group=" + a2 + "/SG_SHARED_APP", 1, a2},
		{"/api/luns?array=" + a2 + "&group=SG_SHARED_APP", 1, a2}, // an old link: bare name with its array
		{"/api/luns?group=SG_SHARED_APP", 3, "*"},                 // a bare name alone is both arrays, each row with its own
		{"/api/luns?group=" + a1 + "/SG_SHARED_APP&sort=-lat", 2, a1},
		{"/api/luns?pfvolume=pflex-04/app-shared-01", 1, ""}, // no ESXi host sees it in the fixture: its own LUN row
	} {
		var pg lunPage
		if code := get(t, h, c.url, &pg); code != 200 || pg.Total != c.total {
			t.Errorf("%s: %d, %d rows, want %d", c.url, code, pg.Total, c.total)
			continue
		}
		for _, r := range pg.Rows {
			if r.Array != c.array && c.array != "*" {
				t.Errorf("%s: row on %s, want %s", c.url, r.Array, c.array)
			}
		}
	}
	var st map[string]*VMStat
	get(t, h, "/api/groupstats?g="+a1+"/SG_SHARED_APP&g="+a2+"/SG_SHARED_APP", &st)
	if x := st[a1+"/SG_SHARED_APP"]; x == nil || x.Write == nil || *x.Write != 12 {
		t.Errorf("array 1 group: %+v", x)
	}
	if x := st[a2+"/SG_SHARED_APP"]; x == nil || x.Write == nil || *x.Write != 0.4 {
		t.Errorf("array 2 group: %+v", x)
	}
}

func TestGroupKeys(t *testing.T) {
	for _, c := range []struct {
		gs    []string
		array string
		want  string
	}{
		{[]string{"A/SG"}, "", "A/SG"},
		{[]string{"A/SG"}, "B", "A/SG"},
		{[]string{"SG"}, "B", "B/SG"},
		{[]string{"SG"}, "", "SG"},
	} {
		if got := strings.Join(groupKeys(c.gs, c.array), ","); got != c.want {
			t.Errorf("%v %q: %s, want %s", c.gs, c.array, got, c.want)
		}
	}
}
