package probe

import (
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// harvestStock are the templates the chart's Harvest image (26.11) ships for
// the objects SANset turns on (conf/rest/9.12.0, conf/restperf/9.12.0 and the
// ZAPI twins). Harvest 25.02 removed workload_detail*.yaml.
var harvestStock = map[string]bool{
	"aggr.yaml": true, "lif.yaml": true, "lun.yaml": true, "node.yaml": true, "volume.yaml": true, "snapmirror.yaml": true,
	"fcp.yaml": true, "system_node.yaml": true, "namespace.yaml": true, "resource_headroom_cpu.yaml": true, "resource_headroom_aggr.yaml": true,
	"wafl.yaml": true, "disk.yaml": true, // restperf/9.12.0 and zapiperf/cdot/9.8.0, read at Harvest main 2026-12-10
}

// TestChartHarvestTemplates: every Harvest object the chart turns on names a
// template the Harvest image has, or one the chart mounts itself. A missing
// template is only a line in Harvest's log: its metrics just never appear.
func TestChartHarvestTemplates(t *testing.T) {
	vb, err := os.ReadFile("../../deploy/helm/sanset/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	tb, err := os.ReadFile("../../deploy/helm/sanset/templates/harvest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Harvest struct {
			RestObjects map[string]string `yaml:"restObjects"`
			PerfObjects map[string]string `yaml:"perfObjects"`
		} `yaml:"harvest"`
	}
	if err := yaml.Unmarshal(vb, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Harvest.PerfObjects) == 0 || v.Harvest.PerfObjects["WorkloadDetailVolume"] == "" {
		t.Fatalf("perfObjects %v: the delay centers (WorkloadDetailVolume) are off", v.Harvest.PerfObjects)
	}
	check := func(kind string, objs map[string]string) {
		for obj, file := range objs {
			if harvestStock[file] {
				continue
			}
			if !strings.Contains(string(tb), "/"+file+",") {
				t.Errorf("%s %s: %s is neither in Harvest 26.11 nor mounted by the chart", kind, obj, file)
			}
		}
	}
	check("Rest", v.Harvest.RestObjects)
	check("RestPerf", v.Harvest.PerfObjects)
}
