package api

// Site assumptions checked on the Sources page (docs/field-checks.md). The
// collector checks the fields SANset expects in each source's answers (the
// probe's field list) on the answers it reads anyway and exports
// sanset_source_field_found{source,instance,field,used}: 1 found, 0.5 the
// key comes but always empty, 0 missing. Harvest (ONTAP through Harvest) is
// checked here from the metrics store: each metric SANset reads and its
// labels, per cluster. Missing fields name the pages they empty; one a main
// page needs is a Problem on Home.

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/probe"
)

// FieldCheck is one expected field on one source instance.
type FieldCheck struct {
	Field  string
	Call   string   `json:",omitempty"`
	Doc    string   `json:",omitempty"`
	Status string   // found | empty | missing | not checked
	Used   string   `json:",omitempty"` // the spelling the answers carry, when the field has several
	Alt    bool     `json:",omitempty"` // Used is not the first spelling SANset asks for
	Pages  []string `json:",omitempty"` // pages it fills
	Main   []string `json:",omitempty"` // the main pages among them
}

// SourceFields is the field check of one source instance.
type SourceFields struct {
	Source, Instance           string
	Found, Empty, Missing, Not int
	Alternatives               int
	MissingFields              []FieldCheck `json:",omitempty"` // missing and always-empty ones
	AltFields                  []FieldCheck `json:",omitempty"` // found under another spelling
	Affected                   []string     `json:",omitempty"` // pages the missing fields empty
	Fields                     []FieldCheck `json:",omitempty"` // every field (only with ?all=1 or one source)
	Line                       string       // "fields: 41 found, 2 missing (x, y): pages affected: ..."
}

type fieldsSet struct {
	Sources []SourceFields
	Errors  []string `json:",omitempty"`
}

const fieldsQuery = "max by (source, instance, field, used) (last_over_time(sanset_source_field_found[3h]))"

func fieldStatus(v float64) string {
	switch {
	case v >= 1:
		return "found"
	case v > 0:
		return "empty"
	}
	return "missing"
}

// loadFields builds every source's field check.
func (s *Server) loadFields(ctx context.Context) (*fieldsSet, error) {
	out := &fieldsSet{}
	if s.Metrics == nil {
		return out, nil
	}
	now := time.Now()
	type key struct{ src, inst string }
	got := map[key]map[string][2]string{} // field -> status, used
	ser, err := s.Metrics.QueryRange(ctx, fieldsQuery, now, now, time.Minute)
	if err != nil {
		return nil, err
	}
	for _, x := range ser {
		if len(x.Points) == 0 {
			continue
		}
		l := x.Labels
		k := key{l["source"], l["instance"]}
		if got[k] == nil {
			got[k] = map[string][2]string{}
		}
		got[k][l["field"]] = [2]string{fieldStatus(x.Points[len(x.Points)-1][1]), l["used"]}
	}
	for _, src := range s.sourceList() {
		fs := probe.Expected(src)
		if len(fs) == 0 {
			continue
		}
		states := got[key{src.Type, src.Name}]
		var checks []FieldCheck
		for _, f := range fs {
			c := FieldCheck{Field: f.FieldLabel(), Call: f.Call, Doc: f.Doc, Status: "not checked", Pages: probe.PagesOf(f)}
			c.Main = probe.MainOf(c.Pages)
			if st, ok := states[c.Field]; ok {
				c.Status, c.Used = st[0], st[1]
				c.Alt = c.Used != "" && len(f.Keys) > 0 && c.Used != f.Keys[0]
			}
			checks = append(checks, c)
		}
		out.Sources = append(out.Sources, summarize(src.Type, src.Name, checks))
	}
	hv, herrs := s.harvestFields(ctx, now)
	out.Sources = append(out.Sources, hv...)
	out.Errors = herrs
	slices.SortFunc(out.Sources, func(a, b SourceFields) int {
		return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.Instance, b.Instance))
	})
	return out, nil
}

// summarize counts and writes the line.
func summarize(source, instance string, checks []FieldCheck) SourceFields {
	sf := SourceFields{Source: source, Instance: instance, Fields: checks}
	pages := map[string]bool{}
	var names []string
	for _, c := range checks {
		switch c.Status {
		case "found":
			sf.Found++
			if c.Alt {
				sf.Alternatives++
				sf.AltFields = append(sf.AltFields, c)
			}
		case "empty", "missing":
			if c.Status == "empty" {
				sf.Empty++
			} else {
				sf.Missing++
			}
			sf.MissingFields = append(sf.MissingFields, c)
			names = append(names, c.Field)
			for _, p := range c.Pages {
				if !pages[p] {
					pages[p] = true
					sf.Affected = append(sf.Affected, p)
				}
			}
		default:
			sf.Not++
		}
	}
	sf.Line = fieldsLine(sf, names)
	return sf
}

