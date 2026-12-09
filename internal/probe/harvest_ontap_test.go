package probe

import (
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/sources/ontap"
)

func TestLUNNameCheck(t *testing.T) {
	for _, c := range []struct {
		name  string
		l     map[string]string
		level string // "" = no line
		part  string
	}{
		{"usual", map[string]string{"svm": "s", "lun": "l1", "path": "/vol/v/l1"}, "", ""},
		{"full path in lun", map[string]string{"svm": "s", "lun": "/vol/v/l1"}, Info, "full path"},
		{"path only", map[string]string{"svm": "s", "path": "/vol/v/l1"}, Info, "only path"},
		{"neither", map[string]string{"svm": "s"}, Warn, "neither"},
		{"vserver", map[string]string{"vserver": "s", "lun": "l1"}, Warn, "pages stay empty"},
		{"vserver and full path in lun", map[string]string{"vserver": "s", "lun": "/vol/v/l1"}, Warn, "vserver"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := LUNNameCheck(c.l)
			if ok != (c.level != "") || ok && (got.Level != c.level || !strings.Contains(got.Detail, c.part)) {
				t.Errorf("%v %+v", ok, got)
			}
		})
	}
}

func TestONTAPReadChecks(t *testing.T) {
	inv := &ontap.Inventory{LUNs: []ontap.LUN{{Cluster: "c", Name: "a", SizeBytes: 1}, {Cluster: "c", Name: "b"}}}
	inv.Read.BadSize, inv.Read.Gone = 1, 3
	inv.Read.Failed = []string{"fc_lif_labels: timeout"}
	var lines []string
	for _, c := range ONTAPReadChecks(inv) {
		lines = append(lines, c.Level+" "+c.Detail)
	}
	all := strings.Join(lines, "\n")
	for _, want := range []string{"2 LUNs (1 with a size)", "1 of 2 LUNs: lun_size not found", "1 NetApp LUN or volume sizes SANset cannot read",
		"3 NetApp LUNs, volumes or FC LIFs Harvest stopped reporting", "last good kept: fc_lif_labels"} {
		if !strings.Contains(all, want) {
			t.Errorf("no %q in\n%s", want, all)
		}
	}
}

func TestDuplicateLUNCheck(t *testing.T) {
	if c := DuplicateLUNCheck(nil); c.Level != OK {
		t.Errorf("%+v", c)
	}
	c := DuplicateLUNCheck(map[string]int{"ntap-02": 3, "ntap-01": 1200})
	if c.Level != Warn || !strings.HasPrefix(c.Detail, "ntap-01 (1200 LUNs), ntap-02 (3 LUNs): two Harvest pollers") {
		t.Errorf("%+v", c)
	}
}
