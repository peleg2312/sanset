package sim

import (
	"context"
	"strings"
	"testing"
	"time"

	"net/http/httptest"
)

// The MDS collector against the simulated switch of the degraded host: the
// ITL read runs as the cycle's one extra read, its second round yields path
// series, and the degraded path is ~10x slower than its sibling with a
// normal DAL. The meter counts the calls the ITL read adds.
func TestSimPathLatency(t *testing.T) {
	e := New(Small, 1)
	host := e.DegradedPathHost()
	if host == "" {
		t.Fatal("no degraded path host")
	}
	var hba string
	for _, h := range e.Hosts {
		if h.Name == host {
			hba = h.HBA[0]
		}
	}
	at := e.logins()[hba]
	meter := NewMeter()
	srv := httptest.NewServer(meter.Wrap("mds", e.MDS(at.sw)))
	defer srv.Close()
	col := mdsCollector(t, srv.URL)
	now := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	ect := map[string][2]float64{} // target -> ect µs, timed I/Os (last values)
	dal := map[string]float64{}
	init := simFCID(at)
	for k := 0; k <= 12; k++ {
		r, _ := col.Cycle(context.Background(), now.Add(time.Duration(k)*5*time.Minute))
		itl := false
		for _, s := range r.Samples {
			itl = itl || strings.HasPrefix(s.Name, "sanset_mds_path_")
		}
		if itl {
			// The simulated totals grow with the wall clock (whole seconds):
			// the next round must see them move.
			time.Sleep(1100 * time.Millisecond)
		}
		for _, s := range r.Samples {
			key := s.Key()
			if !strings.HasPrefix(key, "sanset_mds_path_") || !strings.Contains(key, `initiator="`+init+`"`) {
				continue
			}
			i := strings.Index(key, `target="`)
			tgt := key[i+8 : i+16]
			v := ect[tgt]
			switch {
			case strings.HasPrefix(key, "sanset_mds_path_ect_us_total"):
				if strings.Contains(key, `op="read"`) {
					v[0] = s.Value
				}
			case strings.HasPrefix(key, "sanset_mds_path_timed_ios_total"):
				if strings.Contains(key, `op="read"`) {
					v[1] = s.Value
				}
			case strings.HasPrefix(key, "sanset_mds_path_dal_us_total"):
				dal[tgt] = s.Value
			}
			ect[tgt] = v
		}
	}
	if len(ect) != 2 {
		t.Fatalf("paths of %s (%s): %v", host, init, ect)
	}
	var ms []float64
	for _, v := range ect {
		if v[1] <= 0 {
			t.Fatalf("no I/O difference on a path: %v (two ITL rounds?)", ect)
		}
		ms = append(ms, v[0]/v[1]/1000)
	}
	lo, hi := min(ms[0], ms[1]), max(ms[0], ms[1])
	if hi < 8 || lo > 2 {
		t.Errorf("read ECT %.2f and %.2f ms: want one degraded (~10) and one healthy (<2)", hi, lo)
	}
	for _, r := range meter.Report(false) {
		t.Logf("%s: %d calls, %d bytes out in 13 cycles (ITL rows of the last round: %d)", r.Source, r.Calls, r.BytesOut, col.ITLRows())
	}
}