func fieldsLine(sf SourceFields, names []string) string {
	if sf.Found+sf.Empty+sf.Missing == 0 {
		return "fields: not checked yet"
	}
	b := fmt.Sprintf("fields: %d found", sf.Found)
	if sf.Missing > 0 {
		b += fmt.Sprintf(", %d missing", sf.Missing)
	}
	if sf.Empty > 0 {
		b += fmt.Sprintf(", %d always empty", sf.Empty)
	}
	if len(names) > 0 {
		shown := names
		if len(shown) > 4 {
			shown = append(slices.Clone(shown[:4]), fmt.Sprintf("%d more", len(names)-4))
		}
		b += " (" + strings.Join(shown, ", ") + ")"
	}
	if len(sf.Affected) > 0 {
		b += ": pages affected: " + strings.Join(sf.Affected, ", ")
	}
	if sf.Alternatives > 0 {
		b += fmt.Sprintf("; %d read under another spelling", sf.Alternatives)
	}
	return b
}

// harvestFields checks each Harvest metric SANset reads, and its labels,
// per cluster: one query per metric, one series per cluster (limitk).
func (s *Server) harvestFields(ctx context.Context, now time.Time) ([]SourceFields, []string) {
	type res struct {
		m      probe.HarvestMetric
		bySeen map[string]map[string]bool // cluster -> label -> non-empty somewhere
		err    error
	}
	results := make([]res, len(probe.HarvestMetrics))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, m := range probe.HarvestMetrics {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			r := res{m: m, bySeen: map[string]map[string]bool{}}
			names := []string{m.Name}
			if alt := probe.HarvestAlt(m.Name); alt != "" {
				names = append(names, alt)
			}
			for _, n := range names {
				ser, err := s.Metrics.QueryRange(ctx, "limitk(1, last_over_time("+n+"[2h])) by (cluster)", now, now, time.Minute)
				if err != nil {
					r.err = err
					break
				}
				for _, x := range ser {
					c := x.Labels["cluster"]
					if c == "" || len(x.Points) == 0 {
						continue
					}
					if r.bySeen[c] == nil {
						r.bySeen[c] = map[string]bool{"": true}
					}
					for _, l := range m.Labels {
						if x.Labels[l] != "" {
							r.bySeen[c][l] = true
						}
					}
				}
				if len(r.bySeen) > 0 {
					break // the alternative only when the name has nothing
				}
			}
			results[i] = r
		}()
	}
	wg.Wait()
	var errs []string
	clusters := map[string]bool{}
	for _, r := range results {
		if r.err != nil {
			errs = append(errs, r.m.Name+": "+r.err.Error())
		}
		for c := range r.bySeen {
			clusters[c] = true
		}
	}
	if len(errs) > 3 {
		errs = append(errs[:3], fmt.Sprintf("%d more", len(errs)-3))
	}
	var out []SourceFields
	for _, c := range sortedKeys(clusters) {
		// A family counts on this cluster when it has series; a family with a
		// <family>_labels metric only when that one has (the inventory anchor:
		// without it the cluster may simply have no such objects).
		family := map[string]bool{}
		anchored := map[string]bool{}
		serialHex := false
		for _, r := range results {
			fam := probe.HarvestFamily(r.m.Name)
			if r.m.Name == fam+"_labels" {
				anchored[fam] = true
			}
			if r.bySeen[c] != nil {
				family[fam] = true
				serialHex = serialHex || r.m.Name == "lun_labels" && r.bySeen[c]["serial_hex"]
			}
		}
		for _, r := range results {
			fam := probe.HarvestFamily(r.m.Name)
			if anchored[fam] && r.m.Name == fam+"_labels" && r.bySeen[c] == nil {
				family[fam] = false
			}
		}
		var checks []FieldCheck
		for _, r := range results {
			if r.err != nil {
				continue
			}
			seen := r.bySeen[c]
			fc := FieldCheck{Field: r.m.Name, Doc: r.m.Doc, Status: "missing", Pages: probe.HarvestPages(r.m.Name, "")}
			switch {
			case seen != nil:
				fc.Status = "found"
			case !family[probe.HarvestFamily(r.m.Name)]:
				fc.Status = "not checked" // no such objects on this cluster, maybe
			case r.m.Name == "lun_serial_labels" && serialHex:
				fc.Status = "not checked" // only needed before Harvest 26.02
			}
			fc.Main = probe.MainOf(fc.Pages)
			checks = append(checks, fc)
			if seen == nil {
				continue // the labels of a missing metric are not separate findings
			}
			for _, l := range r.m.Labels {
				if l == "cluster" {
					continue
				}
				lc := FieldCheck{Field: r.m.Name + "{" + l + "}", Doc: r.m.Doc, Status: "missing", Pages: probe.HarvestPages(r.m.Name, l)}
				if seen[l] {
					lc.Status = "found"
				}
				lc.Main = probe.MainOf(lc.Pages)
				checks = append(checks, lc)
			}
		}
		out = append(out, summarize("harvest", c, checks))
	}
	return out, errs
}

