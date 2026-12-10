package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
)

func TestSetNetAppExclude(t *testing.T) {
	ov := &config.Overlay{}
	before := &config.Config{}
	what, err := setNetAppExclude(ov, json.RawMessage(`[{"cluster":"b","svm":"x"},{"cluster":"a"},{"cluster":"a","svm":"y"}]`), false, before)
	if err != nil || what == "" {
		t.Fatalf("what %q err %v", what, err)
	}
	if got := *ov.NetAppExclude; len(got) != 2 || got[0] != (config.NetAppExclude{Cluster: "a"}) || got[1] != (config.NetAppExclude{Cluster: "b", SVM: "x"}) {
		t.Errorf("stored %+v", got)
	}
	for _, bad := range []string{`[{"svm":"x"}]`, `[{"cluster":"a","svm":"x"},{"cluster":"a","svm":"x"}]`, `[{"cluster":"a","nope":1}]`} {
		if _, err := setNetAppExclude(&config.Overlay{}, json.RawMessage(bad), false, before); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
	if w, _ := setNetAppExclude(ov, nil, true, before); w == "" || ov.NetAppExclude != nil {
		t.Error("reset did nothing")
	}
}

func TestNetAppTree(t *testing.T) {
	ser := func(c, s, dc string, v float64) metrics.Series {
		return metrics.Series{Labels: map[string]string{"cluster": c, "svm": s, "datacenter": dc}, Points: [][2]float64{{1, v}}}
	}
	vols := []metrics.Series{ser("a", "s1", "maof", 3), ser("a", "s2", "maof", 2), ser("b", "s1", "fn", 1)}
	luns := []metrics.Series{ser("a", "s1", "maof", 10)}
	tree := netappTree(vols, luns, []config.NetAppExclude{{Cluster: "a", SVM: "s2"}, {Cluster: "gone"}})
	if len(tree) != 3 || tree[0].Name != "a" || tree[0].Volumes != 5 || tree[0].LUNs != 10 || tree[0].Datacenter != "maof" {
		t.Fatalf("tree %+v", tree)
	}
	if !tree[0].SVMs[1].Excluded || tree[0].SVMs[1].Missing || tree[0].SVMs[0].Excluded {
		t.Errorf("svms %+v", tree[0].SVMs)
	}
	if g := tree[2]; g.Name != "gone" || !g.Excluded || !g.Missing {
		t.Errorf("gone %+v", g)
	}
}

func TestApplyNetAppExcludeResetsCaches(t *testing.T) {
	s := &Server{}
	s.naCache.get("", func() (*naSizing, error) { return &naSizing{Checked: 1}, nil })
	s.applyNetAppExclude([]config.NetAppExclude{{Cluster: "a"}})
	defer metrics.SetNetAppExclude(nil)
	v, _ := s.naCache.get("", func() (*naSizing, error) { return &naSizing{Checked: 2}, nil })
	if v.Checked != 2 || !metrics.NetAppExcluded("a", "") {
		t.Errorf("cache kept %d", v.Checked)
	}
}

// A drafted NetApp alert runs in Grafana without SANset's exclude list: the
// query itself leaves out the clusters that are left out whole. Other
// metrics and an alert on one named cluster are not changed.
func TestAlertDraftLeavesOutExcludedClusters(t *testing.T) {
	metrics.SetNetAppExclude([]config.NetAppExclude{{Cluster: "ntap.05"}, {Cluster: "b"}, {Cluster: "c", SVM: "s"}})
	defer metrics.SetNetAppExclude(nil)
	find := func(key string) *alertTemplate {
		for i := range alertTemplates {
			if alertTemplates[i].Key == key {
				return &alertTemplates[i]
			}
		}
		t.Fatalf("no template %s", key)
		return nil
	}
	for _, c := range []struct {
		key   string
		match map[string]string
		has   string
		not   string
	}{
		{"ontap_write", nil, `cluster!~"b|ntap\\.05"`, ""},
		{"ontap_write", map[string]string{"cluster": "x"}, `cluster="x"`, "cluster!~"},
		{"vm_read", nil, "", "cluster!~"},
	} {
		d, err := fromTemplate(find(c.key), 5, "", c.match, "")
		if err != nil {
			t.Fatal(err)
		}
		if c.has != "" && !strings.Contains(d.Query, c.has) || c.not != "" && strings.Contains(d.Query, c.not) {
			t.Errorf("%s %v: %s", c.key, c.match, d.Query)
		}
	}
}

func TestNetAppTreeKnownOnly(t *testing.T) {
	// A cluster named only by a perf series (no labels): listed with 0 counts.
	known := zeroed([]metrics.Series{{Labels: map[string]string{"cluster": "p", "svm": "s9"}, Points: [][2]float64{{1, 55}}}, {Labels: map[string]string{"cluster": "q"}, Points: [][2]float64{{1, 3}}}})
	tree := netappTree(known, nil, nil)
	if len(tree) != 2 || tree[0].Name != "p" || len(tree[0].SVMs) != 1 || tree[0].Volumes != 0 || tree[1].Name != "q" || len(tree[1].SVMs) != 0 {
		t.Fatalf("tree %+v", tree)
	}
}
