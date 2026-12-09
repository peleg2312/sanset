package api

import (
	"context"
	"strings"
	"testing"
	"time"
)

// harvestPathOnly answers like a Harvest whose Lun template has no lun
// label (path only), with the SVM as vserver: two LUNs in one volume must
// stay two LUNs, not fold into one size (sansim -fault ontap-lun-path).
type harvestPathOnly struct{}

func (harvestPathOnly) QueryRange(_ context.Context, q string, _, _ time.Time, _ time.Duration) ([]Series, error) {
	s := func(v float64, kv ...string) Series {
		l := map[string]string{"cluster": "ntap-01", "vserver": "svm1"}
		for i := 0; i+1 < len(kv); i += 2 {
			l[kv[i]] = kv[i+1]
		}
		return Series{Labels: l, Points: [][2]float64{{0, v}}}
	}
	const G = float64(gib)
	lun := func(v float64, path string) Series {
		if !strings.Contains(q, "path") { // the old grouping drops path: both LUNs fold into one
			return s(v, "volume", "vol1")
		}
		return s(v, "volume", "vol1", "path", path)
	}
	switch {
	case strings.Contains(q, "(lun_size["):
		return []Series{lun(500*G, "/vol/vol1/lun_a"), lun(500*G, "/vol/vol1/q1/lun_b")}, nil
	case strings.Contains(q, "(lun_size_used["):
		return []Series{lun(100*G, "/vol/vol1/lun_a"), lun(100*G, "/vol/vol1/q1/lun_b")}, nil
	case strings.Contains(q, "(volume_size["):
		return []Series{s(1200*G, "volume", "vol1")}, nil
	case strings.Contains(q, "volume_snapshot_reserve_percent"), strings.Contains(q, "volume_snapshots_size_used"):
		return []Series{s(0, "volume", "vol1")}, nil
	case strings.Contains(q, "volume_labels"):
		return []Series{s(1, "volume", "vol1", "type", "rw")}, nil
	}
	return nil, nil
}

func TestNetAppSizingPathOnlyLUNs(t *testing.T) {
	s := &Server{Metrics: &VMClient{Direct: harvestPathOnly{}}}
	out, err := s.loadNetAppSizing(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if out.Checked != 1 {
		t.Fatalf("checked %d volumes, want 1 (%v)", out.Checked, out.Errors)
	}
	// 2 LUNs of 500 GiB in 1200 GiB fit (1000 + 10% = 1100): no row.
	// Folded into one LUN of 500 GiB it would look 2x too big (shrink).
	if out.Shrink.Count != 0 || out.Fine != 1 {
		t.Fatalf("fine %d shrink %d rows %+v", out.Fine, out.Shrink.Count, out.Rows)
	}
}
