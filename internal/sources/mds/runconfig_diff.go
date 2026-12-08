package mds

import (
	"fmt"
	"sort"
	"strings"
)

// ConfigDiff is one switch's change from one copy to the next.
type ConfigDiff struct {
	Added, Removed int
	// Unified is a unified diff (3 lines of context), secrets already masked.
	Unified string
	// Items are one-line, classified changes ("zone z_x added", "interface fc1/5 shut").
	Items []string
	// Sections are the config areas touched (zoning, interfaces, port-monitor, ...).
	Sections []string
	// Ports are the interfaces whose section changed (fc1/5, port-channel1).
	Ports []string
	// Zones are the zones whose section changed.
	Zones []string
	// TooBig: more changes than the diff walks (MaxDiffEdits); counts and items only.
	TooBig bool
}

// Summary is one line: the first items and how many more.
func (d *ConfigDiff) Summary() string {
	if len(d.Items) == 0 {
		if d.Added+d.Removed == 0 {
			return "no change"
		}
		return fmt.Sprintf("%d lines changed", d.Added+d.Removed)
	}
	if len(d.Items) <= 3 {
		return strings.Join(d.Items, ", ")
	}
	return strings.Join(d.Items[:3], ", ") + fmt.Sprintf(", and %d more", len(d.Items)-3)
}

// Empty reports whether nothing changed.
func (d *ConfigDiff) Empty() bool { return d.Added+d.Removed == 0 }

// MaxDiffEdits caps the edit distance the diff walks (a whole zoneset
// rewritten is still counted, but not printed line by line).
const MaxDiffEdits = 20000

// maxUnifiedLines caps the printed diff.
const maxUnifiedLines = 3000

type edit struct {
	op   byte // ' ', '+', '-'
	a, b int  // line index in old / new (-1 when not there)
}

// DiffConfigs compares two cleaned configs. oldName and newName head the
// unified diff ("mds-a-01 2026-12-07").
func DiffConfigs(oldText, newText, oldName, newName string) *ConfigDiff {
	a, b := lines(oldText), lines(newText)
	es, ok := myers(a, b, MaxDiffEdits)
	d := &ConfigDiff{TooBig: !ok}
	pa, pb := parents(a), parents(b)
	if !ok {
		es = setDiff(a, b)
	}
	var changed []classLine
	for _, e := range es {
		switch e.op {
		case '+':
			d.Added++
			changed = append(changed, classLine{'+', b[e.b], pb[e.b]})
		case '-':
			d.Removed++
			changed = append(changed, classLine{'-', a[e.a], pa[e.a]})
		}
	}
	classify(d, changed)
	if d.Empty() {
		return d
	}
	if ok {
		d.Unified = unified(es, a, b, oldName, newName)
	} else {
		var u strings.Builder
		fmt.Fprintf(&u, "--- %s\n+++ %s\n@@ too many changes to align (%d added, %d removed); lines listed by kind @@\n", oldName, newName, d.Added, d.Removed)
		n := 0
		for _, c := range changed {
			if n >= maxUnifiedLines {
				fmt.Fprintf(&u, "... %d more lines\n", len(changed)-n)
				break
			}
			u.WriteByte(c.op)
			u.WriteString(c.text)
			u.WriteByte('\n')
			n++
		}
		d.Unified = u.String()
	}
	return d
}

// setDiff is the fallback when the edit distance is too big: lines removed
// and added as multisets, in file order.
func setDiff(a, b []string) []edit {
	cnt := map[string]int{}
	for _, l := range b {
		cnt[l]++
	}
	var es []edit
	for i, l := range a {
		if cnt[l] > 0 {
			cnt[l]--
			continue
		}
		es = append(es, edit{'-', i, -1})
	}
	cnt = map[string]int{}
	for _, l := range a {
		cnt[l]++
	}
	for j, l := range b {
		if cnt[l] > 0 {
			cnt[l]--
			continue
		}
		es = append(es, edit{'+', -1, j})
	}
	return es
}

