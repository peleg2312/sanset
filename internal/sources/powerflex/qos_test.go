package powerflex

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sim"
)

func TestLimitSamples(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	inv := &Inventory{Name: "pf-a", System: "pfsys1", Pools: []Pool{{ID: "p1", Name: "pool1", PDID: "pd1"}},
		SDCs: []SDC{{ID: "s1", Name: "esx0001"}, {ID: "s2"}},
		Volumes: []Volume{
			{ID: "v1", Name: "pf-app-01", PoolID: "p1", SDCs: []string{"s1", "s2"}, Limits: map[string]SDCLimit{"s1": {IOPS: ptr(2000), MBps: ptr(400)}, "s2": {IOPS: ptr(3000), MBps: ptr(0)}}},
			{ID: "v2", Name: "pf-app-02", PoolID: "p1", SDCs: []string{"s1"}},
		}}
	type row struct {
		name, sdc string
		v         float64
	}
	var got []row
	count := -1.0
	for _, s := range LimitSamples(inv, now) {
		l := map[string]string{}
		for _, x := range s.Labels {
			l[x.Name] = x.Value
		}
		if s.Name == "sanset_powerflex_sdc_limits" {
			count = s.Value
			if l["system"] != "pfsys1" || l["instance"] != "pf-a" {
				t.Errorf("count labels %v", l)
			}
			continue
		}
		if l["system"] != "pfsys1" || l["volume"] != "pf-app-01" || l["volume_id"] != "v1" || l["pool"] != "pool1" {
			t.Errorf("labels %v", l)
		}
		got = append(got, row{s.Name, l["sdc"], s.Value})
	}
	want := []row{{"sanset_powerflex_volume_sdc_limit_iops", "esx0001", 2000}, {"sanset_powerflex_volume_sdc_limit_mbs", "esx0001", 400},
		{"sanset_powerflex_volume_sdc_limit_iops", "s2", 3000}}
	if fmt.Sprint(got) != fmt.Sprint(want) || count != 2 {
		t.Errorf("got %v count %v, want %v count 2", got, count, want)
	}
	inv.Volumes[0].Limits = nil
	if ss := LimitSamples(inv, now); len(ss) != 1 || ss[0].Value != 0 {
		t.Errorf("no limits: %v", ss)
	}
}

// The sim's limits come through a full cycle on 4.x, 3.6 (strings, KB/s)
// and 5.x; on the bad day the hot volume reads about 97% of its limit.
func TestLimitsFromSim(t *testing.T) {
	for _, tc := range []struct {
		name, gen string
		idx       int
		bad       bool
	}{
		{"3.6 strings", "", 0, false},
		{"4.x", "", 1, false},
		{"5.x", "all", 1, false},
		{"4.x bad day", "", 1, true},
		{"5.x bad day", "all", 1, true},
	} {
		e := sim.New(sim.Small, 1)
		e.PFGen2 = tc.gen
		if tc.bad {
			e.MakeBadDay()
		}
		srv := httptest.NewServer(e.PowerFlex(tc.idx))
		c, _ := New(source(t, srv.URL), nil)
		col := NewCollector(c, t.TempDir())
		r, err := col.Cycle(context.Background(), time.Now())
		srv.Close()
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		want := 0
		for n := 0; n < e.Scale.PFVolumes; n++ {
			if _, _, ok := e.PFVolumeLimit(tc.idx, n); ok && n%10 != 0 {
				want++
			}
		}
		lim := map[string]float64{}
		count := -1.0
		for _, s := range r.State {
			switch s.Name {
			case "sanset_powerflex_sdc_limits":
				count = s.Value
			case "sanset_powerflex_volume_sdc_limit_iops":
				lim[label(s, "volume")] = s.Value
				if label(s, "sdc") == "" || label(s, "system") == "" {
					t.Errorf("%s: labels %v", tc.name, s.Labels)
				}
			}
		}
		// 3.x/4.x also carry the sim's mapping limits of limits_test.go (5000 IOPS).
		if want == 0 || int(count) < len(lim) || len(lim) < want || tc.gen != "" && len(lim) != want {
			t.Errorf("%s: count %v, %d iops limits, want %d", tc.name, count, len(lim), want)
		}
		hot := e.PFVolumeName(tc.idx, 1)
		var iops float64
		for _, s := range r.Samples {
			if (s.Name == "sanset_powerflex_volume_read_iops" || s.Name == "sanset_powerflex_volume_write_iops") && label(s, "volume") == hot {
				iops += s.Value
			}
		}
		ratio := iops / lim[hot]
		if tc.bad && (ratio < 0.95 || ratio > 0.99) || !tc.bad && ratio > 0.9 {
			t.Errorf("%s: %s at %.2f of its limit %v", tc.name, hot, ratio, lim[hot])
		}
	}
}

func ptr(v int64) *int64 { return &v }
