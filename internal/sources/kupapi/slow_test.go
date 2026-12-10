package kupapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// An export that is built before it is sent can take longer than the first
// byte wait. The wait is the cycle deadline (not a fixed 5 minutes), and a
// call that timed out waiting is not sent again in the same cycle: it would
// start the same build twice and double the load on the slow server.
func TestKupSlowAnswerWaitsDeadlineAndIsNotRetried(t *testing.T) {
	for _, tc := range []struct {
		name     string
		delay    time.Duration
		interval string
		wantHits int32
		wantErr  bool
	}{
		{"slower than the deadline: asked once", 3 * time.Second, "1s", 1, true},
		{"slower than the old fixed wait but inside the deadline: answered", 700 * time.Millisecond, "5s", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				select {
				case <-time.After(tc.delay):
				case <-r.Context().Done():
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"vc-1":{"esx-1":{"cluster":"c"}}}`))
			}))
			defer srv.Close()
			src := source(t, srv.URL, "good")
			src.Interval.Duration, _ = time.ParseDuration(tc.interval)
			src.Budget.MaxCallsPerSecond = 100
			src.InsecureSkipVerify = true
			if got, want := headerWait(src), src.Interval.Duration*6/10; got != want {
				t.Fatalf("header wait %s, want the deadline %s", got, want)
			}
			cl, err := New(src, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = cl.Fetch(context.Background(), "esx")
			if (err != nil) != tc.wantErr {
				t.Fatalf("err %v, want error %v", err, tc.wantErr)
			}
			if got := hits.Load(); got != tc.wantHits {
				t.Errorf("server asked %d times, want %d", got, tc.wantHits)
			}
		})
	}
}
