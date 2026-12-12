package api

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"
)

// recentURLs remembers the QoS plan settings people asked for lately (the
// browser's time zone is part of them), so the warm pass keeps those answers
// ready too, not only the defaults in warmPhases.
type recentURLs struct {
	mu sync.Mutex
	at map[string]time.Time
}

const (
	recentMax  = 8             // settings kept
	recentKeep = 6 * time.Hour // a setting nobody asked for this long is dropped
)

func (u *recentURLs) note(p string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.at == nil {
		u.at = map[string]time.Time{}
	}
	u.at[p] = time.Now()
	for len(u.at) > recentMax {
		var old string
		for k, t := range u.at {
			if old == "" || t.Before(u.at[old]) {
				old = k
			}
		}
		delete(u.at, old)
	}
}

// list is the URLs asked for within recentKeep, newest first.
func (u *recentURLs) list() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []string
	for k, t := range u.at {
		if time.Since(t) < recentKeep {
			out = append(out, k)
		} else {
			delete(u.at, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return u.at[out[i]].After(u.at[out[j]]) })
	return out
}

// WarmQoS loads the QoS limits and the default tier plan for this machine's
// time zone, as a first visit would. The browser demo calls it a little after
// its start (it has no warm pass): its one thread needs ~10 s for the 30 days
// of every VM, which a person opening the page should not wait for.
func (s *Server) WarmQoS(ctx context.Context) {
	if s.inner == nil {
		return
	}
	_, off := time.Now().Zone()
	for _, p := range []string{"/api/qos?limit=2000", fmt.Sprintf("/api/qos/plan/points?days=30&headroom=1.5&tiers=4&tzo=%d", -off/60)} {
		if ctx.Err() != nil {
			return
		}
		s.warmPath(ctx, s.inner, p)
	}
}

type warmKey struct{}

// warming says the request comes from the warm pass, not a person.
func warming(ctx context.Context) bool { v, _ := ctx.Value(warmKey{}).(bool); return v }
