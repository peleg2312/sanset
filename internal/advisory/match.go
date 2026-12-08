package advisory

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Object is one thing SANset knows a version of: a PowerMax array, an ONTAP
// node, an MDS switch, a PowerFlex system, a UCS domain, an ESXi host.
type Object struct {
	Product string `json:"product"`
	Name    string `json:"name"`
	Where   string `json:"where,omitempty"` // the source or cluster it belongs to
	Model   string `json:"model,omitempty"`
	Version string `json:"version"` // "" = not known
	Link    string `json:"link,omitempty"`
	// Features in use; Known lists the features SANset could tell either way.
	Features map[string]bool `json:"features,omitempty"`
	Known    map[string]bool `json:"known,omitempty"`
}

// Hit is one object a rule matches.
type Hit struct {
	Name    string `json:"name"`
	Where   string `json:"where,omitempty"`
	Model   string `json:"model,omitempty"`
	Version string `json:"version"`
	Link    string `json:"link,omitempty"`
	// Status is "affected" (version, model and conditions all match) or
	// "check" (version matches, a condition SANset cannot see is unknown).
	Status string `json:"status"`
	Why    string `json:"why,omitempty"` // for check: what to look at
	Fix    string `json:"fix,omitempty"` // the fixed version for this object's train
}

// Result is one rule and the objects it matches.
type Result struct {
	Rule     Rule  `json:"rule"`
	Hits     []Hit `json:"hits"`
	Affected int   `json:"affected"` // hits with status affected
	Check    int   `json:"check"`    // hits to check by hand
	// Of is how many objects of the product SANset knows a version of;
	// NoVersion how many it knows with no version.
	Of        int `json:"of"`
	NoVersion int `json:"no_version"`
}

// Line is the one-line answer: "6 of 24 PowerMax match DSA-2026-123 (fixed in 10.1.0.6)".
func (r Result) Line() string {
	s := fmt.Sprintf("%d of %d %s match %s", r.Affected, r.Of, ProductName(r.Rule.Product), r.Rule.ID)
	if r.Check > 0 {
		s += fmt.Sprintf(", %d more to check", r.Check)
	}
	if len(r.Rule.FixedIn) > 0 {
		s += " (fixed in " + strings.Join(r.Rule.FixedIn, ", ") + ")"
	}
	return s
}

// ProductName is the product as people say it.
func ProductName(p string) string {
	switch p {
	case "powermax":
		return "PowerMax"
	case "powerflex":
		return "PowerFlex"
	case "ontap":
		return "ONTAP"
	case "mds":
		return "MDS"
	case "ucs":
		return "UCS"
	case "esxi":
		return "ESXi"
	case "hba":
		return "HBA"
	}
	return p
}

// SevRank orders severities: critical 0, high 1, medium 2, low 3.
func SevRank(s string) int {
	for i, x := range Severities {
		if s == x {
			return i
		}
	}
	return len(Severities)
}

// versionMatches says if v is hit by the rule's versions (ranges and fixes).
func versionMatches(r Rule, v string) bool {
	if len(r.Affected) > 0 {
		in := false
		for _, g := range r.Affected {
			if g.Contains(v) {
				in = true
				break
			}
		}
		if !in {
			return false
		}
	}
	return !Fixed(v, r.FixedIn)
}

func modelMatches(models []string, m string) bool {
	if len(models) == 0 {
		return true
	}
	m = strings.ToLower(strings.ReplaceAll(m, "_", " "))
	for _, x := range models {
		if strings.Contains(m, strings.ToLower(strings.ReplaceAll(x, "_", " "))) {
			return true
		}
	}
	return false
}

