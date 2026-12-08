package unisphere

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestCategoryMetricTypeAll(t *testing.T) {
	tests := []struct {
		name      string
		refuseAll bool // older Unisphere: 400 on metric_type
		filters   []string
		wantCalls int32 // over two reads
		wantAlloc bool
	}{
		{"10.1+ returns non-KPI metrics", false, nil, 2, true},
		{"with filter", false, []string{"time_range eq 24"}, 2, true},
		{"400 on metric_type: retried and remembered", true, []string{"time_range eq 24"}, 3, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SANSET_TEST_U4P_PW", "pw")
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				q := r.URL.Query()
				if f := q.Get("filter"); len(tc.filters) > 0 && f != tc.filters[0] {
					t.Errorf("filter %q lost", f)
				}
				all := q.Get("metric_type") == "All"
				if all && tc.refuseAll {
					http.Error(w, `{"message":"unknown parameter metric_type"}`, http.StatusBadRequest)
					return
				}
				m := `{"Timestamp":1765087200000,"HostIOs":10`
				if all {
					m += `,"AllocatedCapacity":5.5`
				}
				w.Write([]byte(`{"id":"StorageGroup","metric_instances":[{"id":"SG1","metrics":[` + m + `}]}]}`))
			}))
			defer srv.Close()
			c, err := New(testSource(srv.URL), nil)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				m, err := c.CategoryFiltered(context.Background(), "000197900001", "StorageGroup", tc.filters)
				if err != nil {
					t.Fatal(err)
				}
				if len(m.MetricInstances) != 1 {
					t.Fatalf("instances %d", len(m.MetricInstances))
				}
				_, alloc := m.MetricInstances[0].Metrics[0]["AllocatedCapacity"]
				if alloc != tc.wantAlloc {
					t.Errorf("AllocatedCapacity present %v, want %v", alloc, tc.wantAlloc)
				}
			}
			if calls.Load() != tc.wantCalls {
				t.Errorf("calls %d, want %d", calls.Load(), tc.wantCalls)
			}
		})
	}
}
