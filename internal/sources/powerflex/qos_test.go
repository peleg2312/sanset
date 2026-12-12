package powerflex

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sim"
)

func TestMappingLimits(t *testing.T) {
	for _, tc := range []struct {
		name, mapped string
		want         string
	}{
		{"none", `[{"sdcId":"s1"}]`, "[]"},
		{"zeros", `[{"sdcId":"s1","limitIops":0,"limitBwInMbps":0}]`, "[]"},
		{"numbers", `[{"sdcId":"s2","limitIops":5000,"limitBwInMbps":400},{"sdcId":"s1","limitIops":2000}]`, "[{s1 2000 0} {s2 5000 400}]"},
		{"strings", `[{"sdcId":"s1","limitIops":"3000","limitBwInMbps":"0"}]`, "[{s1 3000 0}]"},
		{"kb/s only", `[{"sdcId":"s1","bandwidthLimitInKbps":204800}]`, "[{s1 0 200}]"},
		{"mb/s wins over kb/s", `[{"sdcId":"s1","limitBwInMbps":300,"bandwidthLimitInKbps":1024}]`, "[{s1 0 300}]"},
		{"null, N/A, negative", `[{"sdcId":"s1","limitIops":null,"limitBwInMbps":"N/A","bandwidthLimitInKbps":-1}]`, "[]"},
		{"float iops", `[{"sdcId":"s1","limitIops":2.5e3}]`, "[{s1 2500 0}]"},
	} {
		var w wireVolume
		if err := json.Unmarshal([]byte(`{"id":"v1","name":"v1","sizeInKb":1024,"mappedSdcInfo":`+tc.mapped+`}`), &w); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var got []SDCLimit
		for _, m := range w.Mapped {
			if l, ok := mappingLimit(m.SdcID, m.LimitIOPS, m.LimitMBs, m.LimitKBs); ok {
				got = append(got, l)
			}
		}
		// Sorted as readVolumes sorts.
		if len(got) == 2 && got[0].SDC > got[1].SDC {
			got[0], got[1] = got[1], got[0]
		}
		if s := fmt.Sprint(got); s != tc.want && !(tc.want == "[]" && len(got) == 0) {
			t.Errorf("%s: %s, want %s", tc.name, s, tc.want)
		}
	}
}

func TestLimitSamples(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	inv := &Inventory{Name: "pf-a", System: "pfsys1", Pools: []Pool{{ID: "p1", Name: "pool1", PDID: "pd1"}},
		SDCs: []SDC{{ID: "s1", Name: "esx0001"}, {ID: "s2"}},
		Volumes: []Volume{
			{ID: "v1", Name: "pf-app-01", PoolID: "p1", SDCs: []string{"s1", "s2"}, Limits: []SDCLimit{{SDC: "s1", IOPS: 2000, MBs: 400}, {SDC: "s2", IOPS: 3000}}},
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
		if want == 0 || count != float64(want) || len(lim) != want {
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
