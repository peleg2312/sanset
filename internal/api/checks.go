package api

import (
	"context"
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
	Open    int // findings that count: not ignored, snoozed or in maintenance
	Ignored int
	Muted   int // snoozed or in a maintenance window now
	Acked   int // open and acknowledged
}

type checksResp struct {
	Checks           []checkRow
	Open, Ignored    int
	Muted, Acked     int
	Failing, Passing int // checks with / without open findings (of those that ran)
	NotRun           int
	BuiltAt          string
}

// checks lists every SAN health check with its open and ignored findings.
// The answer is built once per snapshot and set of ignore rules.
func (s *Server) checks(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	rules := s.checkIgnores()
	now := time.Now()
	x, _ := s.triageNow()
	site, err := siteParam(w, r, t)
	if err != nil {
		return nil, err
	}
	var keep func(topology.Finding) bool
	if site != "" {
		names := nameSitesOf(r, t)
		keep = func(f topology.Finding) bool { return findingAt(f, site, names) }
	}
	resp, err := s.checksCache.get(t, s.triageSig(now)+"|"+site, func() (*checksResp, error) {
		// not the request's context: other requests may be waiting on this load
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return loadChecks(ctx, t, rules, x, now, keep)
	})
	if err != nil {
		return nil, err
	}
	resp = s.withHACheck(r.Context(), resp, now) // ONTAP HA pairs that cannot take over (hacheck.go)
	resp = s.withNAVolCheck(t, resp, now)        // NetApp LUN volumes nearly full (netapp_volfill.go)
	out := checksInArea(s.withESXPathsCheck(r.Context(), s.withDriftCheck(r.Context(), resp, now), now), r.URL.Query().Get("area"))
	if ids := r.URL.Query().Get("ids"); ids != "" { // only these checks, with their totals (counts.go)
		return checksOnly(out, ids), nil
	}
	return out, nil
}

// checksInArea keeps the checks of one area (?area=zoning, hosts, vmware, ucs,
// storage, multipath...), totals recounted; "" keeps every check.
func checksInArea(in *checksResp, area string) *checksResp {
	area = strings.ToLower(strings.TrimSpace(area))
	if area == "" {
		return in
	}
	out := &checksResp{BuiltAt: in.BuiltAt, Checks: []checkRow{}}
	for _, c := range in.Checks {
		if !strings.EqualFold(c.Area, area) {
			continue
		}
		out.Checks = append(out.Checks, c)
		out.Open += c.Open
		out.Ignored += c.Ignored
		out.Muted += c.Muted
		out.Acked += c.Acked
		switch {
		case !c.Ran:
			out.NotRun++
		case c.Open > 0:
			out.Failing++
		default:
			out.Passing++
		}
	}
	return out
}

// hasRef says a finding names ref ("host:vc/esx-01", "array:000197900486",
// "ontap:na1", "fabric:B"); "" matches every finding.
func hasRef(f topology.Finding, ref string) bool {
	if ref == "" {
		return true
	}
	for _, r := range f.Refs {
		if strings.EqualFold(r, ref) {
			return true
		}
	}
	return false
}

func loadChecks(ctx context.Context, t *topology.Snapshot, rules []config.CheckIgnore, x *triageIdx, now time.Time, keep ...func(topology.Finding) bool) (*checksResp, error) {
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
	muted := map[string]int{}
	acked := map[string]int{}
	newest := map[string]string{}
	for _, f := range all {
		if len(keep) > 0 && keep[0] != nil && !keep[0](f) {
			continue // another site's (site=)
		}
		if ignoredBy(rules, f) != nil {
			ign[f.Check]++
			continue
		}
		st := x.state(findingKey(f.Check, f.Object), findingObjects(f), now)
		if st.Muted() {
			muted[f.Check]++
			continue
		}
		if st.Acked() {
			acked[f.Check]++
		}
		open[f.Check]++
		if f.FirstSeen > newest[f.Check] {
			newest[f.Check] = f.FirstSeen
		}
	}
	out := &checksResp{}
	for _, c := range res {
		row := checkRow{CheckResult: c, Open: open[c.ID], Ignored: ign[c.ID], Muted: muted[c.ID], Acked: acked[c.ID]}
		row.Newest = newest[c.ID]
		out.Checks = append(out.Checks, row)
		out.Open += row.Open
		out.Ignored += row.Ignored
		out.Muted += row.Muted
		out.Acked += row.Acked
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
	Key     string              // triage key (POST /api/triage)
	Triage  *TriageState        `json:",omitempty"`
}

// checkFindings pages one check's findings: ?ignored=1 lists the ignored
// ones instead, ?muted=1 the snoozed and in maintenance, ?unacked=1 leaves
// acknowledged ones out, ?q= filters, ?ref= keeps the findings naming one
// object (host:vc/name, array:id, ontap:cluster, fabric:A).
func (s *Server) checkFindings(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	id := r.PathValue("id")
	if id == driftCheckID {
		return s.driftFindings(r)
	}
	if id == esxPathsCheckID {
		return s.esxPathsFindings(r)
	}
	if id == haCheckID {
		return s.haFindings(r)
	}
	if id == naVolCheckID {
		return s.naVolFindings(r, t)
	}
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
	if all, err = findingsAt(w, r, t, all); err != nil {
		return nil, err
	}
	rows := s.filterFindings(r, all)
	p := page(r)
	total := len(rows)
	lo := min(p.Offset, total)
	hi := min(lo+p.Limit, total)
	return list(rows[lo:hi], total), nil
}

// filterFindings applies the Open / Ignored / Muted views, ?unacked=1 and ?q=.
func (s *Server) filterFindings(r *http.Request, all []topology.Finding) []findingRow {
	qv := r.URL.Query()
	wantIgnored, wantMuted, unacked := qv.Get("ignored") == "1", qv.Get("muted") == "1", qv.Get("unacked") == "1"
	q := strings.ToLower(strings.TrimSpace(qv.Get("q")))
	ref := strings.TrimSpace(qv.Get("ref"))
	rules := s.checkIgnores()
	now := time.Now()
	var rows []findingRow
	for _, f := range all {
		if !hasRef(f, ref) {
			continue
		}
		ig := ignoredBy(rules, f)
		if (ig != nil) != wantIgnored {
			continue
		}
		st := s.findingTriage(f, now)
		if ig == nil && st.Muted() != wantMuted {
			continue
		}
		if unacked && st.Acked() {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(f.Object+" "+f.Detail+" "+triageText(st)), q) {
			continue
		}
		rows = append(rows, findingRow{f, ig, findingKey(f.Check, f.Object), st})
	}
	return rows
}

// triageText lets ?q= find an assignee or a note.
func triageText(st *TriageState) string {
	if st == nil {
		return ""
	}
	return st.Assignee + " " + st.Note + " " + st.AckBy
}

type errUnknownCheck string

func (e errUnknownCheck) Error() string { return "no check named " + string(e) }
