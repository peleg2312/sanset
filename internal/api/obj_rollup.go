package api

// Object verdicts that roll up what other pages already worked out (UX
// audit WP4): a PowerFlex system's page says what its array page's health
// says (F82), a vSphere cluster's page says what Failure pairs says about
// it (F16). Both answers are computed once per snapshot and cached; an
// object page waits a few seconds for a cold one, then says it is not ready.

import (
	"context"
	"fmt"
	"time"

	"github.com/peleg2312/sanset/internal/logx"
	"github.com/peleg2312/sanset/internal/topology"
)

// rollupWait is how long an object page waits for a cold health or
// failure-pair answer before it shows without it.
const rollupWait = 8 * time.Second

// waitFor runs load, and returns its answer when it comes within d (or
// ctx ends first: ok false). load keeps running after that and fills its cache.
func waitFor[T any](ctx context.Context, d time.Duration, load func() (T, error)) (T, bool) {
	type res struct {
		v   T
		err error
	}
	ch := make(chan res, 1)
	go func() {
		v, err := load()
		ch <- res{v, err}
	}()
	var zero T
	select {
	case r := <-ch:
		return r.v, r.err == nil
	case <-time.After(d):
	case <-ctx.Done():
	}
	return zero, false
}

// objHealthLines are an array's health score deductions (the "Why" of its
// array page, healthscore.go) as problem lines: crit and warn ones, worst
// first. kind is the health kind (hkPowerFlex...). ready false when the
// scores were not ready in time.
func (s *Server) objHealthLines(ctx context.Context, t *topology.Snapshot, kind, name string) (lines []ObjLine, score *HealthScore, ready bool) {
	set, ok := waitFor(ctx, rollupWait, func() (*healthSet, error) { return s.health(t) })
	if !ok || set == nil {
		return nil, nil, false
	}
	hs := set.by[hkey(kind, name)]
	if hs == nil {
		return nil, nil, true
	}
	for _, d := range hs.Deductions {
		if d.Severity != "crit" && d.Severity != "warn" {
			continue
		}
		l := ObjLine{Tone: d.Severity, Text: d.Title}
		if d.Detail != "" {
			l.Text += ": " + d.Detail
		}
		if d.Link != "" {
			l.Href, l.LinkText = d.Link, "Open"
		}
		lines = append(lines, l)
	}
	return lines, hs, true
}

// objPrefetchHealth starts the health scores loading (when they are not
// cached), so a page that shows them (objHealthLines) waits for them beside
// its own reads instead of after them.
func (s *Server) objPrefetchHealth(t *topology.Snapshot) {
	if s.Metrics == nil {
		return
	}
	go func() {
		defer logx.Recover("obj:health")
		_, _ = s.health(t)
	}()
}

// objPrefetchPairs is objPrefetchHealth for the failure-pair sweep (clusterPairLines).
func (s *Server) objPrefetchPairs(t *topology.Snapshot) {
	go func() {
		defer logx.Recover("obj:pairs")
		_, _ = s.pairSweep(t)
	}()
}

// healthFact is "70 · poor" for the About tab, from the same score as the array page.
func healthFact(hs *HealthScore, href string) ObjFact {
	return ObjFact{Label: "Health", Value: fmt.Sprintf("%d · %s", hs.Score, hs.Color), Href: href,
		Title: "The same score and reasons as its page under Arrays"}
}

// clusterPairLines are a vSphere cluster's failure-pair answer (Failure
// pairs page, impact_pairs.go): hosts one failure from losing storage now,
// with the commonest single points, and hosts two failures away.
func (s *Server) clusterPairLines(ctx context.Context, t *topology.Snapshot, vc, cl string) ([]ObjLine, bool) {
	sw, ok := waitFor(ctx, rollupWait, func() (*topology.PairSweep, error) { return s.pairSweep(t) })
	if !ok || sw == nil {
		return nil, false
	}
	href := "/failure-pairs"
	for _, c := range sw.Clusters {
		if c.VC != vc || c.Cluster != cl {
			continue
		}
		var out []ObjLine
		if c.OneAwayHosts > 0 {
			l := ObjLine{Tone: "warn", Href: href, LinkText: "Failure pairs",
				Text: fmt.Sprintf("%s one failure from losing storage (%d VMs)", nWord(c.OneAwayHosts, "host"), c.OneAwayVMs)}
			if len(c.Singles) > 0 {
				var names []string
				for i, e := range c.Singles {
					if i >= 3 {
						break
					}
					names = append(names, orStr(e.Label, e.Value))
				}
				l.Text += ": single point " + joinAnd(names)
			}
			out = append(out, l)
		}
		if c.TwoAwayHosts > 0 {
			l := ObjLine{Tone: "info", Href: href, LinkText: "Failure pairs",
				Text: fmt.Sprintf("%s two failures from losing storage (%d VMs)", nWord(c.TwoAwayHosts, "host"), c.TwoAwayVMs)}
			if len(c.WorstPair) == 2 {
				l.Text += fmt.Sprintf("; the worst pair, %s + %s, cuts %d VMs", orStr(c.WorstPair[0].Label, c.WorstPair[0].Value), orStr(c.WorstPair[1].Label, c.WorstPair[1].Value), c.WorstPairVMs)
			}
			out = append(out, l)
		}
		return out, true
	}
	return nil, true
}

// joinAnd is "a", "a and b", "a, b and c".
func joinAnd(xs []string) string {
	switch len(xs) {
	case 0:
		return ""
	case 1:
		return xs[0]
	}
	out := xs[0]
	for _, x := range xs[1 : len(xs)-1] {
		out += ", " + x
	}
	return out + " and " + xs[len(xs)-1]
}