func (s *Server) fieldsCached(ctx context.Context) *fieldsSet {
	v, err := s.fieldsCache.getTTL("fields", 5*time.Minute, func() (*fieldsSet, error) {
		c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return s.loadFields(c)
	})
	if err != nil || v == nil {
		return &fieldsSet{Errors: []string{fmt.Sprint(err)}}
	}
	return v
}

// sourceFields answers /api/sources/fields: every source's line and
// missing fields; ?source=<type>&instance=<name> (or ?all=1) adds every field.
func (s *Server) sourceFields(w http.ResponseWriter, r *http.Request) {
	out := s.fieldsView(r.Context(), r.URL.Query().Get("source"), r.URL.Query().Get("instance"), r.URL.Query().Get("all") == "1")
	if r.URL.Query().Get("site") != "" {
		// With site=: only the instances at that site, or at none known (docs/sites.md).
		if ref, err := s.Snaps.Acquire(); err == nil {
			defer ref.Release()
			site, err := siteParam(w, r, ref.Snap)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err)
				return
			}
			names := nameSitesOf(r, ref.Snap)
			out.Sources = slices.DeleteFunc(out.Sources, func(sf SourceFields) bool {
				at := siteOfName(sf.Instance, names)
				return at != "" && at != site
			})
		}
	}
	writeJSON(w, out)
}

func (s *Server) fieldsView(ctx context.Context, source, instance string, all bool) fieldsSet {
	set := s.fieldsCached(ctx)
	out := fieldsSet{Errors: set.Errors, Sources: []SourceFields{}}
	for _, sf := range set.Sources {
		if source != "" && sf.Source != source || instance != "" && sf.Instance != instance {
			continue
		}
		if !all && instance == "" {
			sf.Fields = nil
		}
		out.Sources = append(out.Sources, sf)
	}
	return out
}

// fieldProblems: one Problem per missing field a main page needs, over the
// instances that miss it.
func (s *Server) fieldProblems(ctx context.Context) []Problem {
	if s.Metrics == nil {
		return nil
	}
	by := map[string]*Problem{}
	var order []string
	for _, sf := range s.fieldsCached(ctx).Sources {
		for _, c := range sf.MissingFields {
			if c.Status != "missing" || len(c.Main) == 0 {
				continue
			}
			k := sf.Source + "\x00" + c.Field
			p := by[k]
			if p == nil {
				who := cmp.Or(typeLabel[sf.Source], sourceTypeName(sf.Source))
				p = &Problem{Rule: "source_field", Category: "sources", Link: "/sources",
					Title:  fmt.Sprintf("%s answers lack %s: %s empty", who, c.Field, strings.Join(c.Main, ", ")),
					Detail: fmt.Sprintf("SANset expects this field (%s) and the last answers did not carry it. Pages affected: %s.", cmp.Or(c.Doc, "docs/field-checks.md"), strings.Join(c.Pages, ", "))}
				by[k] = p
				order = append(order, k)
			}
			p.Count++
			if len(p.Objects) < problemObjectsMax {
				p.Objects = append(p.Objects, sf.Instance)
			}
		}
	}
	var out []Problem
	for _, k := range order {
		out = append(out, *by[k])
	}
	return out
}

func sourceTypeName(t string) string {
	switch t {
	case "harvest":
		return "Harvest"
	case config.TypeVAST:
		return "VAST"
	case config.TypeONTAPRest:
		return "ONTAP"
	case config.TypeVCenter:
		return "vCenter"
	}
	return t
}
