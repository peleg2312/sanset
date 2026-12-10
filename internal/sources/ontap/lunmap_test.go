package ontap

import (
	"reflect"
	"testing"

	"github.com/peleg2312/sanset/internal/metrics"
)

func TestLunMapsFrom(t *testing.T) {
	ss := []metrics.Series{
		{Labels: map[string]string{"cluster": "c1", "svm": "s1", "lun": "/vol/v1/l1", "igroup": "ig1", "reporting_nodes": "c1-02,c1-01"}},
		{Labels: map[string]string{"cluster": "c1", "vserver": "s1", "path": "/vol/v1/q1/l2", "igroup": "ig1", "reporting_nodes": `["c1-03","c1-04"]`}},
		{Labels: map[string]string{"cluster": "c1", "svm": "s1", "lun": "/vol/v1/l3", "igroup": "ig1"}},                                   // no nodes: left out
		{Labels: map[string]string{"cluster": "c1", "svm": "s1", "lun": "/vol/v1/l1", "igroup": "ig1", "reporting_nodes": "c1-01,c1-02"}}, // the same map twice
	}
	got := lunMapsFrom(ss)
	want := []LunMap{
		{Cluster: "c1", SVM: "s1", Volume: "v1", LUN: "l1", Igroup: "ig1", Nodes: []string{"c1-01", "c1-02"}},
		{Cluster: "c1", SVM: "s1", Volume: "v1", LUN: "l2", Igroup: "ig1", Nodes: []string{"c1-03", "c1-04"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}
