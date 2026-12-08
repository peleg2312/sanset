package advisory

import (
	"fmt"
	"strings"
	"time"
)

// Products SANset can match: the kinds of object it knows a version of.
var Products = []string{"powermax", "powerflex", "ontap", "mds", "ucs", "esxi", "hba"}

// Severities, worst first.
var Severities = []string{"critical", "high", "medium", "low"}

// Features a rule may require. SANset knows some of them per object
// (Object.Known); a rule that needs one it does not know matches as "check".
var Features = []string{"srdf", "snapvx", "nvme", "port_64g", "port_32g", "san_analytics", "metro", "compression"}

// Rule is one advisory, release-note bug, field notice or compatibility row,
// in structured form: product, version ranges, conditions.
type Rule struct {
	ID        string `json:"id"`                  // DSA-2026-123, cisco-sa-..., NTAP-2026..., FN74123, BUG-CSCwx12345
	Kind      string `json:"kind,omitempty"`      // advisory (default) | bug | field_notice | compat
	Vendor    string `json:"vendor,omitempty"`    // Dell, Cisco, NetApp, VMware, Broadcom, Marvell
	Product   string `json:"product"`             // one of Products
	Title     string `json:"title"`               // one line
	Severity  string `json:"severity"`            // one of Severities
	Summary   string `json:"summary,omitempty"`   // what goes wrong, two lines at most
	Link      string `json:"link,omitempty"`      // vendor page (opened on a connected PC)
	Published string `json:"published,omitempty"` // YYYY-MM-DD
	// Affected: the versions hit. Empty = every version (then FixedIn or
	// conditions narrow it down).
	Affected []Range `json:"affected,omitempty"`
	// FixedIn: the first fixed version of each train. A version at or above
	// the one of its own train (same first two parts), or above all, is fixed.
	FixedIn []string `json:"fixed_in,omitempty"`
	// Models: the object's model must contain one of these (case-insensitive).
	Models []string `json:"models,omitempty"`
	// Features: all must be in use (srdf, nvme, port_64g...).
	Features   []string `json:"features,omitempty"`
	Workaround string   `json:"workaround,omitempty"`
	// Source names where a rule came from: "pack" or "draft:<doc id>".
	Source string `json:"source,omitempty"`
}

// Range is a set of versions: From (inclusive) up to To (inclusive) or
// Below (exclusive), or every version starting with Prefix ("8.4").
type Range struct {
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	Below  string `json:"below,omitempty"`
	Prefix string `json:"prefix,omitempty"`
}

// Contains says if version v is in the range.
func (r Range) Contains(v string) bool {
	if r.Prefix != "" && !HasPrefix(v, r.Prefix) {
		return false
	}
	if r.From != "" && Compare(v, r.From) < 0 {
		return false
	}
	if r.To != "" && Compare(v, r.To) > 0 && !HasPrefix(v, r.To) {
		return false
	}
	if r.Below != "" && Compare(v, r.Below) >= 0 {
		return false
	}
	return r.Prefix != "" || r.From != "" || r.To != "" || r.Below != ""
}

func (r Range) String() string {
	switch {
	case r.Prefix != "" && r.From == "" && r.To == "" && r.Below == "":
		return r.Prefix + ".x"
	case r.From != "" && r.Below != "":
		return r.From + " to before " + r.Below
	case r.From != "" && r.To != "":
		return r.From + " to " + r.To
	case r.Below != "":
		return "before " + r.Below
	case r.To != "":
		return "up to " + r.To
	case r.From != "":
		return r.From + " and later"
	}
	return "?"
}

// Fixed says if v is at or past a fixed version: the fix of its own train
// (same first two parts) when the list has one, else the newest fix (a train
// with no fix of its own is not assumed fixed).
func Fixed(v string, fixedIn []string) bool {
	if len(fixedIn) == 0 {
		return false
	}
	newest := ""
	for _, f := range fixedIn {
		if sameTrain(v, f) {
			return Compare(v, f) >= 0
		}
		if newest == "" || Compare(f, newest) > 0 {
			newest = f
		}
	}
	return Compare(v, newest) >= 0
}

func sameTrain(a, b string) bool {
	ta, tb := tokens(a), tokens(b)
	if len(ta) < 2 || len(tb) < 2 {
		return false
	}
	return ta[0] == tb[0] && ta[1] == tb[1]
}

// FixFor is the fixed version to show for v: its own train's, else the lowest above it.
func FixFor(v string, fixedIn []string) string {
	best := ""
	for _, f := range fixedIn {
		if sameTrain(v, f) {
			return f
		}
		if Compare(f, v) > 0 && (best == "" || Compare(f, best) < 0) {
			best = f
		}
	}
	if best == "" && len(fixedIn) > 0 {
		return strings.Join(fixedIn, ", ")
	}
	return best
}

