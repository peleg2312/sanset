package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
)

// When VictoriaMetrics does not answer, the VM verdict says so instead of
// blaming Aria ("No latency from Aria for this VM yet"); an empty answer
// still means Aria sent nothing.
func TestDiagnosisMetricsDown(t *testing.T) {
	for _, tc := range []struct {
		name  string
		vm    http.HandlerFunc
		title string
	}{
		{"database down", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}, "The metrics database did not answer"},
		{"no samples", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
		}, "No latency from Aria for this VM yet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vm := httptest.NewServer(tc.vm)
			defer vm.Close()
			snaps := &Snapshots{}
			if err := snaps.LoadFile(fixtureDB(t)); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(snaps.Close)
			srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, Sources: SourceList([]config.Source{{Name: "aria-1", Type: config.TypeAria}})}
			var d Diagnosis
			if code := get(t, srv.Handler(), "/api/vms/vc-a/db01/diagnosis", &d); code != 200 {
				t.Fatalf("diagnosis %d", code)
			}
			if d.Verdict.State != "nodata" || !strings.HasPrefix(d.Verdict.Title, tc.title) {
				t.Errorf("verdict %+v, want %q", d.Verdict, tc.title)
			}
		})
	}
}
