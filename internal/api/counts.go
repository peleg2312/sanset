package api

// One definition per headline count (docs/counts.md). Home's verdict, the
// header pill, "Needs you now", the menu badges and the counts other pages
// show about "how many problems" all come from countsFor: one set of rules,
// a label that says what is counted, and the page (Link) and API (API, Field)
// whose rows the number counts. TestCountsMatchTheirLists follows every API
// with the same filters and checks the totals.
//
// countsFor reads the same answers the pages read (estate, summary, sources,
// problems, expiries, incidents, checks, health scores, insights) through the
// unguarded mux, with the request's site, so it shares their caches and can
// never count a row their pages do not list.
//
// A count whose data was not read is Known false with Unread saying why: the
// UI shows "not read yet", never 0 (docs/freshness.md, docs/unread-arrays.md).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Count is one headline number.
type Count struct {
	Key     string
	N       int
	Known   bool        // false: its data was not read (N is 0, Unread says why)
	Unread  string      `json:",omitempty"`
	Label   string      // what it counts, with the number: "82 open problems in 15 issues, 12 critical"
	What    string      // the definition, one sentence (the same as docs/counts.md)
	Link    string      `json:",omitempty"` // the page that lists exactly these rows
	API     string      `json:",omitempty"` // the API behind Link; Field of its answer equals N
	Field   string      `json:",omitempty"` // "Total", "Open", "SlowTotal", or "len(Sources)"
	Crit    int         `json:",omitempty"`
	AtLeast bool        `json:",omitempty"` // N is a floor (only the worst were checked)
	Parts   []CountPart `json:",omitempty"`
	// How: how this count relates to the others with similar nouns (open
	// problems: issues, problems, root causes, incidents), one line for the
	// page that shows it (WP8 F10).
	How string `json:",omitempty"`
}

// CountPart is one piece of a count, with its own link when it has one.
type CountPart struct {
	Key, Label string
	N          int
	Link       string `json:",omitempty"`
}

// OpenRow is one row of "Needs you now": the server decides which rows there
// are; the UI draws each one (with the detail it has) and folds the rows that
// share a Group into one line.
type OpenRow struct {
	Key   string // the UI's row key: a cause key, host-side, unlisted, hba-login, single, hba-zone, src-<name>, exp-<kind>-<name>, crit-<rule>-<title>, inc-<id>
	Kind  string // cause | host | unlisted | issue | source | expiry | health | incident
	Sev   string // crit | warn
	Title string // plain text, for a row the UI has no detail for
	Link  string
	VMs   int    `json:",omitempty"`
	Group string `json:",omitempty"` // a cause kind folded into one line (three or more of it)
}

// openProblemsResp answers /api/open-problems: the rows of "Needs you now".
type openProblemsResp struct {
	Total  int // rows: the open problems
	Groups int // lines after folding: what "Needs you now" lists with Show all
	Crit   int
	Muted  int // snoozed or in maintenance: not counted
	Known  bool
	Unread string `json:",omitempty"`
	Rows   []OpenRow
}

type countsResp struct {
	Counts map[string]*Count
	Open   *openProblemsResp
	At     time.Time
}

// Count keys.
const (
	cOpen     = "open_problems"
	cSlowVMs  = "vms_slow"
	cFabric   = "fabric_setup"
	cSources  = "sources_attention"
	cIncOpen  = "incidents_open"
	cChecks   = "checks_open"
	cPoor     = "health_poor"
	cOffNorm  = "off_normal"
	cStorSlow = "storage_slow"
)

// fabricSetupChecks: the setup checks the Fabric menu badge counts. One unit
// (findings), never HBAs plus VMs.
var fabricSetupChecks = []string{"hba_not_logged_in", "hba_not_zoned", "zone_member_offline", "host_one_fabric"}

// foldKinds: cause kinds whose rows fold into one line when three or more are open (Home's groupRows).
var foldKinds = map[string]bool{"array": true, "group": true, "director": true, "writepend": true, "srdf": true, "pool": true, "aggr": true}

