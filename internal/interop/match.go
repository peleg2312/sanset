package interop

import (
	"sort"
	"strings"
	"unicode"

	"github.com/peleg2312/sanset/internal/advisory"
)

// HBA is one host HBA as SANset knows it; "" = not known.
type HBA struct {
	WWPN     string `json:"wwpn"`
	Model    string `json:"model"`
	Driver   string `json:"driver"` // as the export gives it: "nfnic 5.0.0.43"
	Firmware string `json:"firmware"`
}

// Target is an array or switch a host uses, with its OS version ("" = not known).
type Target struct {
	Component string `json:"component"` // powermax, ontap, powerflex, mds
	Name      string `json:"name"`
	Version   string `json:"version"`
}

// Host is one ESXi host's stack: what the rows are matched against.
type Host struct {
	VC      string `json:"vc"`
	Name    string `json:"name"`
	Cluster string `json:"cluster"`
	Site    string `json:"site,omitempty"`
	ESXi    string `json:"esxi"` // build as the export gives it ("8.0U3b", "8.0.3-24022510")
	HBAs    []HBA  `json:"hbas"`
	// UCSDomain is the UCS domain the host's vHBAs are in ("" = not a UCS
	// server, or UCS not polled); UCS its UCS Manager release ("" = not
	// known; UCSWhy says why).
	UCSDomain string   `json:"ucs_domain,omitempty"`
	UCSServer string   `json:"ucs_server,omitempty"`
	UCS       string   `json:"ucs,omitempty"`
	UCSWhy    string   `json:"ucs_why,omitempty"`
	Targets   []Target `json:"targets,omitempty"`
}

// Key is the host's unique name: vCenter/host (names repeat across vCenters).
func (h Host) Key() string { return h.VC + "/" + h.Name }

// Verdicts, worst first.
const (
	VerdictBad        = "bad"         // a row marks this combination bad
	VerdictOffList    = "off_list"    // no row lists this combination
	VerdictUnknown    = "unknown"     // a field the rows need is not known for this host
	VerdictListed     = "listed"      // a supported row lists it
	VerdictNotChecked = "not_checked" // the pack has no row for this component
)

// VerdictRank orders verdicts, worst first (0).
func VerdictRank(v string) int {
	switch v {
	case VerdictBad:
		return 0
	case VerdictOffList:
		return 1
	case VerdictUnknown:
		return 2
	case VerdictListed:
		return 3
	}
	return 4
}

// Check is the verdict for one part of a host's stack: its HBA (one per
// distinct model, driver and firmware), or one array or switch it uses
// together with the host side.
type Check struct {
	Component string   `json:"component"`
	Target    string   `json:"target,omitempty"` // array or switch name; "" for the HBA
	Have      string   `json:"have"`             // what the host runs, in one line
	Verdict   string   `json:"verdict"`
	Rows      []string `json:"rows,omitempty"`      // rows that list it (listed) or mark it bad (bad)
	Missing   []string `json:"missing,omitempty"`   // fields not known for this host (unknown)
	CheckBy   []string `json:"check,omitempty"`     // row fields SANset cannot see (UCS server model): check by hand
	MaybeBad  []string `json:"maybe_bad,omitempty"` // bad rows that may match: a field is not known
	Nearest   []string `json:"nearest,omitempty"`   // off_list: listed combinations for the same model or OS
}

// HostResult is a host and its checks.
type HostResult struct {
	Host    Host    `json:"host"`
	Verdict string  `json:"verdict"` // the worst of its checks; not_checked with none
	Checks  []Check `json:"checks"`
}

// Matcher matches hosts against a set of rows. It remembers every distinct
// combination it has judged: hosts of one cluster share them, so the whole
// estate costs a few hundred row scans.
type Matcher struct {
	rows   map[string][]Row // by component
	byID   map[string]Row
	memo   map[string]Check
	nCheck int
}

// NewMatcher indexes rows (already validated).
func NewMatcher(rows []Row) *Matcher {
	m := &Matcher{rows: map[string][]Row{}, byID: map[string]Row{}, memo: map[string]Check{}}
	for _, r := range rows {
		m.rows[r.Component] = append(m.rows[r.Component], r)
		m.byID[r.ID] = r
	}
	return m
}

// Has says if any row is about component c.
func (m *Matcher) Has(c string) bool { return len(m.rows[c]) > 0 }

// Row returns a row by id.
func (m *Matcher) Row(id string) (Row, bool) { r, ok := m.byID[id]; return r, ok }

