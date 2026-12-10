package ontap

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

func TestLUNPathLabels(t *testing.T) {
	for _, c := range []struct {
		name                 string
		in                   []string
		svm, vol, qtree, lun string
	}{
		{"names given", []string{"svm", "s1", "volume", "v1", "lun", "l1", "path", "/vol/v1/l1"}, "s1", "v1", "", "l1"},
		{"path only", []string{"svm", "s1", "path", "/vol/v1/l1"}, "s1", "v1", "", "l1"},
		{"path only in a qtree", []string{"svm", "s1", "path", "/vol/v1/q1/l1"}, "s1", "v1", "q1", "l1"},
		{"lun is the full path", []string{"svm", "s1", "volume", "v1", "lun", "/vol/v1/q2/l1"}, "s1", "v1", "q2", "l1"},
		{"path with spaces", []string{"svm", "s1", "path", "/vol/v 1/lun 01"}, "s1", "v 1", "", "lun 01"},
		{"vserver for svm", []string{"vserver", "s9", "volume", "v1", "lun", "l1"}, "s9", "v1", "", "l1"},
		{"lun with a slash, not /vol", []string{"svm", "s1", "volume", "v1", "lun", "x/l1"}, "s1", "v1", "", "l1"},
		{"nothing", []string{"svm", "s1"}, "s1", "", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := map[string]string{"cluster": "c"}
			for i := 0; i+1 < len(c.in); i += 2 {
				in[c.in[i]] = c.in[i+1]
			}
			before := len(in)
			l := LUNLabels(in)
			if l["svm"] != c.svm || l["volume"] != c.vol || l["qtree"] != c.qtree || l["lun"] != c.lun {
				t.Errorf("got svm %q volume %q qtree %q lun %q", l["svm"], l["volume"], l["qtree"], l["lun"])
			}
			if len(in) != before {
				t.Error("input changed")
			}
		})
	}
}

// TestFromSeriesHarvestVariants: the LUN size must reach its LUN whatever
// the template calls the LUN, one bad size must not touch the others.
func TestFromSeriesHarvestVariants(t *testing.T) {
	for _, c := range []struct {
		name    string
		labels  []metrics.Series
		sizes   []metrics.Series
		want    map[string]int64 // volume/qtree/name -> size
		badSize int
		noName  int
	}{
		{"path only on both (trimmed template)",
			[]metrics.Series{ser(1, "cluster", "c", "svm", "s", "path", "/vol/v1/a", "serial_hex", "11"), ser(1, "cluster", "c", "svm", "s", "path", "/vol/v1/b")},
			[]metrics.Series{ser(10, "cluster", "c", "svm", "s", "path", "/vol/v1/a"), ser(20, "cluster", "c", "svm", "s", "path", "/vol/v1/b")},
			map[string]int64{"v1//a": 10, "v1//b": 20}, 0, 0},
		{"lun label is the full path",
			[]metrics.Series{ser(1, "cluster", "c", "svm", "s", "volume", "v1", "lun", "/vol/v1/a")},
			[]metrics.Series{ser(10, "cluster", "c", "svm", "s", "volume", "v1", "lun", "/vol/v1/a")},
			map[string]int64{"v1//a": 10}, 0, 0},
		{"same name in two qtrees",
			[]metrics.Series{ser(1, "cluster", "c", "svm", "s", "volume", "v1", "qtree", "q1", "lun", "a"), ser(1, "cluster", "c", "svm", "s", "volume", "v1", "qtree", "q2", "lun", "a")},
			[]metrics.Series{ser(10, "cluster", "c", "svm", "s", "volume", "v1", "qtree", "q1", "lun", "a"), ser(20, "cluster", "c", "svm", "s", "volume", "v1", "qtree", "q2", "lun", "a")},
			map[string]int64{"v1/q1/a": 10, "v1/q2/a": 20}, 0, 0},
		{"qtree known only from the labels' path",
			[]metrics.Series{ser(1, "cluster", "c", "svm", "s", "path", "/vol/v1/q1/a")},
			[]metrics.Series{ser(10, "cluster", "c", "svm", "s", "volume", "v1", "lun", "a")},
			map[string]int64{"v1/q1/a": 10}, 0, 0},
		{"NaN and negative sizes left out, counted",
			[]metrics.Series{ser(1, "cluster", "c", "svm", "s", "volume", "v1", "lun", "a"), ser(1, "cluster", "c", "svm", "s", "volume", "v1", "lun", "b"), ser(1, "cluster", "c", "svm", "s", "volume", "v1", "lun", "d")},
			[]metrics.Series{ser(math.NaN(), "cluster", "c", "svm", "s", "volume", "v1", "lun", "a"), ser(-1, "cluster", "c", "svm", "s", "volume", "v1", "lun", "b"), ser(30, "cluster", "c", "svm", "s", "volume", "v1", "lun", "d")},
			map[string]int64{"v1//a": 0, "v1//b": 0, "v1//d": 30}, 2, 0},
		{"vserver instead of svm",
			[]metrics.Series{ser(1, "cluster", "c", "vserver", "s", "volume", "v1", "lun", "a")},
			[]metrics.Series{ser(10, "cluster", "c", "vserver", "s", "volume", "v1", "lun", "a")},
			map[string]int64{"v1//a": 10}, 0, 0},
		{"no name, no path: counted",
			[]metrics.Series{ser(1, "cluster", "c", "svm", "s", "volume", "v1"), ser(1, "cluster", "c", "svm", "s", "volume", "v1", "lun", "a")},
			nil, map[string]int64{"v1//a": 0}, 0, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			inv := fromSeries(c.labels, c.sizes, nil, nil, time.Unix(0, 0))
			got := map[string]int64{}
			for _, l := range inv.LUNs {
				if l.SVM != "s" {
					t.Errorf("svm %q", l.SVM)
				}
				got[l.Volume+"/"+l.Qtree+"/"+l.Name] = l.SizeBytes
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
			for k, v := range c.want {
				if g, ok := got[k]; !ok || g != v {
					t.Errorf("%s: %d (%v), want %d", k, g, ok, v)
				}
			}
			if inv.Read.BadSize != c.badSize || inv.Read.NoName != c.noName {
				t.Errorf("notes %+v", inv.Read)
			}
		})
	}
}

