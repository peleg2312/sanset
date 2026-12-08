package api

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

func TestFindNeighbours(t *testing.T) {
	k := func(a, b string) string { return a + "\x00" + b }
	d := neighbourData{
		// On array A: RAC grew 3x, ORA and SQL slowed, WEB is fine.
		sgIO:     map[string]float64{k("A", "RAC"): 30000, k("A", "ORA"): 2000, k("A", "SQL"): 1500, k("A", "WEB"): 800, k("B", "X"): 500},
		sgIONorm: map[string]float64{k("A", "RAC"): 10000, k("A", "ORA"): 2100, k("A", "SQL"): 1400, k("A", "WEB"): 900, k("B", "X"): 500},
		sgLat:    map[string]float64{k("A", "RAC"): 9, k("A", "ORA"): 9, k("A", "SQL"): 6, k("A", "WEB"): 1, k("B", "X"): 0.5},
		sgNorm:   map[string]float64{k("A", "RAC"): 1, k("A", "ORA"): 1, k("A", "SQL"): 1, k("A", "WEB"): 1, k("B", "X"): 0.5},
		ports: map[topology.GroupKey][]string{
			{Array: "A", Group: "RAC"}: {"FA-1D:4", "FA-2D:4"},
			{Array: "A", Group: "ORA"}: {"FA-1D:4", "FA-2D:4"},
			{Array: "A", Group: "SQL"}: {"FA-1D:4", "FA-2D:4"},
			{Array: "A", Group: "WEB"}: {"FA-3D:1"},
			{Array: "B", Group: "X"}:   {"FA-1D:1"},
		},
		dirBusy: map[string]float64{k("A", "FA-1D"): 92, k("A", "FA-2D"): 88, k("A", "FA-3D"): 20, k("B", "FA-1D"): 65},
		feBusy:  map[string]float64{k("A", "FA-1D:4"): 75, k("B", "FA-1D:1"): 30},
		srp:     map[string]float64{"A": 1, "B": 0.5}, srpNorm: map[string]float64{"A": 0.8, "B": 0.5},
		// PowerFlex pool P rebuilds; v1 is slow.
		pfIO: map[string]float64{k("S", "v1"): 100, k("S", "v2"): 50}, pfIONorm: map[string]float64{k("S", "v1"): 100, k("S", "v2"): 50},
		pfLat: map[string]float64{k("S", "v1"): 8, k("S", "v2"): 1}, pfNorm: map[string]float64{k("S", "v1"): 1, k("S", "v2"): 1},
		pfPool:  map[string]string{k("S", "v1"): "P", k("S", "v2"): "P"},
		rebuild: map[string]float64{k("S", "P"): 100 << 20},
	}
	out := findNeighbours(d, 5, 2, 1.8, 60, 80, 50, 70)
	if len(out.Resources) != 2 {
		for _, r := range out.Resources {
			t.Logf("%s %s %s: %s", r.Kind, r.System, r.ID, r.Verdict)
		}
		t.Fatalf("want the two directors as one entry and the rebuilding pool, got %d", len(out.Resources))
	}
	r := out.Resources[0]
	if r.Kind != "director" || r.ID != "FA-1D, FA-2D" || len(r.Greedy) != 1 || r.Greedy[0].ID != "RAC" || r.VictimsTotal != 2 {
		t.Fatalf("director entry %+v", r)
	}
	if r.Victims[0].ID != "ORA" { // 9x normal before 6x
		t.Errorf("worst victim first: %+v", r.Victims)
	}
	if !strings.Contains(r.Verdict, "RAC runs ×3.0 its normal IOPS (+20.0k) on directors FA-1D, FA-2D (92% busy); 2 storage groups") {
		t.Errorf("verdict %q", r.Verdict)
	}
	p := out.Resources[1]
	if p.Kind != "pool" || p.VictimsTotal != 1 || !strings.Contains(p.Verdict, "rebuilding at 100 MB/s") || p.Stress == nil || !p.Stress.Bad {
		t.Errorf("pool entry %+v", p)
	}
	if out.Groups != 5 || out.Arrays != 2 || out.Pools != 1 || out.Unmapped != 0 {
		t.Errorf("counts %+v", out)
	}
}
