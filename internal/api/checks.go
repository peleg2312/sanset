package api

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// SetCheckIgnores replaces the accepted health check findings (Settings or config reload).
// Each change bumps a generation, so cached check summaries built with the
// old rules are no longer served.
func (s *Server) SetCheckIgnores(rules []config.CheckIgnore) {
	s.srcMu.Lock()
	s.CheckIgnores = rules
	s.checkGen++
	s.srcMu.Unlock()
	s.healthCache.reset() // accepted findings no longer deduct
}

func (s *Server) checkIgnores() []config.CheckIgnore {
	rules, _ := s.checkIgnoresGen()
	return rules
}

// checkIgnoresGen returns the rules and their generation, read together.
func (s *Server) checkIgnoresGen() ([]config.CheckIgnore, uint64) {
	s.srcMu.Lock()
	defer s.srcMu.Unlock()
	return s.CheckIgnores, s.checkGen
}

// findings returns one check's findings (every check's for ""), read once
// per snapshot: a snapshot never changes, and paging and filtering a check
// with thousands of findings should not read them all again per page.
func (s *Server) findings(t *topology.Snapshot, id string) ([]topology.Finding, error) {
	return s.findCache.get(t, id, func() ([]topology.Finding, error) {
		// not the request's context: other requests may be waiting on this load
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		f, err := t.Findings(ctx, id)
		if f == nil && err == nil {
			f = []topology.Finding{}
		}
		return f, err
	})
}

// ignoredBy returns the rule that hides a finding, if any.
func ignoredBy(rules []config.CheckIgnore, f topology.Finding) *config.CheckIgnore {
	for i, r := range rules {
		if r.Check != f.Check && r.Check != "*" {
			continue
		}
		if r.Object == f.Object {
			return &rules[i]
		}
		// path.Match treats / as a separator; objects are vc/host names, so match on a / free copy.
		if ok, _ := path.Match(strings.ReplaceAll(r.Object, "/", "\x00"), strings.ReplaceAll(f.Object, "/", "\x00")); ok {
			return &rules[i]
		}
	}
	return nil
}

type checkRow struct {
	topology.CheckResult
	Open    int // findings not ignored
	Ignored int
}

type checksResp struct {
	Checks           []checkRow
	Open, Ignored    int
	Failing, Passing int // checks with / without open findings (of those that ran)
	NotRun           int
	BuiltAt          string
}

// checks lists every SAN health check with its open and ignored findings.
// The answer is built once per snapshot and set of ignore rules.
func (s *Server) checks(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	rules, gen := s.checkIgnoresGen()
	return s.checksCache.get(t, fmt.Sprint(gen), func() (*checksResp, error) {
		// not the request's context: other requests may be waiting on this load
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return loadChecks(ctx, t, rules)
	})
}

func loadChecks(ctx context.Context, t *topology.Snapshot, rules []config.CheckIgnore) (*checksResp, error) {
	res, err := t.CheckResults(ctx)
	if err != nil {
		return nil, err
	}
	all, err := t.Findings(ctx, "")
	if err != nil {
		return nil, err
	}
	open := map[string]int{}
	ign := map[string]int{}
	newest := map[string]string{}
	for _, f := range all {
		if ignoredBy(rules, f) != nil {
			ign[f.Check]++
			continue
		}
		open[f.Check]++
		if f.FirstSeen > newest[f.Check] {
			newest[f.Check] = f.FirstSeen
		}
	}
	out := &checksResp{}
	for _, c := range res {
		row := checkRow{CheckResult: c, Open: open[c.ID], Ignored: ign[c.ID]}
		row.Newest = newest[c.ID]
		out.Checks = append(out.Checks, row)
		out.Open += row.Open
		out.Ignored += row.Ignored
		switch {
		case !c.Ran:
			out.NotRun++
		case row.Open > 0:
			out.Failing++
		default:
			out.Passing++
		}
	}
	if sum, err := t.Summary(ctx); err == nil {
		out.BuiltAt = sum.BuiltAt
	}
	return out, nil
}

type findingRow struct {
	topology.Finding
	Ignored *config.CheckIgnore `json:",omitempty"`
}

// checkFindings pages one check's findings: ?ignored=1 lists the ignored ones instead, ?q= filters.
func (s *Server) checkFindings(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	id := r.PathValue("id")
	known := false
	for _, c := range topology.Checks {
		known = known || c.ID == id
	}
	if !known {
		return nil, httpErr{http.StatusNotFound, errUnknownCheck(id)}
	}
	all, err := s.findings(t, id)
	if err != nil {
		return nil, err
	}
	wantIgnored := r.URL.Query().Get("ignored") == "1"
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	rules := s.checkIgnores()
	var rows []findingRow
	for _, f := range all {
		ig := ignoredBy(rules, f)
		if (ig != nil) != wantIgnored {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(f.Object+" "+f.Detail), q) {
			continue
		}
		rows = append(rows, findingRow{f, ig})
	}
	p := page(r)
	total := len(rows)
	lo := min(p.Offset, total)
	hi := min(lo+p.Limit, total)
	return list(rows[lo:hi], total), nil
}

type errUnknownCheck string

func (e errUnknownCheck) Error() string { return "no check named " + string(e) }