// MatchRule checks one rule against the estate.
func MatchRule(r Rule, objs []Object) Result {
	res := Result{Rule: r, Hits: []Hit{}}
	for _, o := range objs {
		if o.Product != r.Product {
			continue
		}
		if o.Version == "" {
			res.NoVersion++
			continue
		}
		res.Of++
		if !versionMatches(r, o.Version) {
			continue
		}
		h := Hit{Name: o.Name, Where: o.Where, Model: o.Model, Version: o.Version, Link: o.Link, Status: "affected", Fix: FixFor(o.Version, r.FixedIn)}
		var unknown []string
		if len(r.Models) > 0 {
			if o.Model == "" {
				unknown = append(unknown, "model ("+strings.Join(r.Models, " or ")+")")
			} else if !modelMatches(r.Models, o.Model) {
				continue
			}
		}
		out := false
		for _, f := range r.Features {
			switch {
			case !o.Known[f]:
				unknown = append(unknown, FeatureName(f))
			case !o.Features[f]:
				out = true
			}
		}
		if out {
			continue
		}
		if len(unknown) > 0 {
			h.Status = "check"
			h.Why = "SANset cannot see: " + strings.Join(unknown, ", ")
			res.Check++
		} else {
			res.Affected++
		}
		res.Hits = append(res.Hits, h)
	}
	sort.SliceStable(res.Hits, func(i, j int) bool {
		if res.Hits[i].Status != res.Hits[j].Status {
			return res.Hits[i].Status == "affected"
		}
		return res.Hits[i].Name < res.Hits[j].Name
	})
	return res
}

// FeatureName is a feature as people say it.
func FeatureName(f string) string {
	switch f {
	case "srdf":
		return "SRDF in use"
	case "snapvx":
		return "SnapVX in use"
	case "nvme":
		return "NVMe/FC or NVMe/TCP in use"
	case "port_64g":
		return "64G ports"
	case "port_32g":
		return "32G ports"
	case "san_analytics":
		return "SAN Analytics on"
	case "metro":
		return "SRDF/Metro or MetroCluster"
	case "compression":
		return "compression on"
	}
	return f
}

// Match checks every rule: results with at least one hit, worst first,
// then the most affected.
func Match(rules []Rule, objs []Object) []Result {
	var out []Result
	for _, r := range rules {
		res := MatchRule(r, objs)
		if len(res.Hits) > 0 {
			out = append(out, res)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if SevRank(a.Rule.Severity) != SevRank(b.Rule.Severity) {
			return SevRank(a.Rule.Severity) < SevRank(b.Rule.Severity)
		}
		if a.Affected != b.Affected {
			return a.Affected > b.Affected
		}
		return a.Rule.ID < b.Rule.ID
	})
	return out
}

// EOSResult is one end-of-support row and the objects on it.
type EOSResult struct {
	EOS  EOS       `json:"eos"`
	Date time.Time `json:"date"`
	Days int       `json:"days"` // days left; negative = past
	Hits []Hit     `json:"hits"`
}

// Line is the one-line answer: "4 MDS on NX-OS 8.4(2): end of support 2026-03".
func (e EOSResult) Line() string {
	when := "end of support " + e.EOS.EndOfSupport
	if e.Days < 0 {
		when = "out of support since " + e.EOS.EndOfSupport
	}
	vs := map[string]bool{}
	var list []string
	for _, h := range e.Hits {
		if !vs[h.Version] {
			vs[h.Version] = true
			list = append(list, h.Version)
		}
	}
	sort.Strings(list)
	if len(list) > 3 {
		list = append(list[:3], "...")
	}
	return fmt.Sprintf("%d %s on %s: %s", len(e.Hits), ProductName(e.EOS.Product), strings.Join(list, ", "), when)
}

// EndOfSupport lists the rows that hit at least one object, nearest date first.
func EndOfSupport(rows []EOS, objs []Object, now time.Time) []EOSResult {
	var out []EOSResult
	for _, e := range rows {
		d, err := e.Date()
		if err != nil {
			continue
		}
		res := EOSResult{EOS: e, Date: d, Days: int(d.Sub(now).Hours() / 24), Hits: []Hit{}}
		if d.Before(now) && res.Days == 0 {
			res.Days = -1
		}
		for _, o := range objs {
			if o.Product != e.Product {
				continue
			}
			if len(e.Models) > 0 && (o.Model == "" || !modelMatches(e.Models, o.Model)) {
				continue
			}
			if len(e.Versions) > 0 {
				if o.Version == "" {
					continue
				}
				in := false
				for _, g := range e.Versions {
					if g.Contains(o.Version) {
						in = true
						break
					}
				}
				if !in {
					continue
				}
			}
			res.Hits = append(res.Hits, Hit{Name: o.Name, Where: o.Where, Model: o.Model, Version: o.Version, Link: o.Link, Status: "affected"})
		}
		if len(res.Hits) > 0 {
			sort.Slice(res.Hits, func(i, j int) bool { return res.Hits[i].Name < res.Hits[j].Name })
			out = append(out, res)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Date.Before(out[j].Date) })
	return out
}
