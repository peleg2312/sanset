package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// poolSource says where one platform's pool capacity lives in VictoriaMetrics.
type poolSource struct {
	Platform, Used, Total, Subscribed string
	By                                [2]string // array label, pool label
}

// capacitySources: PowerMax SRPs from the Unisphere collector, PowerFlex
// storage pools from the PowerFlex collector, ONTAP aggregates from Harvest.
var capacitySources = []poolSource{
	{"powermax", "sanset_powermax_srp_used_bytes", "sanset_powermax_srp_capacity_bytes", "sanset_powermax_srp_subscribed_bytes", [2]string{"array", "srp"}},
	{"powerflex", "sanset_powerflex_pool_used_bytes", "sanset_powerflex_pool_capacity_bytes", "", [2]string{"system", "pool"}},
	{"ontap", "aggr_space_used", "aggr_space_total", "", [2]string{"cluster", "aggr"}},
}

// Pool is one row of the Capacity page.
type Pool struct {
	Platform, Array, Name string
	Used, Total           float64
	Subscribed            float64 // 0 = unknown
	GrowthPerDay          float64 // bytes/day, least squares over the window
	DaysLeft              *float64
	DaysLow, DaysHigh     *float64     // 95% band of the slope
	History               [][2]float64 // [unix day, used bytes], one point per day
}

type capacityResp struct {
	Window string
	Pools  []Pool
	Errors []string // platforms whose query failed; the rest still answer
}

type capCache struct {
	mu       sync.Mutex
	at       map[string]time.Time
	resp     map[string]*capacityResp
	inflight map[string]*capCall
}

type capCall struct {
	done chan struct{}
	resp *capacityResp
	err  error
}

// get returns the cached answer for win, or runs load once for all callers.
func (c *capCache) get(win string, load func() (*capacityResp, error)) (*capacityResp, error) {
	c.mu.Lock()
	if c.resp == nil {
		c.resp, c.at, c.inflight = map[string]*capacityResp{}, map[string]time.Time{}, map[string]*capCall{}
	}
	if v, ok := c.resp[win]; ok && time.Since(c.at[win]) < time.Minute {
		c.mu.Unlock()
		return v, nil
	}
	if call, ok := c.inflight[win]; ok {
		c.mu.Unlock()
		<-call.done
		return call.resp, call.err
	}
	call := &capCall{done: make(chan struct{})}
	c.inflight[win] = call
	c.mu.Unlock()

	call.resp, call.err = load()
	c.mu.Lock()
	delete(c.inflight, win)
	if call.err == nil {
		c.resp[win], c.at[win] = call.resp, time.Now()
	}
	c.mu.Unlock()
	close(call.done)
	return call.resp, call.err
}

// capacity answers /api/capacity?window=90d. Identical requests are
// coalesced and the answer kept 60 s: the numbers move hourly at most.
func (s *Server) capacity(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	days := map[string]int{"30d": 30, "90d": 90, "180d": 180}
	win := r.URL.Query().Get("window")
	if days[win] == 0 {
		win = "90d"
	}
	v, err := s.capCache.get(win, func() (*capacityResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		resp := s.loadCapacity(ctx, win, days[win], time.Now())
		if len(resp.Errors) == len(capacitySources) {
			return nil, errors.New(strings.Join(resp.Errors, "; "))
		}
		return resp, nil
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, v)
}

func (s *Server) loadCapacity(ctx context.Context, win string, days int, now time.Time) *capacityResp {
	resp := &capacityResp{Window: win, Pools: []Pool{}}
	end := now.Truncate(24 * time.Hour).Add(24 * time.Hour)
	start := end.Add(-time.Duration(days) * 24 * time.Hour)
	for _, src := range capacitySources {
		pools, err := s.platformPools(ctx, src, start, end)
		if err != nil {
			resp.Errors = append(resp.Errors, fmt.Sprintf("%s: %v", src.Platform, err))
			continue
		}
		resp.Pools = append(resp.Pools, pools...)
	}
	sort.SliceStable(resp.Pools, func(i, j int) bool {
		a, b := resp.Pools[i].DaysLeft, resp.Pools[j].DaysLeft
		switch {
		case a != nil && b != nil:
			return *a < *b
		case a != nil || b != nil:
			return a != nil
		}
		return resp.Pools[i].Used/max(resp.Pools[i].Total, 1) > resp.Pools[j].Used/max(resp.Pools[j].Total, 1)
	})
	return resp
}

// platformPools reads one platform: daily max of used, total and subscribed.
func (s *Server) platformPools(ctx context.Context, src poolSource, start, end time.Time) ([]Pool, error) {
	by := src.By[0] + ", " + src.By[1]
	q := func(m string) string { return fmt.Sprintf("max by (%s) (max_over_time(%s[1d]))", by, m) }
	day := 24 * time.Hour
	key := func(l map[string]string) string { return l[src.By[0]] + "\x00" + l[src.By[1]] }
	used, err := s.Metrics.QueryRange(ctx, q(src.Used), start, end, day)
	if err != nil {
		return nil, err
	}
	last := func(m string) (map[string]float64, error) {
		out := map[string]float64{}
		if m == "" {
			return out, nil
		}
		ser, err := s.Metrics.QueryRange(ctx, q(m), end.Add(-2*day), end, day)
		if err != nil {
			return nil, err
		}
		for _, x := range ser {
			if n := len(x.Points); n > 0 {
				out[key(x.Labels)] = x.Points[n-1][1]
			}
		}
		return out, nil
	}
	total, err := last(src.Total)
	if err != nil {
		return nil, err
	}
	sub, err := last(src.Subscribed)
	if err != nil {
		return nil, err
	}
	var out []Pool
	for _, x := range used {
		n := len(x.Points)
		if n == 0 {
			continue
		}
		p := Pool{Platform: src.Platform, Array: x.Labels[src.By[0]], Name: x.Labels[src.By[1]],
			Used: x.Points[n-1][1], Total: total[key(x.Labels)], Subscribed: sub[key(x.Labels)], History: x.Points}
		forecast(&p)
		out = append(out, p)
	}
	return out, nil
}

// forecast fits a straight line to the daily used points and says when the
// pool is full. With fewer than 7 days of history, or no growth, there is no
// date. The band uses the slope's 95% interval.
func forecast(p *Pool) {
	n := float64(len(p.History))
	if n < 7 || p.Total <= 0 {
		return
	}
	var sx, sy, sxx, sxy float64
	for _, pt := range p.History {
		x := pt[0] / 86400
		sx, sy, sxx, sxy = sx+x, sy+pt[1], sxx+x*x, sxy+x*pt[1]
	}
	den := n*sxx - sx*sx
	if den == 0 {
		return
	}
	slope := (n*sxy - sx*sy) / den // bytes per day
	icept := (sy - slope*sx) / n
	var sse float64
	for _, pt := range p.History {
		e := pt[1] - (icept + slope*pt[0]/86400)
		sse += e * e
	}
	se := math.Sqrt(sse/(n-2)) / math.Sqrt(sxx-sx*sx/n)
	p.GrowthPerDay = slope
	free := p.Total - p.Used
	daysAt := func(s float64) *float64 {
		if s <= 0 {
			return nil
		}
		d := math.Max(free/s, 0)
		return &d
	}
	if slope <= 0 {
		return
	}
	p.DaysLeft = daysAt(slope)
	p.DaysLow = daysAt(slope + 1.96*se)  // faster growth, sooner
	p.DaysHigh = daysAt(slope - 1.96*se) // slower growth; nil = may never fill
}