// countInputs are the answers the counts read. A nil field was not read.
type countInputs struct {
	present  *Present
	issues   map[string]int
	est      *Estate
	estErr   string
	src      *sourcesResp
	probs    *problemsResp
	exp      *expiryResp
	inc      *incidentsResp
	checks   *checksResp
	fabricCk *checksResp
	health   *healthResp
	ins      *insightsResp
}

// innerJSON asks path on the unguarded mux (same handlers and caches as the
// pages) with site, and decodes the answer.
func (s *Server) innerJSON(ctx context.Context, path, site string, v any) error {
	if s.inner == nil {
		return fmt.Errorf("not started")
	}
	if site != "" {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		path += sep + "site=" + url.QueryEscape(site)
	}
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	s.inner.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		var e struct{ Error string }
		json.Unmarshal(w.Body.Bytes(), &e)
		if e.Error == "" {
			e.Error = strings.TrimSpace(w.Body.String())
		}
		return fmt.Errorf("%s: %d %s", path, w.Code, e.Error)
	}
	return json.Unmarshal(w.Body.Bytes(), v)
}

func (s *Server) countInputs(ctx context.Context, site string) *countInputs {
	in := &countInputs{}
	var mu sync.Mutex
	get := func(path string, v any, done func(err error)) func() {
		return func() {
			err := s.innerJSON(ctx, path, site, v)
			mu.Lock()
			defer mu.Unlock()
			done(err)
		}
	}
	var sum struct {
		Summary struct{ Issues map[string]int }
		Present Present
	}
	var est Estate
	var src sourcesResp
	var probs problemsResp
	var exp expiryResp
	var inc incidentsResp
	var ck, fck checksResp
	var hs healthResp
	var ins insightsResp
	parallel(
		get("/api/summary", &sum, func(err error) {
			if err == nil {
				in.present, in.issues = &sum.Present, sum.Summary.Issues
			}
		}),
		get("/api/estate", &est, func(err error) {
			if err == nil {
				in.est = &est
			} else {
				in.estErr = err.Error()
			}
		}),
		get("/api/sources", &src, func(err error) {
			if err == nil {
				in.src = &src
			}
		}),
		get("/api/problems", &probs, func(err error) {
			if err == nil {
				in.probs = &probs
			}
		}),
		get("/api/expiries", &exp, func(err error) {
			if err == nil {
				in.exp = &exp
			}
		}),
		get("/api/incidents?state=open&limit=500", &inc, func(err error) {
			if err == nil {
				in.inc = &inc
			}
		}),
		get("/api/checks", &ck, func(err error) {
			if err == nil {
				in.checks = &ck
			}
		}),
		get("/api/checks?ids="+strings.Join(fabricSetupChecks, ","), &fck, func(err error) {
			if err == nil {
				in.fabricCk = &fck
			}
		}),
		get("/api/health/scores?limit=1", &hs, func(err error) {
			if err == nil {
				in.health = &hs
			}
		}),
		get("/api/insights", &ins, func(err error) {
			if err == nil {
				in.ins = &ins
			}
		}),
	)
	if in.issues == nil {
		in.issues = map[string]int{}
	}
	return in
}

// causeSev is Home's severity of a root cause (web/src/components/Causes.tsx causeSev).
func causeSev(c Cause, slowMs, ratio float64) string {
	switch {
	case c.Kind == "director" || c.Kind == "writepend" || c.Kind == "srdf" || c.Rebuilding || (c.Kind == "fabric" && c.Group == "slow-drain"):
		return "crit"
	case c.Kind == "fi" && len(c.Items) > 0 && strings.HasPrefix(c.Items[0], "every uplink"):
		return "crit"
	case c.Kind == "host" || c.Kind == "fabric" || c.Kind == "fi":
		return "warn"
	}
	if c.Now == nil {
		return "warn"
	}
	n := 0.0
	if c.Normal != nil {
		n = *c.Normal
	}
	if *c.Now >= slowMs && (n == 0 || *c.Now >= ratio*n) {
		return "crit"
	}
	return "warn"
}

