package unisphere

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sim"
)

// sansim unisphere-repl-refused: the refused array reports its replication
// as not read (0), the other array as read (1).
func TestReplicationReadPerArray(t *testing.T) {
	t.Setenv("SANSET_TEST_U4P_PW", "pw")
	for _, tc := range []struct {
		fault string
		want  map[int]float64 // array index -> sanset_powermax_replication_read
	}{
		{"", map[int]float64{0: 1, 2: 1}},
		{sim.FaultUniReplRefused, map[int]float64{0: 0, 2: 1}},
	} {
		e := sim.New(sim.Small, 1)
		if tc.fault != "" {
			if err := e.SetFaults(tc.fault); err != nil {
				t.Fatal(err)
			}
		}
		srv := httptest.NewServer(e.Unisphere(0))
		src := testSource(srv.URL)
		src.Budget.Retries = new(int)
		c, err := New(src, nil)
		if err != nil {
			t.Fatal(err)
		}
		r, err := NewCollector(c).Cycle(context.Background(), time.Now())
		srv.Close()
		if err != nil && !sched.IsPartial(err) {
			t.Fatalf("%q: %v", tc.fault, err)
		}
		got := map[string]float64{}
		for _, s := range r.State {
			if s.Name == "sanset_powermax_replication_read" {
				for _, l := range s.Labels {
					if l.Name == "array" {
						got[l.Value] = s.Value
					}
				}
			}
		}
		for a, w := range tc.want {
			if v, ok := got[e.ArrayIDs[a]]; !ok || v != w {
				t.Errorf("%q: array %s read %v (present %v), want %v", tc.fault, e.ArrayIDs[a], v, ok, w)
			}
		}
	}
}

func TestRepReadFreshness(t *testing.T) {
	col := NewCollector(&Client{src: testSource("http://x")})
	now := time.Now()
	if s := col.repReadSample("A", now); s != nil {
		t.Fatal("a sample before any try")
	}
	col.noteRep("A", nil, now)
	col.noteRep("A", context.DeadlineExceeded, now.Add(time.Hour)) // one failed hour: last state kept
	if s := col.repReadSample("A", now.Add(time.Hour)); len(s) != 1 || s[0].Value != 1 {
		t.Errorf("after one failed hour: %v", s)
	}
	if s := col.repReadSample("A", now.Add(3*time.Hour)); len(s) != 1 || s[0].Value != 0 {
		t.Errorf("after three hours: %v", s)
	}
}
