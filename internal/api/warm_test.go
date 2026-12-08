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

// One warm pass asks every warm path once, through the unguarded routes,
// and a phase starts only when the one before it has ended.
func TestWarmOnce(t *testing.T) {
	var mu sync.Mutex
	var got []string
	s := &Server{inner: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.URL.RequestURI())
		mu.Unlock()
	})}
	s.warmOnce(context.Background())
	if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(warmPaths))) {
		t.Errorf("asked %v, want %v", got, warmPaths)
	}
	phase := map[string]int{}
	for i, ph := range warmPhases {
		for _, p := range ph {
			phase[p] = i
		}
	}
	for i := 1; i < len(got); i++ {
		if phase[got[i]] < phase[got[i-1]] {
			t.Errorf("%s (phase %d) after %s (phase %d)", got[i], phase[got[i]], got[i-1], phase[got[i-1]])
		}
	}
	// Every warm path is a real route, and asked once.
	s2 := &Server{Snaps: &Snapshots{}}
	s2.Handler()
	seen := map[string]bool{}
	for _, p := range warmPaths {
		if seen[p] {
			t.Errorf("%s: twice", p)
		}
		seen[p] = true
		r, _ := http.NewRequest(http.MethodGet, p, nil)
		if _, pat := s2.inner.(*http.ServeMux).Handler(r); pat == "" || pat == "GET /" {
			t.Errorf("%s: no route", p)
		}
	}
}

// A warm pass runs at most WarmParallel paths at once.
func TestWarmParallel(t *testing.T) {
	var mu sync.Mutex
	cur, peak := 0, 0
	s := &Server{WarmParallel: 2, inner: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cur++
		peak = max(peak, cur)
		mu.Unlock()
		time.Sleep(2 * time.Millisecond)
		mu.Lock()
		cur--
		mu.Unlock()
	})}
	s.warmOnce(context.Background())
	if peak != 2 {
		t.Errorf("peak %d at once, want 2", peak)
	}
}

// A warm pass refreshes: a stale answer is served at once and reloaded in
// the background, and the pass waits for that reload, so when it ends the
// cache holds the new answer.
func TestWarmWaitsForRefresh(t *testing.T) {
	var c cache[int]
	n := 0
	load := func() (int, error) { n++; time.Sleep(20 * time.Millisecond); return n, nil }
	if v, _ := c.get("k", load); v != 1 {
		t.Fatalf("first load %d", v)
	}
	c.mu.Lock()
	c.at["k"] = time.Now().Add(-2 * cacheTTL) // stale, still served
	c.mu.Unlock()
	s := &Server{inner: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/summary" {
			if v, _ := c.get("k", load); v != 1 {
				t.Errorf("stale answer %d, want 1", v)
			}
		}
	})}
	s.warmOnce(context.Background())
	c.mu.Lock()
	v, age := c.val["k"], time.Since(c.at["k"])
	c.mu.Unlock()
	if v != 2 || age >= cacheTTL {
		t.Errorf("after the pass: %d, %v old; want the reloaded 2, fresh", v, age)
	}
}