// causeTitle is a plain line for a cause row.
func causeTitle(c Cause) string {
	switch c.Kind {
	case "director":
		return c.Array + ": FE directors busy"
	case "writepend":
		return c.Array + ": cache write pending"
	case "srdf":
		return c.Array + ": SRDF/S group " + c.Group
	case "array":
		return fmt.Sprintf("%s: %d storage groups slow", c.Array, max(c.Objects, 1))
	case "pool":
		return "PowerFlex " + c.Array + ", pool " + c.Group
	case "aggr":
		return strings.TrimSuffix("NetApp "+c.Array+", "+c.Group, ", ")
	case "fabric":
		return fmt.Sprintf("%s on %d switch ports", map[bool]string{true: "Slow drain", false: "Host links near line rate"}[c.Group == "slow-drain"], max(c.Objects, 1))
	case "fi":
		return "UCS FI-" + c.Group + " of " + c.Array
	}
	return c.Group + ", " + c.Array
}

// ownIncident: an open incident that is an open problem of its own
// (web/src/openincidents.ts): it has a signal other than a root cause, and no
// root cause stands for it (or the root causes are not known).
func ownIncident(r IncidentRow, causesKnown bool) bool {
	other := false
	for k := range r.Sources {
		if k != "rootcause" {
			other = true
		}
	}
	return r.Open && other && !(causesKnown && r.Sources["rootcause"] > 0)
}

// buildOpenProblems is "Needs you now": one row per root cause on storage or
// the fabric (not snoozed, not in maintenance), one row for every host-side
// cause, one for the smaller slow spots the estate did not send, one per
// topology issue kind that is a problem, per late, failing or half-working
// source, per certificate or contract ending within 30 days, per critical
// health problem and per open incident that no root cause stands for. Pure.
func buildOpenProblems(in *countInputs) *openProblemsResp {
	out := &openProblemsResp{Rows: []OpenRow{}, Known: in.present != nil}
	if !out.Known {
		out.Unread = "the topology summary was not read"
		return out
	}
	add := func(r OpenRow) { out.Rows = append(out.Rows, r) }
	e := in.est
	if e != nil {
		store := 0
		for _, c := range e.Causes {
			if c.Kind == "host" {
				continue
			}
			store++
			if c.Triage != nil && (c.Triage.Snoozed || c.Triage.Maint != nil) {
				out.Muted++
				continue
			}
			add(OpenRow{Key: c.Key, Kind: "cause", Sev: causeSev(c, e.SlowMs, e.SlowRatio), Title: causeTitle(c), VMs: max(c.VMsOn, c.Count),
				Link: causeLink(c), Group: c.Kind})
		}
		hostN := 0
		for _, c := range e.Causes {
			if c.Kind == "host" {
				hostN++
			}
		}
		if hostN > 0 || e.HostSideHosts > 0 {
			hosts := e.HostSideHosts
			if hosts == 0 {
				hosts = hostN
			}
			add(OpenRow{Key: "host-side", Kind: "host", Sev: "warn", Title: fmt.Sprintf("Host side on %d hosts", hosts), Link: "/vms?slow=1", VMs: e.HostSideVMs})
		}
		if n := e.StorageCauses - store; n > 0 {
			add(OpenRow{Key: "unlisted", Kind: "unlisted", Sev: "warn", Title: fmt.Sprintf("%d smaller slow spots", n), Link: "/luns?slow=1"})
		}
	}
	if n := in.issues["hba_not_logged_in"]; n > 0 {
		add(OpenRow{Key: "hba-login", Kind: "issue", Sev: "crit", Title: fmt.Sprintf("%d HBAs not logged in to any switch", n), Link: "/checks?open=hba_not_logged_in"})
	}
	if n := in.issues["single_fabric"]; n > 0 {
		add(OpenRow{Key: "single", Kind: "issue", Sev: "warn", Title: "Storage on one fabric only", Link: "/vms?problems=1", VMs: n})
	}
	if n := in.issues["hba_not_zoned"]; n > 0 {
		add(OpenRow{Key: "hba-zone", Kind: "issue", Sev: "warn", Title: fmt.Sprintf("%d HBAs logged in but in no active zone", n), Link: "/fabric"})
	}
	if in.src != nil {
		for _, x := range in.src.Sources {
			if !sourceNeedsYou(x.Status) {
				continue
			}
			sev := "warn"
			if x.Status == "failing" {
				sev = "crit"
			}
			add(OpenRow{Key: "src-" + x.Name, Kind: "source", Sev: sev, Title: "Source " + x.Name + " is " + x.Status, Link: "/sources?open=" + url.QueryEscape(x.Type)})
		}
	}
	if in.exp != nil {
		for _, x := range in.exp.Items {
			if x.Level != "crit" && x.Level != "warn" {
				continue
			}
			add(OpenRow{Key: "exp-" + x.Kind + "-" + x.Name, Kind: "expiry", Sev: x.Level, Title: x.Name + " ends in " + itoa(x.DaysLeft) + " days", Link: "/sources#expiries"})
		}
	}
	if in.probs != nil {
		for _, p := range in.probs.Problems {
			link := p.Link
			if link == "" {
				link = "/health"
			}
			add(OpenRow{Key: "crit-" + p.Rule + "-" + p.Title, Kind: "health", Sev: "crit", Title: p.Title, Link: link})
		}
	}
	if in.inc != nil && in.inc.Configured && in.present != nil &&
		(in.present.VMware || in.present.PowerMax || in.present.PowerFlex || in.present.NetApp || in.present.MDS) {
		for _, r := range in.inc.Incidents {
			if !ownIncident(r, e != nil) {
				continue
			}
			sev := "warn"
			if r.Severity == "crit" {
				sev = "crit"
			}
			add(OpenRow{Key: "inc-" + r.ID, Kind: "incident", Sev: sev, Title: r.Title, Link: "/incidents/" + url.PathEscape(r.ID), VMs: r.VMs})
		}
	}
	// Three or more rows of one foldable cause kind are one line.
	byKind := map[string]int{}
	for _, r := range out.Rows {
		if r.Kind == "cause" && foldKinds[r.Group] {
			byKind[r.Group]++
		}
	}
	folded := map[string]bool{}
	for i := range out.Rows {
		r := &out.Rows[i]
		if r.Kind != "cause" || !foldKinds[r.Group] || byKind[r.Group] < 3 {
			r.Group = ""
		} else {
			folded[r.Group] = true
		}
		if r.Sev == "crit" {
			out.Crit++
		}
	}
	out.Total = len(out.Rows)
	out.Groups = out.Total
	for k := range folded {
		out.Groups -= byKind[k] - 1
	}
	if e == nil && out.Total == 0 {
		out.Known = false
		out.Unread = "latency not read"
		if in.estErr != "" {
			out.Unread += ": " + in.estErr
		}
	}
	return out
}