// myers is the O((N+M)D) diff (Myers 1986) over interned lines, after the
// common head and tail are trimmed. It gives up (false) past maxD edits.
func myers(a, b []string, maxD int) ([]edit, bool) {
	ids := map[string]int{}
	intern := func(ls []string) []int {
		out := make([]int, len(ls))
		for i, l := range ls {
			id, ok := ids[l]
			if !ok {
				id = len(ids)
				ids[l] = id
			}
			out[i] = id
		}
		return out
	}
	A, B := intern(a), intern(b)
	pre := 0
	for pre < len(A) && pre < len(B) && A[pre] == B[pre] {
		pre++
	}
	suf := 0
	for suf < len(A)-pre && suf < len(B)-pre && A[len(A)-1-suf] == B[len(B)-1-suf] {
		suf++
	}
	x, y := A[pre:len(A)-suf], B[pre:len(B)-suf]
	n, m := len(x), len(y)
	var mid []edit
	if n+m > 0 {
		max := n + m
		if max > maxD {
			max = maxD
		}
		off := max + 1
		v := make([]int, 2*max+3)
		var trace [][]int
		found := false
		for d := 0; d <= max && !found; d++ {
			trace = append(trace, append([]int(nil), v...))
			for k := -d; k <= d; k += 2 {
				var i int
				if k == -d || (k != d && v[off+k-1] < v[off+k+1]) {
					i = v[off+k+1]
				} else {
					i = v[off+k-1] + 1
				}
				j := i - k
				for i < n && j < m && x[i] == y[j] {
					i++
					j++
				}
				v[off+k] = i
				if i >= n && j >= m {
					found = true
					break
				}
			}
		}
		if !found {
			return nil, false
		}
		// Walk back through the trace.
		i, j := n, m
		for d := len(trace) - 1; d >= 0; d-- {
			vv := trace[d]
			k := i - j
			var pk int
			if k == -d || (k != d && vv[off+k-1] < vv[off+k+1]) {
				pk = k + 1
			} else {
				pk = k - 1
			}
			pi := vv[off+pk]
			pj := pi - pk
			for i > pi && j > pj {
				i--
				j--
				mid = append(mid, edit{' ', i, j})
			}
			if d > 0 {
				if i == pi {
					j--
					mid = append(mid, edit{'+', -1, j})
				} else {
					i--
					mid = append(mid, edit{'-', i, -1})
				}
			}
		}
		for l, r := 0, len(mid)-1; l < r; l, r = l+1, r-1 {
			mid[l], mid[r] = mid[r], mid[l]
		}
	}
	es := make([]edit, 0, pre+len(mid)+suf)
	for i := 0; i < pre; i++ {
		es = append(es, edit{' ', i, i})
	}
	for _, e := range mid {
		if e.a >= 0 {
			e.a += pre
		}
		if e.b >= 0 {
			e.b += pre
		}
		es = append(es, e)
	}
	for i := 0; i < suf; i++ {
		es = append(es, edit{' ', len(A) - suf + i, len(B) - suf + i})
	}
	return es, true
}

// unified prints hunks with 3 lines of context.
func unified(es []edit, a, b []string, oldName, newName string) string {
	const ctx = 3
	var u strings.Builder
	fmt.Fprintf(&u, "--- %s\n+++ %s\n", oldName, newName)
	printed := 0
	for i := 0; i < len(es); {
		if es[i].op == ' ' {
			i++
			continue
		}
		start := max(i-ctx, 0)
		end := i
		// Extend over changes separated by at most 2*ctx unchanged lines.
		for end < len(es) {
			if es[end].op != ' ' {
				end++
				continue
			}
			run := end
			for run < len(es) && es[run].op == ' ' {
				run++
			}
			if run < len(es) && run-end <= 2*ctx {
				end = run
				continue
			}
			end = min(end+ctx, len(es))
			break
		}
		// Line numbers of the hunk.
		as, bs, an, bn := -1, -1, 0, 0
		for _, e := range es[start:end] {
			if e.a >= 0 {
				if as < 0 {
					as = e.a
				}
				an++
			}
			if e.b >= 0 {
				if bs < 0 {
					bs = e.b
				}
				bn++
			}
		}
		fmt.Fprintf(&u, "@@ -%d,%d +%d,%d @@%s\n", as+1, an, bs+1, bn, hunkSection(es[start], a, b))
		for _, e := range es[start:end] {
			if printed >= maxUnifiedLines {
				u.WriteString("... diff cut here\n")
				return u.String()
			}
			switch e.op {
			case ' ':
				u.WriteString(" " + a[e.a])
			case '-':
				u.WriteString("-" + a[e.a])
			case '+':
				u.WriteString("+" + b[e.b])
			}
			u.WriteByte('\n')
			printed++
		}
		i = end
	}
	return u.String()
}