// TestFromHarvestDropsGone: a LUN deleted 3 h ago is still in the 6 h read
// but not in the 2 h one: it leaves the inventory while its cluster still
// reports. A cluster with no recent series (Harvest down) keeps everything.
func TestFromHarvestDropsGone(t *testing.T) {
	a := ser(1, "cluster", "c1", "svm", "s", "volume", "v", "lun", "kept", "serial_hex", "11")
	gone := ser(1, "cluster", "c1", "svm", "s", "volume", "v", "lun", "deleted", "serial_hex", "22")
	quiet := ser(1, "cluster", "c2", "svm", "s", "volume", "v", "lun", "quiet", "serial_hex", "33")
	vm := &fakeVM{
		answers: map[string][]metrics.Series{"lun_labels": {a, gone, quiet}},
		recent:  map[string][]metrics.Series{"lun_labels": {a}},
	}
	inv, err := FromHarvest(context.Background(), vm, time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, l := range inv.LUNs {
		names = append(names, l.Name)
	}
	if strings.Join(names, ",") != "kept,quiet" {
		t.Errorf("luns %v", names)
	}
	if inv.Read.Gone != 1 || inv.Read.GoneLine() == "" {
		t.Errorf("notes %+v", inv.Read)
	}
}

// failVM fails the reads of the named metrics.
type failVM struct {
	fakeVM
	fail []string
}

func (f *failVM) QueryRange(ctx context.Context, q string, a, b time.Time, st time.Duration) ([]metrics.Series, error) {
	for _, m := range f.fail {
		if strings.Contains(q, "("+m+"[") || strings.Contains(q, `"`+m+`|`) {
			return nil, errors.New("query timed out")
		}
	}
	return f.fakeVM.QueryRange(ctx, q, a, b, st)
}

// TestFromHarvestSideReadFails: only lun_labels is needed; a failed size,
// volume or LIF read is noted and Fill keeps the last good values.
func TestFromHarvestSideReadFails(t *testing.T) {
	lun := ser(1, "cluster", "c1", "svm", "s", "volume", "v", "lun", "a", "serial_hex", "38304b733030313530303030")
	vm := &failVM{fakeVM: fakeVM{answers: map[string][]metrics.Series{"lun_labels": {lun}, "lun_total_ops": {ser(4, "cluster", "c1")}}},
		fail: []string{"lun_size", "volume_labels", "volume_size", "fc_lif_labels"}}
	inv, err := FromHarvest(context.Background(), vm, time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.LUNs) != 1 || len(inv.Read.Failed) != 4 || len(inv.Read.Lines()) != 4 {
		t.Fatalf("inv %+v notes %+v", inv.LUNs, inv.Read)
	}
	prev := &Inventory{
		LUNs:    []LUN{{Cluster: "c1", SVM: "s", Volume: "v", Name: "a", SizeBytes: 1 << 40}},
		Volumes: []Volume{{Cluster: "c1", SVM: "s", Name: "v", SizeBytes: 2 << 40}, {Cluster: "gone", Name: "x"}},
		LIFs:    []LIF{{Cluster: "c1", Name: "lif1", WWPN: "20:01:00:a0:98:5a:00:40"}},
	}
	inv.Fill(prev)
	if inv.LUNs[0].SizeBytes != 1<<40 || len(inv.Volumes) != 1 || inv.Volumes[0].SizeBytes != 2<<40 || len(inv.LIFs) != 1 {
		t.Errorf("filled %+v %+v %+v", inv.LUNs, inv.Volumes, inv.LIFs)
	}
	vm.fail = []string{"lun_labels"}
	if _, err := FromHarvest(context.Background(), vm, time.Unix(1_800_000_000, 0)); err == nil {
		t.Error("lun_labels failing must fail the read")
	}
}

// TestResolveQtree: an EMS event on /vol/v/q2/a names the LUN in qtree q2,
// not its namesake in q1.
func TestResolveQtree(t *testing.T) {
	inv := &Inventory{LUNs: []LUN{
		{Cluster: "c", SVM: "s", Volume: "v", Qtree: "q1", Name: "a", SerialHex: "111111111111111111111111"},
		{Cluster: "c", SVM: "s", Volume: "v", Qtree: "q2", Name: "a", SerialHex: "222222222222222222222222"},
	}}
	es := []Event{{Name: "LUN.offline", Cluster: "c", SVM: "s", Volume: "v", LUN: "/vol/v/q2/a"}, {Name: "LUN.offline", Cluster: "c", Volume: "v", LUN: "a"}}
	Resolve(es, inv)
	if len(es[0].NAAs) != 1 || es[0].NAAs[0] != NAAPrefix+"222222222222222222222222" {
		t.Errorf("qtree path: %v", es[0].NAAs)
	}
	if len(es[1].NAAs) != 2 {
		t.Errorf("name only: %v", es[1].NAAs)
	}
}

// Node of a LUN: Harvest's lun.yaml label "node" (Rest and ZAPI), other
// spellings, else the volume's node.
func TestLUNNodeSpellings(t *testing.T) {
	for _, c := range []struct {
		name string
		lun  []string
		want string
	}{
		{"node", []string{"node", "n1"}, "n1"},
		{"node_name", []string{"node_name", "n2"}, "n2"},
		{"location_node", []string{"location_node", "n3"}, "n3"},
		{"from the volume", nil, "nv"},
		{"none anywhere", []string{"volume", "other"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			kv := append([]string{"cluster", "c", "vserver", "s", "volume", "v1", "lun", "l1", "serial_hex", "aa"}, c.lun...)
			vols := []metrics.Series{ser(1, "cluster", "c", "svm", "s", "volume", "v1", "node", "nv")}
			inv := fromSeries([]metrics.Series{ser(1, kv...)}, nil, vols, nil, time.Now())
			if len(inv.LUNs) != 1 || inv.LUNs[0].Node != c.want {
				t.Errorf("LUNs %+v, want node %q", inv.LUNs, c.want)
			}
		})
	}
}
