package metrics

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A process runs at most MaxConcurrent queries at once to one
// VictoriaMetrics, however many callers ask.
func TestQueryConcurrencyCap(t *testing.T) {
	var cur, peak atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := cur.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(20 * time.Millisecond)
		cur.Add(-1)
		w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
	}))
	defer srv.Close()
	c := &VMClient{URL: srv.URL, MaxConcurrent: ExternalMaxConcurrentQueries}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.QueryRange(context.Background(), "up", time.Now(), time.Now(), time.Minute); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if p := peak.Load(); p > ExternalMaxConcurrentQueries || p < 2 {
		t.Fatalf("peak %d queries at once, want 2..%d", p, ExternalMaxConcurrentQueries)
	}
}

func TestQueryBusyAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	c := &VMClient{URL: srv.URL}
	if _, err := c.QueryRange(context.Background(), "up", time.Now(), time.Now(), time.Minute); err == nil {
		t.Fatal("want a busy error")
	}
}