// hunkSection names the section a hunk starts in, like diff -p.
func hunkSection(e edit, a, b []string) string {
	ls, i := a, e.a
	if i < 0 {
		ls, i = b, e.b
	}
	for ; i >= 0; i-- {
		if !strings.HasPrefix(ls[i], " ") {
			return " " + ls[i]
		}
	}
	return ""
}

type classLine struct {
	op           byte
	text, parent string
}

// Section names a config area, for the classified list.
func Section(parent string) string {
	p := strings.ToLower(strings.TrimSpace(parent))
	f := strings.Fields(p)
	first := ""
	if len(f) > 0 {
		first = f[0]
		if first == "no" && len(f) > 1 {
			first = f[1]
		}
	}
	switch {
	case first == "zone" || first == "zoneset" || first == "fcalias":
		return "zoning"
	case first == "device-alias":
		return "device-alias"
	case first == "interface":
		return "interfaces"
	case first == "port-monitor":
		return "port-monitor"
	case first == "feature":
		return "features"
	case first == "vsan" || strings.HasPrefix(p, "vsan database"):
		return "vsan"
	case first == "username" || first == "role" || first == "aaa" || first == "tacacs-server" || first == "radius-server" || first == "ldap-server":
		return "users and aaa"
	case first == "snmp-server":
		return "snmp"
	case first == "ntp" || first == "clock":
		return "ntp"
	case first == "logging":
		return "logging"
	case first == "fcdomain" || first == "fspf" || first == "fcroute":
		return "fabric services"
	case first == "system" || first == "hardware":
		return "system"
	case first == "ip" || first == "vrf" || first == "ssh" || first == "telnet" || first == "nxapi" || first == "http-server":
		return "management"
	}
	return "other"
}

// classify turns changed lines into items, sections, ports and zones.
func classify(d *ConfigDiff, cl []classLine) {
	seen := map[string]bool{}
	add := func(s string) {
		if !seen[s] {
			seen[s] = true
			d.Items = append(d.Items, s)
		}
	}
	secs := map[string]bool{}
	ports := map[string]bool{}
	zones := map[string]bool{}
	// A parent line that itself was added or removed: the whole block is new or gone.
	whole := map[string]byte{}
	for _, c := range cl {
		if c.text == c.parent {
			whole[c.parent] = c.op
		}
	}
	for _, c := range cl {
		secs[Section(c.parent)] = true
		pf := strings.Fields(c.parent)
		t := strings.TrimSpace(c.text)
		low := strings.ToLower(t)
		pl := strings.ToLower(c.parent)
		switch Section(c.parent) {
		case "zoning":
			if len(pf) >= 3 && (pf[0] == "zone" || pf[0] == "zoneset") && pf[1] == "name" {
				kind, name := pf[0], pf[2]
				if kind == "zone" {
					zones[name] = true
				}
				if op, ok := whole[c.parent]; ok {
					add(fmt.Sprintf("%s %s %s", kind, name, map[byte]string{'+': "added", '-': "removed"}[op]))
				} else {
					add(fmt.Sprintf("%s %s members changed", kind, name))
				}
			} else if strings.HasPrefix(pl, "zoneset activate") {
				add("zoneset activated")
			} else if strings.HasPrefix(pl, "fcalias") {
				add("fcalias changed")
			} else {
				add("zoning changed")
			}
		case "interfaces":
			name := strings.TrimPrefix(c.parent, "interface ")
			if strings.HasPrefix(name, "fc") || strings.HasPrefix(name, "port-channel") || strings.HasPrefix(name, "vfc") {
				ports[name] = true
			}
			switch {
			case c.text == c.parent:
				add(fmt.Sprintf("interface %s %s", name, map[byte]string{'+': "added", '-': "removed"}[c.op]))
			case low == "shutdown" && c.op == '+', low == "no shutdown" && c.op == '-':
				add("interface " + name + " shut")
			case low == "no shutdown" && c.op == '+', low == "shutdown" && c.op == '-':
				add("interface " + name + " no shut")
			default:
				add("interface " + name + " changed")
			}
		case "port-monitor":
			add("port-monitor policy changed")
		case "features":
			fname := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(t, "no "), "feature "))
			on := (c.op == '+') != strings.HasPrefix(low, "no ")
			add(fmt.Sprintf("feature %s %s", fname, map[bool]string{true: "enabled", false: "disabled"}[on]))
		case "vsan":
			if strings.Contains(low, " interface ") {
				f := strings.Fields(t)
				if len(f) >= 4 {
					ports[f[3]] = true
				}
				add("VSAN membership changed")
			} else {
				add("VSAN changed")
			}
		case "users and aaa":
			if len(pf) >= 2 && pf[0] == "username" && c.text == c.parent {
				act := map[byte]string{'+': "added or changed", '-': "removed or changed"}[c.op]
				add("user " + pf[1] + " " + act)
			} else if len(pf) > 0 && pf[0] == "role" {
				add("roles changed")
			} else {
				add("AAA changed")
			}
		case "snmp":
			add("SNMP changed")
		case "ntp":
			add("NTP changed")
		case "logging":
			add("logging changed")
		case "device-alias":
			add("device-alias changed")
		case "fabric services":
			add(strings.Fields(c.parent)[0] + " changed")
		case "system":
			add("system settings changed")
		case "management":
			add("management access changed")
		default:
			w := pf
			if len(w) > 2 {
				w = w[:2]
			}
			add(strings.Join(w, " ") + " changed")
		}
	}
	d.Sections = sortedKeys(secs)
	d.Ports = sortedKeys(ports)
	d.Zones = sortedKeys(zones)
}

