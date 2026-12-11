package api

// Critical problems for Home and the header count, beyond slow storage.
// Home lists slow storage groups and host-side causes from the estate, and
// topology issues from the summary. Everything else critical (replication
// suspended, a switch with a core file, pools full, failed parts) comes
// from the health scores, so Home and Health count the same criticals.

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Problem is one kind of critical issue, grouped over the objects that have it.
type Problem struct {
	Rule     string   // the health rule: srdf, pool_runway, switch_cores, ...
	Category string   // capacity | protection | components | ...
	Title    string   // one line for people
	Detail   string   // the first object's detail
	Link     string   // the page that shows it
	Objects  []string // labels, at most problemObjectsMax
	Count    int      // objects with it
}

type problemsResp struct {
	Problems []Problem // most objects first
	Errors   []string
	At       time.Time
}

const problemObjectsMax = 20

// homeProblem: critical issues Home shows from the health scores. Slow
// storage and slow VMs come from the estate already; configuration findings
// from the summary.
func homeProblem(d HealthDeduction) bool {
	if d.Severity != "crit" {
		return false
	}
	switch d.Category {
	case catCap, catProt, catComp:
		return true
	}
	return strings.HasPrefix(d.Rule, "switch_")
}

// ruleTitle names a group of objects with the same problem.
var ruleTitle = map[string]string{
	"pool_runway":             "Pools full or filling up",
	"srdf":                    "SRDF problems",
	"snapmirror":              "SnapMirror problems",
	"snapshots":               "Snapshot problems",
	"optics":                  "Optics below their alarm level",
	"stress_pool":             "Pools rebuilding",
	"check:volume_two_owners": "Volumes with two owners (data corruption risk)",
}

// buildProblems groups the critical deductions of set by rule. Pure, for tests.
func buildProblems(set *healthSet) []Problem {
	by := map[string]*Problem{}
	var order []string
	for _, o := range set.all {
		seen := map[string]bool{}
		for _, d := range o.Deductions {
			if !homeProblem(d) {
				continue
			}
			k := d.Rule
			if strings.HasPrefix(k, "switch_") || ruleTitle[k] == "" {
				k += "\x00" + d.Title // switch checks differ by title (core files, fans, ...)
			}
			p := by[k]
			if p == nil {
				p = &Problem{Rule: d.Rule, Category: d.Category, Title: d.Title, Detail: d.Detail, Link: d.Link}
				by[k] = p
				order = append(order, k)
			}
			if seen[k] {
				continue // one object counts once (a system with 5 full pools)
			}
			seen[k] = true
			p.Count++
			if len(p.Objects) < problemObjectsMax {
				p.Objects = append(p.Objects, o.Label)
			}
		}
	}
	out := make([]Problem, 0, len(order))
	for _, k := range order {
		p := *by[k]
		switch {
		case p.Count == 1:
			p.Title = p.Objects[0] + ": " + p.Title
		case ruleTitle[p.Rule] != "":
			p.Title = fmt.Sprintf("%s on %d systems", ruleTitle[p.Rule], p.Count)
		default:
			p.Title = fmt.Sprintf("%s on %d systems", p.Title, p.Count)
		}
		out = append(out, p)
	}
	slices.SortStableFunc(out, func(a, b Problem) int { return b.Count - a.Count })
	return out
}

// problems answers /api/problems: critical issues for Home's list and the header count.
func (s *Server) problems(w http.ResponseWriter, r *http.Request) {
	t, err := s.Snaps.Get()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	set, err := s.health(t)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	if set, err = healthAt(w, r, t, set); err != nil { // the site picker
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	out := problemsResp{Problems: buildProblems(set), Errors: set.errors, At: time.Now().UTC()}
	// Critical advisories with affected systems and ransomware signals (both cached).
	out.Problems = append(out.Problems, s.ransomProblems(r.Context())...)
	out.Problems = append(out.Problems, s.advisoryProblems(r.Context())...)
	out.Problems = append(out.Problems, s.metricsStorageProblems(r.Context())...)
	out.Problems = append(out.Problems, s.fieldProblems(r.Context())...) // expected source fields missing (sourcefields.go)
	if out.Errors == nil {
		out.Errors = []string{}
	}
	writeJSON(w, out)
}