// tri is a three-valued match.
type tri int

const (
	no tri = iota
	maybe
	yes
)

// SplitDriver splits "nfnic 5.0.0.43", "lpfc-14.4.0.12" or "qlnativefc
// 5.4.81.2-1OEM.800" into the name and the version ("" when absent).
func SplitDriver(s string) (name, version string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	if f := strings.Fields(s); len(f) > 1 {
		return strings.ToLower(f[0]), strings.Join(f[1:], " ")
	}
	// One word: the name ends where a '-' or '_' is followed by a digit.
	for i := 1; i < len(s)-1; i++ {
		if (s[i] == '-' || s[i] == '_') && s[i+1] >= '0' && s[i+1] <= '9' {
			return strings.ToLower(s[:i]), s[i+1:]
		}
	}
	if s[0] >= '0' && s[0] <= '9' {
		return "", s
	}
	return strings.ToLower(s), ""
}

// words splits a model into lower-case words of letters and digits.
func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func subset(a, b []string) bool {
	if len(a) == 0 {
		return false
	}
	set := map[string]bool{}
	for _, w := range b {
		set[w] = true
	}
	for _, w := range a {
		if !set[w] {
			return false
		}
	}
	return true
}

// ModelMatch says if a row's model names the host's HBA model: every word
// of one is in the other ("VIC 1440" and "Cisco UCS VIC 1440 mLOM"; "QLE2772"
// and "QLogic QLE2772 Dual Port 32Gb"). Words are compared whole, so
// "VIC 1440" does not match "VIC 14400".
func ModelMatch(row, host string) bool {
	a, b := words(row), words(host)
	return subset(a, b) || subset(b, a)
}

func inRanges(v string, rs []advisory.Range) bool {
	for _, r := range rs {
		if r.Contains(v) {
			return true
		}
	}
	return false
}

// matchRow judges one row against one card of a host (and the target's OS
// version for array and switch rows). It returns the fields the host lacks
// and the row fields SANset cannot see.
func matchRow(r Row, card HBA, h Host, osVersion string) (t tri, missing, check []string) {
	t = yes
	set := func(ok bool, field string, known bool) {
		switch {
		case !known:
			if t == yes {
				t = maybe
			}
			missing = append(missing, field)
		case !ok:
			t = no
		}
	}
	if len(r.Models) > 0 {
		ok := false
		for _, mo := range r.Models {
			ok = ok || ModelMatch(mo, card.Model)
		}
		set(ok, "HBA model", card.Model != "")
	} else if len(r.PCI) > 0 {
		set(false, "HBA PCI id (not polled)", false)
	}
	if t == no {
		return no, nil, nil
	}
	dn, dv := SplitDriver(card.Driver)
	if r.Driver != "" {
		set(dn == r.Driver, "HBA driver", dn != "")
	}
	if len(r.DriverVersions) > 0 {
		set(inRanges(dv, r.DriverVersions), "HBA driver version", dv != "")
	}
	if len(r.Firmware) > 0 {
		set(inRanges(card.Firmware, r.Firmware), "HBA firmware", card.Firmware != "")
	}
	if len(r.ESXi) > 0 {
		set(inRanges(h.ESXi, r.ESXi), "ESXi build", h.ESXi != "")
	}
	if len(r.UCS) > 0 {
		if h.UCSDomain == "" && h.UCS == "" {
			t = no // the row is for UCS servers; this host is not one SANset knows of
		} else {
			set(inRanges(h.UCS, r.UCS), "UCS release", h.UCS != "")
		}
	}
	if len(r.OS) > 0 {
		set(inRanges(osVersion, r.OS), compName(r.Component)+" version", osVersion != "")
	}
	if t == no {
		return no, nil, nil
	}
	if len(r.ServerModels) > 0 {
		check = append(check, "UCS server model ("+strings.Join(r.ServerModels, ", ")+")")
	}
	return t, missing, check
}

// cards are a host's distinct HBA kinds (model, driver, firmware). A host
// with no HBA details has one empty card, so it is judged (unknown).
func cards(h Host) []HBA {
	seen := map[[3]string]bool{}
	var out []HBA
	for _, c := range h.HBAs {
		k := [3]string{c.Model, c.Driver, c.Firmware}
		if !seen[k] {
			seen[k] = true
			out = append(out, HBA{Model: c.Model, Driver: c.Driver, Firmware: c.Firmware})
		}
	}
	if len(out) == 0 {
		out = []HBA{{}}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Model+"|"+out[i].Driver+"|"+out[i].Firmware < out[j].Model+"|"+out[j].Driver+"|"+out[j].Firmware
	})
	return out
}

