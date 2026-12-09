package api

import (
	"testing"
	"time"
)

// TestHarvestClusterRows: the collector's notes make per-cluster NetApp rows
// say why: a cluster Harvest stopped exporting is failing (was: no row at
// all, its LUNs shown as current), one with labels but no performance is
// late with the reason (was: healthy, its LUNs blank and judged idle).
func TestHarvestClusterRows(t *testing.T) {
	pt := [][2]float64{{0, 1}}
	notes := notesFrom([]Series{
		{Labels: map[string]string{"source": "harvest", "instance": "ntap-02", "level": "warn", "note": "no LUN performance"}, Points: pt},
		{Labels: map[string]string{"source": "harvest", "instance": "ntap-03", "level": "down", "note": "Harvest reports nothing"}, Points: pt},
		{Labels: map[string]string{"source": "harvest", "instance": "ntap-03", "level": "warn", "note": "other"}, Points: pt},
	})
	now := time.Unix(1_800_000_000, 0)
	recent := now.Add(-10 * time.Minute).Unix()
	half := 0.5
	tests := []struct {
		inst       string
		st         SourceStatus
		wantStatus string
		wantWhy    string
	}{
		{"ntap-01", SourceStatus{LastSuccess: &recent}, "healthy", ""},
		{"ntap-02", SourceStatus{LastSuccess: &recent, Progress: &half}, "late", "no LUN performance"},
		{"ntap-03", SourceStatus{LastSuccess: &recent}, "failing", "Harvest reports nothing"},
		{"ntap-04", SourceStatus{}, "unknown", "no pull recorded yet"},
	}
	for _, tc := range tests {
		st, why := classify(&tc.st, time.Hour, now)
		st, why = withNote(st, why, notes["harvest/"+tc.inst])
		if st != tc.wantStatus || why != tc.wantWhy {
			t.Errorf("%s: %s %q, want %s %q", tc.inst, st, why, tc.wantStatus, tc.wantWhy)
		}
	}
}
