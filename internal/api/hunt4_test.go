package api

import (
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// One storage group's replication read failed while its array's did not:
// its devices are check first, not safe, on the LUN page and on Reclaim.
func TestDeleteGuardUnreadStorageGroup(t *testing.T) {
	repl := classifyReplication(replData{
		repRead:  map[string]float64{"000120000001": 1},
		sgUnread: map[string]float64{"000120000001/SG_BAD": 1},
	}, time.Now())
	repl.srdfRead, repl.smRead, repl.snapRead = true, true, true
	g := &delGuard{repl: repl}
	d := &topology.LUNDetail{PowerMax: &topology.PMVolume{Array: "000120000001", StorageGroups: []string{"SG_OK", "SG_BAD"}}}
	d.NAA = "naa.60000970000120000001533030384431"
	d.Delete = topology.DeleteCheck{Verdict: "safe_to_unmask", Missing: []string{topology.MissingReplication}}
	g.checkDelete(d)
	if d.Delete.Verdict == "safe_to_unmask" || !strings.Contains(strings.Join(d.Delete.Missing, "; "), "SG_BAD") {
		t.Errorf("verdict %q missing %q", d.Delete.Verdict, d.Delete.Missing)
	}
	items := g.guardReclaim([]topology.ReclaimItem{
		{Kind: "lun", Ref: d.NAA, Array: "000120000001", Groups: []string{"SG_OK"}, Safe: true, Reason: "x."},
		{Kind: "lun", Ref: d.NAA, Array: "000120000001", Groups: []string{"SG_BAD"}, Safe: true, Reason: "x."},
	})
	if !items[0].Safe || items[1].Safe {
		t.Errorf("reclaim: %+v", items)
	}
}
