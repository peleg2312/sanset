package collector

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/api"
	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
)

// oneGroup: storage group SG_A at 2 ms in every past week, 9 ms now.
type oneGroup struct {
	mu sync.Mutex
	n  int
}

func (f *oneGroup) QueryRange(_ context.Context, q string, _, end time.Time, _ time.Duration) ([]metrics.Series, error) {
	f.mu.Lock()
	f.n++
	f.mu.Unlock()
	if !strings.Contains(q, "storage_group_write_response_time") {
		return nil, nil
	}
	v := 2.0
	switch {
	case strings.Contains(q, "stddev_over_time"):
		v = 0.2
	case !strings.Contains(q, "offset"):
		v = 9
	}
	return []metrics.Series{{Labels: map[string]string{"array": "000197900001", "id": "SG_A"}, Points: [][2]float64{{float64(end.Unix()), v}}}}, nil
}

// The anomaly job computes normals once per hour and scores every run.
func TestAnomalyJob(t *testing.T) {
	cfg := &config.Config{}
	cfg.API.Thresholds = config.DefaultThresholds
	sink := &memSink{}
	c := &Collector{cfg: cfg, sink: sink, lv: metrics.NewLastValues(time.Hour)}
	f := &oneGroup{}
	job := c.anomalyJob(&metrics.VMClient{Direct: f})
	t0 := time.Date(2026, 12, 8, 14, 0, 30, 0, time.UTC)
	if err := job(context.Background(), t0); err != nil {
		t.Fatal(err)
	}
	first := f.n
	if err := job(context.Background(), t0.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if f.n-first != 4 { // one 15-minute read per family, normals kept
		t.Fatalf("%d reads on the second run, want 4", f.n-first)
	}
	byName := map[string]int{}
	var score float64
	for _, s := range sink.s {
		byName[s.Name]++
		if s.Name == api.ScoreMetric {
			score = s.Value
		}
	}
	if byName[api.NormalMetric] != 1 || byName[api.NormalStdMetric] != 1 || byName[api.ScoreMetric] != 2 || score <= 3 {
		t.Fatalf("written %v, score %.2f", byName, score)
	}
}
