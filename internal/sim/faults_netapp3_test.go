package sim

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/ontap"
)

// ontap-perf-stopped drops ntap-02's perf series but keeps its labels;
// ontap-cluster-gone makes ntap-03's exporter answer 503 HTML.
func TestNetApp3FaultModes(t *testing.T) {
	sc := Small
	sc.ONTAPClusters = 3
	clean := New(sc, 1)
	if b := harvestBody(t, clean, 1); !strings.Contains(b, "\nlun_total_ops{") {
		t.Fatal("clean ntap-02 serves no lun_total_ops")
	}
	e := New(sc, 1)
	if err := e.SetFaults(FaultONTAPPerfStopped); err != nil {
		t.Fatal(err)
	}
	b := harvestBody(t, e, 1)
	if strings.Contains(b, "lun_total_ops{") || strings.Contains(b, "lun_avg_write_latency{") || !strings.Contains(b, "lun_labels{") {
		t.Errorf("ntap-02 with perf stopped still serves perf or lost labels")
	}
	if !strings.Contains(harvestBody(t, e, 0), "lun_total_ops{") {
		t.Errorf("ntap-01 lost its perf too")
	}

	g := New(sc, 1)
	if err := g.SetFaults(FaultONTAPClusterGone); err != nil {
		t.Fatal(err)
	}
	old := ONTAPGoneAfter
	defer func() { ONTAPGoneAfter = old }()
	if rec := serve(g, 2); rec.Code != 200 {
		t.Fatalf("before: %d", rec.Code)
	}
	ONTAPGoneAfter = -time.Second
	if rec := serve(g, 2); rec.Code != 503 || !strings.Contains(rec.Body.String(), "<html>") {
		t.Errorf("after: %d %q", rec.Code, rec.Body.String())
	}
	if rec := serve(g, 0); rec.Code != 200 {
		t.Errorf("ntap-01 went down too: %d", rec.Code)
	}
}

func serve(e *Estate, idx int) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.Harvest(idx).ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	return rec
}

// TestNetApp3EndToEnd: both exporters parsed like the collector's scrape
// and read like the hourly inventory: with ontap-perf-stopped, ntap-02 is
// named as listed-but-not-measured (problems, probe, its Sources row);
// ntap-01 stays clean.
func TestNetApp3EndToEnd(t *testing.T) {
	e := New(Small, 1)
	if err := e.SetFaults(FaultONTAPPerfStopped); err != nil {
		t.Fatal(err)
	}
	var all []metrics.Sample
	for idx := 0; idx < 2; idx++ {
		s, err := metrics.ParseExposition(strings.NewReader(harvestBody(t, e, idx)), time.Unix(0, 0), nil)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, s...)
	}
	inv, err := ontap.FromHarvest(context.Background(), exportVM{all}, time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(inv.Read.NoPerf, ",") != "ntap-02" {
		t.Fatalf("no perf %v (%+v)", inv.Read.NoPerf, inv.Read)
	}
	st := map[string]ontap.ClusterStatus{}
	for _, c := range inv.Status(nil, time.Unix(0, 0)) {
		st[c.Cluster] = c
	}
	if strings.Contains(st["ntap-01"].Note, "no LUN performance") || st["ntap-01"].Objects == 0 || !strings.Contains(st["ntap-02"].Note, "no LUN performance") || st["ntap-02"].Down {
		t.Errorf("status %+v", st)
	}
}