// NormalizeForTwin rewrites a config so that a fabric A switch and its
// fabric B twin compare equal where only names, WWNs, VSAN ids and
// addresses differ: those are replaced by placeholders, and zoning,
// device-aliases, descriptions and the switch name are left out (they are
// fabric-specific by design). Each line carries its section ("interface
// fc1/5 > shutdown") so the same line under different parents stays apart.
func NormalizeForTwin(text, self string) []string {
	ls := lines(text)
	ps := parents(ls)
	var out []string
	for i, l := range ls {
		p := strings.ToLower(ps[i])
		f := strings.Fields(p)
		if len(f) == 0 || strings.HasPrefix(p, "!") {
			continue
		}
		first := f[0]
		if first == "zone" || first == "zoneset" || first == "fcalias" || first == "device-alias" ||
			first == "switchname" || first == "hostname" || first == "version" || first == "boot" {
			continue
		}
		lt := strings.ToLower(strings.TrimSpace(l))
		if strings.HasPrefix(lt, "switchport description") || strings.HasPrefix(lt, "description ") {
			continue
		}
		norm := func(s string) string {
			s = strings.TrimSpace(s)
			if self != "" {
				s = strings.ReplaceAll(s, self, "<switch>")
			}
			s = wwnInRe.ReplaceAllString(s, "<wwn>")
			s = ipRe.ReplaceAllString(s, "<ip>")
			s = vsanRe.ReplaceAllString(s, "vsan <n>")
			return s
		}
		if ps[i] == l {
			out = append(out, norm(l))
		} else {
			out = append(out, norm(ps[i])+" > "+norm(l))
		}
	}
	return out
}

// TwinDiff is what differs between a switch and its twin in the other
// fabric, outside names, WWNs, VSAN ids and addresses.
type TwinDiff struct {
	OnlyHere []string // lines this switch has and the twin does not
	OnlyTwin []string
}

// maxTwinLines caps each side of a twin compare.
const maxTwinLines = 300

// CompareTwins compares two configs after NormalizeForTwin.
func CompareTwins(here, hereName, twin, twinName string) TwinDiff {
	a, b := NormalizeForTwin(here, hereName), NormalizeForTwin(twin, twinName)
	cnt := map[string]int{}
	for _, l := range b {
		cnt[l]++
	}
	var td TwinDiff
	for _, l := range a {
		if cnt[l] > 0 {
			cnt[l]--
			continue
		}
		if len(td.OnlyHere) < maxTwinLines {
			td.OnlyHere = append(td.OnlyHere, l)
		}
	}
	cnt = map[string]int{}
	for _, l := range a {
		cnt[l]++
	}
	for _, l := range b {
		if cnt[l] > 0 {
			cnt[l]--
			continue
		}
		if len(td.OnlyTwin) < maxTwinLines {
			td.OnlyTwin = append(td.OnlyTwin, l)
		}
	}
	return td
}

