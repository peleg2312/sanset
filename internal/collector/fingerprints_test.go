package collector

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/fingerprint"
	"github.com/peleg2312/sanset/internal/metrics"
)

// fpVM: one storage group at 1,000 IOPS, 40% writes, every hour.
type fpVM struct {
	mu sync.Mutex
	n  int
}

func (f *fpVM) QueryRange(_ context.Context, q string, start, end time.Time, step time.Duration) ([]metrics.Series, error) {
	f.mu.Lock()
	f.n++
	f.mu.Unlock()
	if !strings.Contains(q, "storage_group_host_") {
		return nil, nil
	}
	v := 600.0
	if strings.Contains(q, "host_writes") {
		v = 400
	}
	s := metrics.Series{Labels: map[string]string{"array": "000197900001", "id": "SG_A"}}
	for t := start; !t.After(end); t = t.Add(step) {
		s.Points = append(s.Points, [2]float64{float64(t.Unix()), v})
	}
	return []metrics.Series{s}, nil
}

// The job fills the history, runs once an hour, saves the history beside
// the topology, and the handler serves the report.
func TestFingerprintJob(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{}
	cfg.Collector.InventoryDir = dir
	cfg.Collector.Fingerprints.Kinds = []string{"sg"}
	c := &Collector{cfg: cfg, sink: &memSink{}, lv: metrics.NewLastValues(time.Hour)}
	f := &fpVM{}
	job := c.fingerprintJob(&metrics.VMClient{Direct: f})
	t0 := time.Date(2026, 12, 8, 14, 6, 0, 0, time.UTC)
	if err := job(context.Background(), t0); err != nil {
		t.Fatal(err)
	}
	rep := c.fpEngine().Report()
	if rep == nil || rep.Objects != 1 || rep.Learning != 1 || rep.NoData != 0 {
		t.Fatalf("report %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(dir, "fingerprints.store")); err != nil {
		t.Fatal(err)
	}
	// 15 minutes later, same hour: an older week is read, no second analysis.
	if err := job(context.Background(), t0.Add(15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if c.fpEngine().Report().At != rep.At {
		t.Errorf("same hour: report at %v", c.fpEngine().Report().At)
	}
	srv := httptest.NewServer(c.Handler())
	defer srv.Close()
	resp, err := http.Get(srv.URL + fingerprint.ReportPath)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("report: %v %v", err, resp)
	}
	resp.Body.Close()
	resp, _ = http.Get(srv.URL + fingerprint.ObjectPath + "?kind=sg&system=000197900001&id=SG_A")
	if resp.StatusCode != 200 {
		t.Errorf("object: %d", resp.StatusCode)
	}
	resp.Body.Close()
	// The rest of the 5 weeks comes a week per run.
	for i := 1; i <= 5; i++ {
		if err := job(context.Background(), t0.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if r := c.fpEngine().Report(); r.Learning != 0 || r.NoData != 0 || r.Objects != 1 {
		t.Errorf("after 6 runs: %+v", r)
	}
	// A new collector starts from the saved history: only the new hour.
	c2 := &Collector{cfg: cfg, sink: &memSink{}, lv: metrics.NewLastValues(time.Hour)}
	f2 := &fpVM{}
	if err := c2.fingerprintJob(&metrics.VMClient{Direct: f2})(context.Background(), t0.Add(6*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if f2.n > 10 { // 2 hourly reads, 8 for the new 4-hour block
		t.Errorf("restart read %d times: the saved history was not used", f2.n)
	}
}
