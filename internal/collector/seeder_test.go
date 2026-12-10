package collector

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

func TestSeederAsksOnceAndRetriesAfterAFailure(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": []any{
			map[string]any{"metric": map[string]string{}, "values": [][2]any{{1.0, "1765368000"}}}}}})
	}))
	defer srv.Close()
	c := &Collector{cfg: &config.Config{}}
	c.cfg.Collector.VMAuthURL = srv.URL
	var got []time.Time
	seed := c.seeder(config.Source{Type: config.TypeAria, Name: "aria1"}, func(m map[string]time.Time) { got = append(got, m[""]) }, "")
	now := time.Unix(1765368600, 0)
	for range 4 {
		seed(context.Background(), now)
	}
	if len(got) != 1 || got[0].Unix() != 1765368000 {
		t.Errorf("seeded %v, want once with the stored time", got)
	}
	if calls.Load() != 2 {
		t.Errorf("%d queries, want 2 (one failed, one answered, none after)", calls.Load())
	}
	// No metrics URL: nothing asked, nothing seeded.
	c.cfg.Collector.VMAuthURL = ""
	c.seeder(config.Source{Type: config.TypeAria, Name: "x"}, func(map[string]time.Time) { t.Error("seeded") }, "")(context.Background(), now)
}