func unk(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// Have is a card and host in one line, "unknown" for what is not known.
func Have(card HBA, h Host) string {
	s := unk(card.Model) + ", driver " + unk(card.Driver) + ", fw " + unk(card.Firmware) + ", ESXi " + unk(h.ESXi)
	if h.UCSDomain != "" {
		s += ", UCS " + unk(h.UCS)
	}
	return s
}

// judge is one check: every row of the component against one card (and target).
func (m *Matcher) judge(comp string, card HBA, h Host, tg Target) Check {
	key := strings.Join([]string{comp, tg.Version, card.Model, card.Driver, card.Firmware, h.ESXi, h.UCSDomain, h.UCS}, "\x00")
	if c, ok := m.memo[key]; ok {
		c.Target = tg.Name
		return c
	}
	m.nCheck++
	c := Check{Component: comp, Have: Have(card, h)}
	if comp != CompHBA {
		c.Have = compName(comp) + " " + unk(tg.Version) + " with " + c.Have
	}
	var listed, bad, maybeSup, maybeBad []string
	var missing, check []string
	addAll := func(dst *[]string, xs []string) {
		for _, x := range xs {
			if !contains(*dst, x) {
				*dst = append(*dst, x)
			}
		}
	}
	for _, r := range m.rows[comp] {
		t, miss, chk := matchRow(r, card, h, tg.Version)
		switch {
		case t == yes && r.Status == Bad:
			bad = append(bad, r.ID)
		case t == yes:
			listed = append(listed, r.ID)
			addAll(&check, chk)
		case t == maybe && r.Status == Bad:
			maybeBad = append(maybeBad, r.ID)
			addAll(&missing, miss)
		case t == maybe:
			maybeSup = append(maybeSup, r.ID)
			addAll(&missing, miss)
		}
	}
	switch {
	case len(bad) > 0:
		c.Verdict, c.Rows = VerdictBad, bad
	case len(listed) > 0:
		c.Verdict, c.Rows, c.CheckBy, c.MaybeBad = VerdictListed, listed, check, maybeBad
		if len(maybeBad) > 0 {
			c.Missing = missing
		}
	case len(maybeSup)+len(maybeBad) > 0:
		c.Verdict, c.Missing, c.MaybeBad = VerdictUnknown, missing, maybeBad
	default:
		c.Verdict = VerdictOffList
		c.Nearest = m.nearest(comp, card, tg)
	}
	m.memo[key] = c
	c.Target = tg.Name
	return c
}

// nearest lists, for an off-list combination, up to three supported rows
// for the same HBA model (and the same OS train for an array or switch):
// what the host could move to.
func (m *Matcher) nearest(comp string, card HBA, tg Target) []string {
	var out []string
	for _, r := range m.rows[comp] {
		if r.Status != Supported || len(out) >= 3 {
			continue
		}
		if len(r.Models) > 0 && card.Model != "" {
			ok := false
			for _, mo := range r.Models {
				ok = ok || ModelMatch(mo, card.Model)
			}
			if !ok {
				continue
			}
		} else if comp == CompHBA {
			continue
		}
		out = append(out, r.ID+": "+r.Summary())
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// Host judges one host: its HBA cards when the rows have HBA rows, and each
// array or switch it uses whose component has rows.
func (m *Matcher) Host(h Host) HostResult {
	out := HostResult{Host: h, Verdict: VerdictNotChecked, Checks: []Check{}}
	cs := cards(h)
	if m.Has(CompHBA) {
		for _, c := range cs {
			out.Checks = append(out.Checks, m.judge(CompHBA, c, h, Target{}))
		}
	}
	for _, tg := range h.Targets {
		if !m.Has(tg.Component) {
			continue
		}
		// The worst over the host's cards: each card must be listed with the target.
		var worst *Check
		for _, c := range cs {
			ck := m.judge(tg.Component, c, h, tg)
			if worst == nil || VerdictRank(ck.Verdict) < VerdictRank(worst.Verdict) {
				worst = &ck
			}
		}
		out.Checks = append(out.Checks, *worst)
	}
	for _, c := range out.Checks {
		if VerdictRank(c.Verdict) < VerdictRank(out.Verdict) {
			out.Verdict = c.Verdict
		}
	}
	return out
}

// Combos says how many distinct combinations were judged (the rest came
// from memory).
func (m *Matcher) Combos() int { return m.nCheck }
