package api

import (
	"testing"

	"github.com/peleg2312/sanset/internal/analysis"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestPCMemberGroups(t *testing.T) {
	pcs := &topology.PortChannels{Known: true, List: []topology.PortChannel{
		{Switch: "mds-a1", Name: "port-channel1", Members: []topology.PCMember{{Port: "fc16/1"}, {Port: "fc16/2"}, {Port: "fc16/3"}, {Port: "fc16/4"}}},
		{Switch: "mds-a1", Name: "port-channel2", Members: []topology.PCMember{{Port: "fc16/5"}, {Port: "fc16/6"}}}, // one member without a number: skipped
	}}
	util := map[string]float64{"mds-a1/fc16/1": 0.07, "mds-a1/fc16/2": 0.66, "mds-a1/fc16/3": 0.08, "mds-a1/fc16/4": 0.06, "mds-a1/fc16/5": 0.9}
	gs := pcMemberGroups(pcs, util)
	if len(gs) != 1 || gs[0].Key != "mds-a1 port-channel1" {
		t.Fatalf("groups %+v", gs)
	}
	o := analysis.FindOutliers(gs, analysis.PCMemberRule)
	if len(o) != 1 || o[0].Member != "fc16/2" {
		t.Errorf("outliers %+v", o)
	}
}