// sourceNeedsYou: a source status that is an open problem (and the Sources badge).
func sourceNeedsYou(st string) bool { return st == "late" || st == "failing" || st == "partial" }

// plural: "1 problem", "82 problems".
func nPlural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return commas(float64(n)) + " " + many
}

// buildCounts makes every headline count from the answers. Pure, for tests.
func buildCounts(in *countInputs) *countsResp {
	out := &countsResp{Counts: map[string]*Count{}, At: time.Now().UTC()}
	put := func(c *Count) { out.Counts[c.Key] = c }
	p := Present{}
	if in.present != nil {
		p = *in.present
	}
	arrays := p.PowerMax || p.PowerFlex || p.NetApp

	// Open problems: the rows of Needs you now.
	op := buildOpenProblems(in)
	out.Open = op
	c := &Count{Key: cOpen, N: op.Total, Known: op.Known, Unread: op.Unread, Crit: op.Crit, Link: "/#problems", API: "/api/open-problems", Field: "Total",
		What: "Rows of Needs you now on Home: each root cause on storage or the fabric (not snoozed, not in maintenance), one row for every host-side cause, one for the smaller slow spots, one per HBA or one-fabric issue kind, per late, failing or half-working source, per certificate or contract ending within 30 days, per critical health problem and per open incident no root cause stands for. Rows of one kind of root cause fold into one line when there are three or more."}
	switch {
	case !op.Known:
		c.Label = "Open problems not known: " + op.Unread
	case op.Total == 0:
		c.Label = "No open problems"
	case op.Groups < op.Total:
		c.Label = fmt.Sprintf("%s need you (%s in them)", nPlural(op.Groups, "issue", "issues"), nPlural(op.Total, "problem", "problems"))
	default:
		c.Label = nPlural(op.Total, "problem needs", "problems need") + " you"
	}
	kinds := []struct{ kind, one, many string }{
		{"cause", "slow storage or fabric spot", "slow storage or fabric spots"}, {"host", "host-side row", "host-side rows"},
		{"unlisted", "row of smaller slow spots", "rows of smaller slow spots"}, {"issue", "HBA or fabric issue", "HBA or fabric issues"},
		{"source", "source", "sources"}, {"expiry", "certificate or contract ending", "certificates or contracts ending"},
		{"health", "critical health problem", "critical health problems"}, {"incident", "incident", "incidents"},
	}
	for _, k := range kinds {
		n := 0
		for _, r := range op.Rows {
			if r.Kind == k.kind {
				n++
			}
		}
		if n > 0 {
			c.Parts = append(c.Parts, CountPart{Key: k.kind, N: n, Label: nPlural(n, k.one, k.many)})
		}
	}
	if op.Muted > 0 {
		c.Parts = append(c.Parts, CountPart{Key: "muted", N: op.Muted, Label: nPlural(op.Muted, "snoozed or in maintenance, not counted", "snoozed or in maintenance, not counted")})
	}
	if op.Known && op.Total > 0 {
		c.How = openHow(op, openCauses(in.est), in.inc)
	}
	put(c)

	// Slow VMs.
	c = &Count{Key: cSlowVMs, Link: "/vms?slow=1", API: "/api/estate/slow", Field: "SlowTotal",
		What: "VMs whose write latency now is at least the slow line and at least the slow ratio times their own normal (Aria)."}
	switch {
	case !p.Aria:
		c.Unread = "no Aria configured"
	case in.est == nil:
		c.Unread = "latency not readable"
	case in.est.VMsUnknown:
		c.Unread = "Aria sends no VM latency"
	default:
		c.Known, c.N, c.AtLeast = true, in.est.SlowTotal, in.est.SlowCapped
	}
	c.Label = known(c, nPlural(c.N, "VM slow", "VMs slow"), "VMs slow")
	if c.AtLeast && c.Known {
		c.Label = "at least " + c.Label
	}
	put(c)

	// Fabric setup findings: one unit (setup check findings), the Fabric menu badge.
	c = &Count{Key: cFabric, Link: "/checks?ids=" + strings.Join(fabricSetupChecks, ","), API: "/api/checks?ids=" + strings.Join(fabricSetupChecks, ","), Field: "Open",
		What: "Open findings (not ignored, snoozed or in maintenance) of four setup checks: HBAs not logged in, HBAs logged in but in no zone, zones with a member that logs in nowhere, hosts on one fabric."}
	switch {
	case !p.MDS:
		c.Unread = "no switch source configured"
	case in.fabricCk == nil:
		c.Unread = "setup checks not read"
	default:
		c.Known, c.N = true, in.fabricCk.Open
		for _, r := range in.fabricCk.Checks {
			if r.Open > 0 {
				c.Parts = append(c.Parts, CountPart{Key: r.ID, N: r.Open, Label: r.Title + ": " + commas(float64(r.Open)), Link: "/checks?open=" + r.ID}) // "HBA logged in to no switch: 32" (a lowered first letter read "hBA")
			}
		}
	}
	c.Label = known(c, nPlural(c.N, "fabric setup finding", "fabric setup findings"), "Fabric setup findings")
	put(c)

	// Sources that need you.
	c = &Count{Key: cSources, Link: "/sources?status=attention", API: "/api/sources?status=attention", Field: "len(Sources)",
		What: "Sources late, failing, or half working (the last cycle got only part of the data). Paused sources are not counted."}
	if in.src != nil && in.src.Error == "" {
		c.Known = true
		for _, x := range in.src.Sources {
			if sourceNeedsYou(x.Status) {
				c.N++
				if x.Status == "failing" {
					c.Crit++
				}
			}
		}
	} else {
		c.Unread = "source status not readable"
		if in.src != nil {
			c.Unread += ": " + in.src.Error
		}
	}
	c.Label = known(c, nPlural(c.N, "source late, failing or half working", "sources late, failing or half working"), "Source status")
	put(c)

	// Open incidents.
	c = &Count{Key: cIncOpen, Link: "/incidents?state=open", API: "/api/incidents?state=open", Field: "Total",
		What: "Incidents (signals that started together) not closed yet: one closes 10 minutes after its last signal ends."}
	if in.inc != nil && in.inc.Configured {
		c.Known, c.N = true, in.inc.Open
		for _, r := range in.inc.Incidents {
			if r.Open && r.Severity == "crit" {
				c.Crit++
			}
		}
	} else {
		c.Unread = "the incident engine is off"
	}
	c.Label = known(c, nPlural(c.N, "open incident", "open incidents"), "Incidents")
	put(c)

	// Open setup-check findings.
	c = &Count{Key: cChecks, Link: "/checks", API: "/api/checks", Field: "Open",
		What: "Findings of every setup check that ran, not ignored, snoozed or in maintenance (acknowledged ones still count)."}
	if in.checks != nil {
		c.Known, c.N = true, in.checks.Open
		c.Label = fmt.Sprintf("%s in %s", nPlural(c.N, "open finding", "open findings"), nPlural(in.checks.Failing, "check", "checks"))
		if in.checks.Muted > 0 {
			c.Parts = append(c.Parts, CountPart{Key: "muted", N: in.checks.Muted, Label: nPlural(in.checks.Muted, "snoozed or in maintenance, not counted", "snoozed or in maintenance, not counted")})
		}
	} else {
		c.Unread = "setup checks not read"
		c.Label = "Setup checks not read"
	}
	put(c)

	// Poor health scores.
	c = &Count{Key: cPoor, Link: "/health?color=poor", API: "/api/health/scores?color=poor", Field: "Total",
		What: "Arrays, switches and ESXi hosts whose health score is 70 or less (its worst category)."}
	if in.health != nil {
		tot := 0
		for _, k := range in.health.Kinds {
			tot += k.Total
			c.N += k.Poor
			if k.Poor > 0 {
				c.Parts = append(c.Parts, CountPart{Key: k.Kind, N: k.Poor, Label: commas(float64(k.Poor)) + " " + strings.ToLower(k.Label), Link: "/health?color=poor&kind=" + k.Kind})
			}
		}
		c.Known = tot > 0
		if !c.Known {
			c.Unread = "nothing scored yet"
		}
	} else {
		c.Unread = "health scores not read"
	}
	c.Label = known(c, fmt.Sprintf("%s score poor (70 or less)", nPlural(c.N, "object", "objects")), "Health scores")
	put(c)

	// Slower than normal: storage groups and volumes over their own normal.
	c = &Count{Key: cOffNorm,
		What: "Storage groups and volumes (not single LUNs) whose write latency is above their own normal for this time; Outside counts those no open problem covers."}
	switch {
	case !arrays:
		c.Unread = "no array source configured"
	case in.est != nil && in.est.ArraysUnread:
		c.Unread = "no array latency has come in yet"
	case in.ins == nil:
		c.Unread = "latency vs normal not readable"
	default:
		c.Known, c.N = true, in.ins.OffNormalTotal
		out := c.N
		if in.ins.OutsideTotal != nil {
			out = *in.ins.OutsideTotal
		}
		c.Parts = []CountPart{{Key: "inside", N: c.N - out, Label: commas(float64(c.N-out)) + " in the open problems"}, {Key: "outside", N: out, Label: commas(float64(out)) + " outside them"}}
		switch {
		case c.N == 0:
			c.Label = "Nothing slower than normal"
		case out == 0:
			c.Label = fmt.Sprintf("%s slower than normal, all in the open problems", commas(float64(c.N)))
		case out == c.N:
			c.Label = commas(float64(c.N)) + " slower than normal"
		default:
			c.Label = fmt.Sprintf("%s slower than normal, %s outside the open problems", commas(float64(c.N)), commas(float64(out)))
		}
	}
	if !c.Known {
		c.Label = "Slower than normal: not read (" + c.Unread + ")"
	}
	put(c)

	// Slow storage spots: root causes on storage (Home's storage tile).
	c = &Count{Key: cStorSlow, Link: "/#problems",
		What: "Root causes on storage (front end, write cache, SRDF, slow groups, PowerFlex pools, NetApp aggregates), snoozed ones included, before the estate's cut."}
	switch {
	case !arrays:
		c.Unread = "no array source configured"
	case in.est == nil:
		c.Unread = "array latency not readable"
	case in.est.ArraysUnread:
		c.Unread = "no array latency has come in yet"
	default:
		c.Known = true
		for _, x := range in.est.Causes {
			if x.Kind != "host" && x.Kind != "fabric" && x.Kind != "fi" {
				c.N++
			}
		}
		// The estate sends the biggest causes; StorageCauses counts every non-host one (fabric and FI too).
		fab := 0
		for _, x := range in.est.Causes {
			if x.Kind == "fabric" || x.Kind == "fi" {
				fab++
			}
		}
		c.N = max(c.N, in.est.StorageCauses-fab)
	}
	c.Label = known(c, nPlural(c.N, "slow storage spot", "slow storage spots"), "Slow storage")
	put(c)
	return out
}