// EOS is an end-of-support (or end-of-sale) date for a product's versions or models.
type EOS struct {
	ID       string   `json:"id,omitempty"`
	Product  string   `json:"product"`
	Title    string   `json:"title"`              // "NX-OS 8.4 release train"
	Versions []Range  `json:"versions,omitempty"` // empty = any version (a model's end of life)
	Models   []string `json:"models,omitempty"`
	// EndOfSupport is YYYY-MM or YYYY-MM-DD: the last day of support.
	EndOfSupport string `json:"end_of_support"`
	Link         string `json:"link,omitempty"`
	Note         string `json:"note,omitempty"` // what to move to
}

// Date is the end of support as a time: YYYY-MM means the end of that month.
func (e EOS) Date() (time.Time, error) {
	if t, err := time.Parse("2006-01-02", e.EndOfSupport); err == nil {
		return t, nil
	}
	t, err := time.Parse("2006-01", e.EndOfSupport)
	if err != nil {
		return time.Time{}, fmt.Errorf("end_of_support %q: want YYYY-MM or YYYY-MM-DD", e.EndOfSupport)
	}
	return t.AddDate(0, 1, -1), nil
}

// Doc is an advisory carried as text only (release notes, a PDF turned to
// text): the model may draft a rule from it; an admin confirms it.
type Doc struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Vendor  string `json:"vendor,omitempty"`
	Product string `json:"product,omitempty"` // a hint for the draft
	Link    string `json:"link,omitempty"`
	File    string `json:"file"`           // path in the pack, docs/....txt
	Text    string `json:"text,omitempty"` // filled when the pack is read (cut at MaxDocText)
}

// MaxDocText is how much of one doc is kept and sent to the model.
const MaxDocText = 24 << 10

func oneOf(s string, list []string) bool {
	for _, x := range list {
		if s == x {
			return true
		}
	}
	return false
}

// Validate checks one rule: known product and severity, versions that parse.
// It also fills defaults (kind advisory) and lowercases product and severity.
func (r *Rule) Validate() error {
	r.Product = strings.ToLower(strings.TrimSpace(r.Product))
	r.Severity = strings.ToLower(strings.TrimSpace(r.Severity))
	r.Kind = strings.ToLower(strings.TrimSpace(r.Kind))
	if r.Kind == "" {
		r.Kind = "advisory"
	}
	switch {
	case strings.TrimSpace(r.ID) == "":
		return fmt.Errorf("rule with no id (%q)", r.Title)
	case !oneOf(r.Product, Products):
		return fmt.Errorf("%s: product %q is not one of %s", r.ID, r.Product, strings.Join(Products, ", "))
	case !oneOf(r.Severity, Severities):
		return fmt.Errorf("%s: severity %q is not one of %s", r.ID, r.Severity, strings.Join(Severities, ", "))
	case !oneOf(r.Kind, []string{"advisory", "bug", "field_notice", "compat"}):
		return fmt.Errorf("%s: kind %q is not advisory, bug, field_notice or compat", r.ID, r.Kind)
	case strings.TrimSpace(r.Title) == "":
		return fmt.Errorf("%s: no title", r.ID)
	}
	for _, g := range r.Affected {
		for _, v := range []string{g.From, g.To, g.Below, g.Prefix} {
			if v != "" && !Valid(v) {
				return fmt.Errorf("%s: %q is not a version", r.ID, v)
			}
		}
		if g == (Range{}) {
			return fmt.Errorf("%s: empty version range", r.ID)
		}
	}
	for _, v := range r.FixedIn {
		if !Valid(v) {
			return fmt.Errorf("%s: fixed_in %q is not a version", r.ID, v)
		}
	}
	for i, f := range r.Features {
		f = strings.ToLower(strings.TrimSpace(f))
		r.Features[i] = f
		if !oneOf(f, Features) {
			return fmt.Errorf("%s: feature %q is not one of %s", r.ID, f, strings.Join(Features, ", "))
		}
	}
	if len(r.Affected) == 0 && len(r.FixedIn) == 0 && len(r.Models) == 0 {
		return fmt.Errorf("%s: no affected versions, fixed versions or models: it would match everything", r.ID)
	}
	return nil
}

// Validate checks an end-of-support row.
func (e *EOS) Validate() error {
	e.Product = strings.ToLower(strings.TrimSpace(e.Product))
	if !oneOf(e.Product, Products) {
		return fmt.Errorf("end of support %q: product %q is not one of %s", e.Title, e.Product, strings.Join(Products, ", "))
	}
	if _, err := e.Date(); err != nil {
		return fmt.Errorf("end of support %q: %w", e.Title, err)
	}
	if len(e.Versions) == 0 && len(e.Models) == 0 {
		return fmt.Errorf("end of support %q: no versions or models", e.Title)
	}
	if e.ID == "" {
		e.ID = e.Product + ":" + e.Title
	}
	return nil
}
