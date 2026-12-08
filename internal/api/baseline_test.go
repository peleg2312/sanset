package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
)

func TestNorm28(t *testing.T) {
	q := norm28(`max by (array, id) (quantile_over_time(0.5, m{array="1"}[28d])) / 1000`)
	want := `(max by (array, id) (quantile_over_time(0.5, m{array="1"}[28d])) / 1000) and (max by (array, id) (count_over_time(m{array="1"}[1d] offset 72h)) / 1000)`
	if q != want {
		t.Errorf("got  %s\nwant %s", q, want)
	}
}

func TestSlowRule(t *testing.T) {
	tests := []struct {
		now, norm float64
		known     bool
		want      bool
	}{
		{4, 0, false, false},    // under the limit
		{8, 0, false, true},     // no normal yet: the limit alone
		{8, 5, true, false},     // under 2x normal
		{12, 5, true, true},     // over both
		{4.9, 0.1, true, false}, // 49x normal but under the limit
	}
	for _, tt := range tests {
		if got := slowRule(tt.now, tt.norm, tt.known); got != tt.want {
			t.Errorf("slowRule(%v, %v, %v) = %v", tt.now, tt.norm, tt.known, got)
		}
	}
}

// Insights and Home (estate's slow groups) use the same normals and rule: a
// group with no stored normal yet is slow by the limit alone in both.
func TestInsightsSameRuleAsHome(t *testing.T) {
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.FormValue("query")
		row := func(arr, id string, v float64) string {
			return fmt.Sprintf(`{"metric":{"array":%q,"id":%q},"values":[[1,"%g"]]}`, arr, id, v)
		}
		var res []string
		switch {
		case strings.Contains(q, BaselineMetric):
			for id, v := range map[string]float64{"SG_A": 10, "SG_D": 1} {
				res = append(res, fmt.Sprintf(`{"metric":{"kind":"sg","system":"0412","id":%q},"values":[[1,"%g"]]}`, id, v))
			}
		case strings.Contains(q, "avg_over_time(sanset_powermax_storage_group_write_response_time[15m]"):
			res = []string{row("0412", "SG_A", 12), row("0412", "SG_B", 8), row("0412", "SG_C", 3), row("0412", "SG_D", 6)}
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, strings.Join(res, ","))
	}))
	defer vm.Close()
	s := &Server{Snaps: &Snapshots{}, Metrics: &VMClient{URL: vm.URL}}
	ins, err := s.loadInsights(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, o := range ins.offAll {
		got = append(got, fmt.Sprintf("%s:%v", o.ID, o.NoNormal))
	}
	sort.Strings(got)
	if strings.Join(got, ",") != "SG_B:true,SG_D:false" {
		t.Errorf("insights off normal %v, want SG_B (no normal yet) and SG_D", got)
	}
	norms, err := s.groupNormals(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var home []string
	for k, now := range map[string]float64{"0412/SG_A": 12, "0412/SG_B": 8, "0412/SG_C": 3, "0412/SG_D": 6} {
		b, ok := norms[k]
		if slowRule(now, b, ok) {
			home = append(home, k)
		}
	}
	sort.Strings(home)
	if strings.Join(home, ",") != "0412/SG_B,0412/SG_D" {
		t.Errorf("home slow groups %v", home)
	}
}

// A tiny normal does not make a huge ratio: ratios divide by at least ratioFloorMs.
func TestNormRatioFloor(t *testing.T) {
	for _, c := range []struct{ now, norm, want float64 }{
		{8.6, 0.08, 17.2}, // PowerFlex volume with a 0.08 ms normal: ×17, not ×107
		{6, 1, 6},
		{3, 0, 6},
	} {
		if got := normRatio(c.now, c.norm); got != c.want {
			t.Errorf("normRatio(%v, %v) = %v, want %v", c.now, c.norm, got, c.want)
		}
	}
}
