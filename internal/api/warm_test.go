package api

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestNextWarm(t *testing.T) {
	base := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	tests := []struct{ now, want time.Duration }{
		{0, 90 * time.Second},
		{90 * time.Second, 6*time.Minute + 30*time.Second},
		{4 * time.Minute, 6*time.Minute + 30*time.Second},
	}
	for _, tt := range tests {
		if got := nextWarm(base.Add(tt.now)); !got.Equal(base.Add(tt.want)) {
			t.Errorf("at +%v: %v, want +%v", tt.now, got.Sub(base), tt.want)
		}
	}
}

// One warm pass asks every heavy route once, through the unguarded routes.
func TestWarmOnce(t *testing.T) {
	var mu sync.Mutex
	var got []string
	s := &Server{inner: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.URL.RequestURI())
		mu.Unlock()
	})}
	s.warmOnce(context.Background())
	if !slices.Equal(got, warmPaths) {
		t.Errorf("asked %v, want %v", got, warmPaths)
	}
	// Every warm path is a real route.
	s2 := &Server{Snaps: &Snapshots{}}
	s2.Handler()
	for _, p := range warmPaths {
		r, _ := http.NewRequest(http.MethodGet, p, nil)
		if _, pat := s2.inner.(*http.ServeMux).Handler(r); pat == "" || pat == "GET /" {
			t.Errorf("%s: no route", p)
		}
	}
}
