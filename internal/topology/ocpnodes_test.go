package topology

import (
	"fmt"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/ocp"
)

func TestPathTarget(t *testing.T) {
	for in, want := range map[string]string{
		"pci-0000:3b:00.0-fc-0x5000097300a1b005-lun-3":             "fc 0x5000097300a1b005",
		"ip-10.1.2.3:3260-iscsi-iqn.1992-08.com.netapp:sn.1-lun-0": "iscsi 10.1.2.3:3260",
		"pci-0000:00:17.0-ata-1":                                   "pci-0000:00:17.0-ata-1",
		"pci-0000:3b:00.0-fc-0x5000097300a1b005-lun-3-part1":       "fc 0x5000097300a1b005",
	} {
		if got := pathTarget(in); got != want {
			t.Errorf("%s: %q want %q", in, got, want)
		}
	}
}

func TestPathGaps(t *testing.T) {
	path := func(tgt string, lun int) string { return fmt.Sprintf("pci-0000:3b:00.0-fc-%s-lun-%d", tgt, lun) }
	four := func(lun int) []string {
		return []string{path("0xa1", lun), path("0xa2", lun), path("0xb1", lun), path("0xb2", lun)}
	}
	two := func(lun int) []string { return []string{path("0xa1", lun), path("0xa2", lun)} }
	cases := []struct {
		name string
		luns []ocp.NodeLUN
		want map[int]int // index -> expected
	}{
		{"all four", []ocp.NodeLUN{{Node: "n1", Paths: four(1)}, {Node: "n2", Paths: four(1)}, {Node: "n3", Paths: four(1)}}, map[int]int{}},
		{"one node lost a fabric", []ocp.NodeLUN{{Node: "n1", Paths: two(1)}, {Node: "n1", Paths: two(2)}, {Node: "n2", Paths: four(1)}, {Node: "n3", Paths: four(1)}, {Node: "n4", Paths: four(2)}},
			map[int]int{0: 4, 1: 4}},
		{"a small port group on purpose", []ocp.NodeLUN{{Node: "n1", Paths: two(1)}, {Node: "n2", Paths: two(1)}, {Node: "n3", Paths: two(2)},
			{Node: "n2", Paths: four(1)}, {Node: "n3", Paths: four(1)}, {Node: "n4", Paths: four(2)}}, map[int]int{}},
		{"peers on one node only", []ocp.NodeLUN{{Node: "n1", Paths: two(1)}, {Node: "n2", Paths: four(1)}, {Node: "n2", Paths: four(2)}, {Node: "n2", Paths: four(3)}}, map[int]int{}},
		{"other array's targets", []ocp.NodeLUN{{Node: "n1", Paths: []string{path("0xc1", 1)}}, {Node: "n2", Paths: four(1)}, {Node: "n3", Paths: four(1)}, {Node: "n4", Paths: four(1)}}, map[int]int{}},
	}
	for _, c := range cases {
		got := PathGaps(c.luns)
		if len(got) != len(c.want) {
			t.Errorf("%s: %+v", c.name, got)
			continue
		}
		for i, exp := range c.want {
			if got[i].Expected != exp || len(got[i].Missing) == 0 {
				t.Errorf("%s: row %d %+v, want %d", c.name, i, got[i], exp)
			}
		}
	}
}
