package api

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// Default cluster names repeat in every vCenter. Taking down every host of
// vc1's Cluster01 must not count vc2's Cluster01 hosts as room for its VMs:
// vMotion does not cross vCenters.
func TestHostStepSameClusterNameTwoVCenters(t *testing.T) {
	n := &topology.PlanNames{
		Clusters: map[string][]string{
			"cluster01": {"vc1/esx1", "vc1/esx2", "vc2/esx1", "vc2/esx2", "vc2/esx3"},
			"sql":       {"vc1/sql1", "vc1/sql2", "vc1/sql3", "vc1/sql4"},
		},
		HostProblems: map[string][]string{},
	}
	cases := []struct {
		name    string
		hosts   []string
		verdict string
		find    string
	}{
		{"all of vc1's Cluster01", []string{"vc1/esx1", "vc1/esx2"}, "stop", "Every host of cluster CLUSTER01 (vc1) goes down"},
		{"one of vc2's Cluster01", []string{"vc2/esx1"}, "safe", "the other 2 hosts of CLUSTER01 (vc2)"},
		{"one of vc1's Cluster01", []string{"vc1/esx1"}, "safe", "the other 1 hosts of CLUSTER01 (vc1)"},
		{"a name in one vCenter only", []string{"vc1/sql1"}, "safe", "the other 3 hosts of SQL."},
		{"no cluster", []string{"vc1/lonely"}, "stop", "lonely in no cluster"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v, f := hostStep(c.hosts, n)
			if v != c.verdict || !strings.Contains(strings.Join(f, " | "), c.find) {
				t.Errorf("got %s %q, want %s with %q", v, f, c.verdict, c.find)
			}
		})
	}
}