// TwinOf pairs switches across fabrics: the switch at the same position
// (by name) in the other fabric. mds-a-01 pairs with mds-b-01 when both
// fabrics are named alike. names maps switch -> fabric ("A"/"B").
func TwinOf(sw string, fabrics map[string]string) string {
	f := fabrics[sw]
	if f != "A" && f != "B" {
		return ""
	}
	other := map[string]string{"A": "B", "B": "A"}[f]
	var mine, theirs []string
	for n, fb := range fabrics {
		switch fb {
		case f:
			mine = append(mine, n)
		case other:
			theirs = append(theirs, n)
		}
	}
	sort.Strings(mine)
	sort.Strings(theirs)
	for i, n := range mine {
		if n == sw && i < len(theirs) {
			return theirs[i]
		}
	}
	return ""
}

// GoldenRule says every switch in scope must have the same lines under the
// top-level config lines that start with Match (and their sub-lines).
type GoldenRule struct {
	Name   string `yaml:"name" json:"name"`
	Match  string `yaml:"match" json:"match"`                       // e.g. "feature ", "port-monitor", "ntp server"
	Fabric string `yaml:"fabric,omitempty" json:"fabric,omitempty"` // "A", "B" or "" (both fabrics)
}

// DefaultGoldenRules apply when Settings has none.
var DefaultGoldenRules = []GoldenRule{
	{Name: "Same features", Match: "feature "},
	{Name: "Same port-monitor policy", Match: "port-monitor"},
	{Name: "Same NTP servers", Match: "ntp server"},
	{Name: "Same logging servers", Match: "logging server"},
}

// GoldenLines are the lines a rule looks at in one config, sorted.
func GoldenLines(text, match string) []string {
	ls := lines(text)
	ps := parents(ls)
	var out []string
	for i, l := range ls {
		if strings.HasPrefix(ps[i], match) {
			if ps[i] == l {
				out = append(out, strings.TrimSpace(l))
			} else {
				out = append(out, ps[i]+" > "+strings.TrimSpace(l))
			}
		}
	}
	sort.Strings(out)
	return out
}

// GoldenResult is one rule checked over the switches in scope.
type GoldenResult struct {
	Rule     GoldenRule  `json:"rule"`
	Switches int         `json:"switches"` // in scope, with a config copy
	Agree    int         `json:"agree"`    // have the reference lines
	Ref      string      `json:"ref"`      // the switch whose lines are the reference (the most common set)
	Off      []GoldenOff `json:"off"`      // switches that differ
}

// GoldenOff is one switch that does not match the reference.
type GoldenOff struct {
	Switch  string   `json:"switch"`
	Missing []string `json:"missing"` // in the reference, not here
	Extra   []string `json:"extra"`   // here, not in the reference
}

// CheckGolden runs one rule. configs: switch -> cleaned config; fabrics:
// switch -> fabric. The reference is the most common set of lines (ties:
// the first switch by name), so a rule needs no hand-written golden text.
func CheckGolden(rule GoldenRule, configs, fabrics map[string]string) GoldenResult {
	res := GoldenResult{Rule: rule, Off: []GoldenOff{}}
	var names []string
	for n := range configs {
		if rule.Fabric == "" || fabrics[n] == rule.Fabric {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	res.Switches = len(names)
	if len(names) == 0 {
		return res
	}
	sets := map[string][]string{}
	key := map[string]string{}
	count := map[string]int{}
	for _, n := range names {
		ls := GoldenLines(configs[n], rule.Match)
		sets[n] = ls
		k := strings.Join(ls, "\n")
		key[n] = k
		count[k]++
	}
	ref := names[0]
	for _, n := range names {
		if count[key[n]] > count[key[ref]] {
			ref = n
		}
	}
	res.Ref = ref
	in := func(ls []string) map[string]bool {
		m := map[string]bool{}
		for _, l := range ls {
			m[l] = true
		}
		return m
	}
	refSet := in(sets[ref])
	for _, n := range names {
		if key[n] == key[ref] {
			res.Agree++
			continue
		}
		mine := in(sets[n])
		off := GoldenOff{Switch: n, Missing: []string{}, Extra: []string{}}
		for _, l := range sets[ref] {
			if !mine[l] {
				off.Missing = append(off.Missing, l)
			}
		}
		for _, l := range sets[n] {
			if !refSet[l] {
				off.Extra = append(off.Extra, l)
			}
		}
		res.Off = append(res.Off, off)
	}
	return res
}
