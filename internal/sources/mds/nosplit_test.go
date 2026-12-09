package mds

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// A switch SANset cannot reach (connection refused, certificate not
// trusted, sign-in refused) gets its hourly call once per cycle, not again
// command by command; a slow or refusing switch is still split.
func TestUnreachableNotSplit(t *testing.T) {
	var hits atomic.Int64
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer tlsSrv.Close()
	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "Authorization Required", http.StatusUnauthorized)
	}))
	defer authSrv.Close()
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := "https://" + l.Addr().String()
	l.Close()
	for _, tc := range []struct {
		name, url string
		maxHits   int64
	}{
		{"connection refused", closed, 0},
		{"certificate not trusted", tlsSrv.URL, 0},
		{"sign-in refused", authSrv.URL, 1},
	} {
		hits.Store(0)
		src := testSource(t, tc.url)
		src.Budget.MaxCallsPerSecond = 1000
		c, _ := New(src, nil)
		col := NewCollector(c, t.TempDir())
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		_, err := col.Cycle(ctx, time.Now())
		cancel()
		if err == nil || !unreachable(err) {
			t.Errorf("%s: err %v not seen as unreachable", tc.name, err)
		}
		if hits.Load() > tc.maxHits {
			t.Errorf("%s: %d requests reached the switch, want at most %d", tc.name, hits.Load(), tc.maxHits)
		}
	}
	if unreachable(context.DeadlineExceeded) {
		t.Error("a timeout must still split")
	}
}
