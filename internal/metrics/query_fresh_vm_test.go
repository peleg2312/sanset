package metrics

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestFreshAgainstVictoriaMetrics needs a VictoriaMetrics with default flags
// at SANSET_TEST_VM (e.g. http://127.0.0.1:8499): samples that land with a
// source time 10 minutes old, after a chart was asked, must show on the next
// ask. Skipped without it.
func TestFreshAgainstVictoriaMetrics(t *testing.T) {
	url := os.Getenv("SANSET_TEST_VM")
	if url == "" {
		t.Skip("SANSET_TEST_VM not set")
	}
	now := time.Now().Truncate(5 * time.Minute)
	name := fmt.Sprintf("sanset_fresh_test_%d", time.Now().UnixNano())
	put := func(from, to time.Time) {
		var b strings.Builder
		for ts := from; !ts.After(to); ts = ts.Add(5 * time.Minute) {
			fmt.Fprintf(&b, "%s{vm=\"a\"} 1 %d\n", name, ts.UnixMilli())
		}
		resp, err := http.Post(url+"/api/v1/import/prometheus", "text/plain", strings.NewReader(b.String()))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		http.Get(url + "/internal/force_flush")
		time.Sleep(5 * time.Second)
	}
	put(now.Add(-3*time.Hour), now.Add(-20*time.Minute))
	c := &VMClient{URL: url}
	q := "max(max_over_time(" + name + "[5m]))"
	ask := func() float64 {
		ser, err := c.QueryRange(context.Background(), q, now.Add(-3*time.Hour), now, 5*time.Minute)
		if err != nil || len(ser) == 0 {
			t.Fatalf("%v %v", ser, err)
		}
		return ser[0].Points[len(ser[0].Points)-1][0]
	}
	first := ask()
	put(now.Add(-15*time.Minute), now.Add(-10*time.Minute)) // late samples
	second := ask()
	if int64(second) != now.Add(-10*time.Minute).Unix() {
		t.Fatalf("newest point after the late samples: %v (first ask %v), want %v", time.Unix(int64(second), 0), time.Unix(int64(first), 0), now.Add(-10*time.Minute))
	}
	// The same with one cached query (no split): with VictoriaMetrics'
	// auto cache reset off (as in a cluster, where vmselect never sees the
	// writes), the late samples stay hidden.
	name = name + "_one"
	q = "max(max_over_time(" + name + "[5m]))"
	put(now.Add(-3*time.Hour), now.Add(-20*time.Minute))
	ser, _ := c.queryRange1(context.Background(), q, now.Add(-3*time.Hour), now, 5*time.Minute)
	put(now.Add(-15*time.Minute), now.Add(-10*time.Minute))
	ser2, _ := c.queryRange1(context.Background(), q, now.Add(-3*time.Hour), now, 5*time.Minute)
	t.Logf("one cached query: %d points, after the late samples %d points", len(ser[0].Points), len(ser2[0].Points))
}