// known is the label for a count: with its number when read, "not read" with why when not.
func known(c *Count, label, what string) string {
	if c.Known {
		return label
	}
	return what + ": not read (" + c.Unread + ")"
}

// countsFor builds the counts for the request's site.
func (s *Server) countsFor(r *http.Request) *countsResp {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	return buildCounts(s.countInputs(ctx, r.URL.Query().Get("site")))
}

// countsRoutes: /api/counts (every headline count) and /api/open-problems (Needs you now's rows).
func (s *Server) countsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/counts", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.countsFor(r))
	})
	mux.HandleFunc("GET /api/open-problems", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, s.countsFor(r).Open)
	})
}

// checksOnly cuts a checks answer to the named checks (?ids=a,b), with the totals of those only.
func checksOnly(in *checksResp, ids string) *checksResp {
	want := strings.Split(ids, ",")
	out := &checksResp{Checks: []checkRow{}, BuiltAt: in.BuiltAt}
	for _, c := range in.Checks {
		if !slices.Contains(want, c.ID) {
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

// sourcesOnly cuts the sources answer to a status filter (?status=attention: late, failing or half working).
func sourcesOnly(in *sourcesResp, status string) *sourcesResp {
	cp := *in
	cp.Sources = []SourceStatus{}
	for _, x := range in.Sources {
		if status == "attention" && sourceNeedsYou(x.Status) || x.Status == status {
			cp.Sources = append(cp.Sources, x)
		}
	}
	return &cp
}

// openHow says how Home's nouns relate (WP8 F10): problems are the rows of
// Needs you now, issues are those rows with one kind folded into one line,
// root causes are the slow storage and fabric spots (the morning brief's
// number), and incidents group signals over time (their own page).
func openHow(op *openProblemsResp, causes int, inc *incidentsResp) string {
	var parts []string
	if op.Groups < op.Total {
		parts = append(parts, fmt.Sprintf("%s are the rows of Needs you now, folded into %s where one kind repeats",
			nPlural(op.Total, "problem", "problems"), nPlural(op.Groups, "issue", "issues")))
	} else {
		parts = append(parts, nPlural(op.Total, "problem is", "problems are")+" the rows of Needs you now")
	}
	if causes > 0 {
		parts = append(parts, fmt.Sprintf("%s (slow storage or fabric spots, the morning brief's number) are rows of their own or folded into them",
			nPlural(causes, "root cause", "root causes")))
	}
	if inc != nil && inc.Open > 0 {
		parts = append(parts, fmt.Sprintf("%s group problems that started together; one that no root cause stands for is a row of its own",
			nPlural(inc.Open, "open incident", "open incidents")))
	}
	return "How these are counted: " + strings.Join(parts, "; ") + "."
}
