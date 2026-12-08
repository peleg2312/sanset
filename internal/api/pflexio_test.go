package api

import (
	"errors"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// A PowerFlex volume mapped to no SDC is "safe" on Reclaim and "No VMware
// user found" on its page. If PowerFlex still sees I/O on it, something uses
// it: never safe. Unread I/O is not a pass either.
func TestPowerFlexIOTakesSafeAway(t *testing.T) {
	io := map[string]float64{"pflex-01/busy": 1037, "pflex-01/idle": 0.4, "pflex-02/edge": 1, "pflex-01/stale": 0}
	fresh := map[string]float64{"pflex-01/busy": 0, "pflex-01/idle": 0, "pflex-02/edge": 0}
	tests := []struct {
		name, system, volume string
		ioErr                error
		safe                 bool
		reason               string // part of the reason, when not safe
	}{
		{"busy", "pflex-01", "busy", nil, false, "up to 1,037 IOPS"},
		{"under the floor", "pflex-01", "idle", nil, true, ""},
		{"at the floor", "pflex-02", "edge", nil, false, "up to 1 IOPS"},
		{"no numbers for it (metrics down, renamed)", "pflex-01", "new", nil, false, "no I/O numbers"},
		{"no numbers lately", "pflex-01", "stale", nil, false, "last 30 minutes"},
		{"same name, other system", "pflex-02", "busy", nil, false, "no I/O numbers"},
		{"metrics not read", "pflex-01", "idle", errors.New("down"), false, "I/O not checked"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			items := []topology.ReclaimItem{
				{Kind: "powerflex", Where: tc.system, Name: tc.volume, Safe: true, Reason: "Mapped nowhere; no host or PV uses it."},
				{Kind: "lun", Where: tc.system, Name: tc.volume, Reason: "Unmask first."}, // not a PowerFlex candidate: untouched
			}
			ioReclaim(items, io, fresh, tc.ioErr)
			if it := items[0]; it.Safe != tc.safe || !strings.Contains(it.Reason, tc.reason) {
				t.Errorf("safe %v reason %q, want %v and %q", it.Safe, it.Reason, tc.safe, tc.reason)
			}
			if items[1].Reason != "Unmask first." {
				t.Errorf("other kind changed: %+v", items[1])
			}
			// The device page says the same.
			d := &topology.LUNDetail{PowerFlex: &topology.PFVolume{System: tc.system, Name: tc.volume}}
			d.Delete.Verdict = "safe_to_unmask"
			if h := ioHold(io, fresh, tc.system, tc.volume); h != "" {
				d.Delete.AddHold("check_first", h)
			}
			if busy := d.Delete.Verdict == "check_first"; busy != (!tc.safe && tc.ioErr == nil) {
				t.Errorf("device verdict %s", d.Delete.Verdict)
			}
		})
	}
}
