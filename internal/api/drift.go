package api

// Source answer drift (docs/drift.md): the collector's sentinel exports
// each change it sees in a source's answers as sanset_source_field_drift;
// here they become findings of a check of their own on the Checks page
// ("source_field_drift") and a column on the Sources page.

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

const driftCheckID = "source_field_drift"

// driftCheck describes the drift findings like the topology's checks.
var driftCheck = topology.Check{
	ID: driftCheckID, Area: "sources", Severity: "crit",
	Title: "Source answer changed: a field SANset reads is gone or changed type",
	Why: "After a source upgrade a renamed or dropped field makes SANset show zero or nothing, with no error. " +
		"SANset compares the shape of each kind of answer once an hour with the last known one.",
	Fix: "Check the source's release notes, run `sanset probe` against it and compare the field check. " +
		"Fields marked new or unused are notes only; acknowledge once looked at.",
}

// DriftItem is one change in a source's answers.
type DriftItem struct {
	Source, Instance, Version string
	Call, Field, Change       string
	Used                      bool
	Detail                    string `json:",omitempty"`
	Since                     time.Time
	Severity                  string // crit (used field missing or retyped) | warn (type changed) | info
	Text                      string
}

// driftSeverity: a field SANset reads that is gone or changed type is
// critical; another key's type change a warning; the rest notes.
func driftSeverity(change string, used bool) string {
	switch {
	case used && (change == "missing" || change == "type"):
		return "crit"
	case change == "type":
		return "warn"
	}
	return "info"
}

// callLabel shortens a call key for people: "univmax/rest/v1/systems/*/performance-categories/FEPort" -> "FEPort".
func callLabel(call string) string {
	if rest, ok := strings.CutPrefix(call, "mds:"); ok {
		return rest
	}
	parts := strings.Split(strings.Trim(call, "/"), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] != "*" && parts[i] != "instances" && parts[i] != "query" {
			return parts[i]
		}
	}
	return call
}

var typeLabel = map[string]string{"aria": "Aria", "unisphere": "Unisphere", "mds": "MDS", "ucs": "UCS", "powerflex": "PowerFlex",
	"openshift": "OpenShift", "kuparashit": "kuparashit", "vcenter": "vCenter"}

func driftText(d DriftItem) string {
	who := cmp.Or(typeLabel[d.Source], d.Source)
	if d.Version != "" {
		who += " " + d.Version
	}
	used := ""
	if d.Used {
		used = " used by SANset"
	}
	switch d.Change {
	case "missing":
		return fmt.Sprintf("%s answer for %s dropped field %s%s", who, callLabel(d.Call), d.Field, used)
	case "type":
		return fmt.Sprintf("%s answer for %s: field %s%s changed type (%s)", who, callLabel(d.Call), d.Field, used, d.Detail)
	}
	return fmt.Sprintf("%s answer for %s has a new field %s", who, callLabel(d.Call), d.Field)
}

// loadDrift reads the open changes (cached a minute with the sources).
func (s *Server) loadDrift(ctx context.Context) ([]DriftItem, error) {
	if s.Metrics == nil {
		return nil, nil
	}
	now := time.Now()
	ser, err := s.Metrics.QueryRange(ctx, "max by (source, instance, call, field, change, used, detail) (last_over_time(sanset_source_field_drift[2h]))", now, now, time.Minute)
	if err != nil {
		return nil, err
	}
	versions := map[string]string{}
	if vs, err := s.Metrics.QueryRange(ctx, "max by (source, instance, version) (last_over_time(sanset_source_info[1d]))", now, now, time.Minute); err == nil {
		for _, x := range vs {
			versions[x.Labels["source"]+"/"+x.Labels["instance"]] = x.Labels["version"]
		}
	}
	var out []DriftItem
	for _, x := range ser {
		if len(x.Points) == 0 {
			continue
		}
		l := x.Labels
		d := DriftItem{Source: l["source"], Instance: l["instance"], Call: l["call"], Field: l["field"], Change: l["change"], Used: l["used"] == "true",
			Detail: l["detail"], Since: time.Unix(int64(x.Points[len(x.Points)-1][1]), 0).UTC(), Version: versions[l["source"]+"/"+l["instance"]]}
		d.Severity = driftSeverity(d.Change, d.Used)
		d.Text = driftText(d)
		out = append(out, d)
	}
	rank := map[string]int{"crit": 0, "warn": 1, "info": 2}
	slices.SortFunc(out, func(a, b DriftItem) int {
		return cmp.Or(cmp.Compare(rank[a.Severity], rank[b.Severity]), b.Since.Compare(a.Since), cmp.Compare(a.Instance, b.Instance), cmp.Compare(a.Field, b.Field))
	})
	return out, nil
}

func (s *Server) driftCached(ctx context.Context) []DriftItem {
	v, err := s.driftCache.get("drift", func() ([]DriftItem, error) {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return s.loadDrift(c)
	})
	if err != nil {
		return nil
	}
	return v
}

// driftFinding turns a change into a check finding (object "instance:call field").
func driftFinding(d DriftItem) topology.Finding {
	return topology.Finding{Check: driftCheckID, Object: d.Instance + " " + callLabel(d.Call) + "." + d.Field, Detail: d.Text,
		FirstSeen: d.Since.Format(time.RFC3339), Refs: []string{"source:" + d.Source + "/" + d.Instance}}
}

// withDriftCheck adds the drift row to the checks answer (a copy).
func (s *Server) withDriftCheck(ctx context.Context, in *checksResp, now time.Time) *checksResp {
	if s.Metrics == nil {
		return in
	}
	items := s.driftCached(ctx)
	out := *in
	out.Checks = slices.Clone(in.Checks)
	row := checkRow{CheckResult: topology.CheckResult{Check: driftCheck, Ran: true}}
	rules := s.checkIgnores()
	x, _ := s.triageNow()
	for _, d := range items {
		if d.Severity == "info" {
			continue // notes are on the Sources page only
		}
		f := driftFinding(d)
		row.Findings++
		switch st := x.state(findingKey(f.Check, f.Object), findingObjects(f), now); {
		case ignoredBy(rules, f) != nil:
			row.Ignored++
		case st.Muted():
			row.Muted++
		default:
			row.Open++
			if st.Acked() {
				row.Acked++
			}
			if f.FirstSeen > row.Newest {
				row.Newest = f.FirstSeen
			}
		}
	}
	out.Checks = append(out.Checks, row)
	out.Open += row.Open
	out.Ignored += row.Ignored
	out.Muted += row.Muted
	out.Acked += row.Acked
	if row.Open > 0 {
		out.Failing++
	} else {
		out.Passing++
	}
	return &out
}

// driftFindings pages the drift check's findings like any check's.
func (s *Server) driftFindings(r *http.Request) (any, error) {
	var all []topology.Finding
	for _, d := range s.driftCached(r.Context()) {
		if d.Severity != "info" {
			all = append(all, driftFinding(d))
		}
	}
	rows := s.filterFindings(r, all)
	p := page(r)
	total := len(rows)
	lo := min(p.Offset, total)
	hi := min(lo+p.Limit, total)
	return list(rows[lo:hi], total), nil
}

// driftOf lists a source's changes, for the Sources page.
func driftOf(items []DriftItem, typ, name string) []DriftItem {
	var out []DriftItem
	for _, d := range items {
		if d.Source == typ && d.Instance == name {
			out = append(out, d)
		}
	}
	return out
}
