package api

// Ask without a model: "what is wrong right now" and "is the fabric ok".
// Both read the same tools the model uses, so the answers match the pages:
// "now" ranks problems as Home does, "fabric" reads Congestion, Fabrics
// and Switch health.

import (
	"fmt"
	"sort"
	"strings"
)

type askCall func(tool string, a map[string]any) (map[string]any, bool)

// nowRow is one open problem, ranked as Home ranks them.
type nowRow struct {
	crit  bool
	count int // VMs it touches; 0 = not counted
	text  string
}

// impact is Home's rank: VMs touched, doubled when critical; a critical
// problem with no VM count weighs as 100 VMs.
func (r nowRow) impact() int {
	n := r.count
	if n == 0 && r.crit {
		n = 100
	}
	if r.crit {
		n *= 2
	}
	return n
}

func num0(m map[string]any, k string) float64 { v, _ := m[k].(float64); return v }

func str0(m map[string]any, k string) string { v, _ := m[k].(string); return v }

// nowPlain answers "what is wrong right now": slow storage by cause, path
// problems, late sources and the critical problems Home shows, worst first.
func nowPlain(call askCall) string {
	var rows []nowRow
	var unread []string // checks that did not answer: never "nothing is wrong" then
	e, ok := call("slow_now", map[string]any{"limit": 0})
	if !ok {
		unread = append(unread, "storage latency")
	} else if errs, _ := e["Errors"].([]any); len(errs) > 0 {
		unread = append(unread, fmt.Sprintf("part of storage latency (%v)", errs[0]))
	}
	if ok {
		slowMs, ratio := num0(e, "SlowMs"), num0(e, "SlowRatio")
		causes, _ := e["Causes"].([]any)
		for _, c := range causes {
			cm, _ := c.(map[string]any)
			switch str0(cm, "Kind") {
			case "writepend", "srdf":
				// Only writes wait, on a whole array or RDF group: always critical.
				n, v := int(num0(cm, "Objects")), int(num0(cm, "Count"))
				r := nowRow{crit: true, count: v}
				if str0(cm, "Kind") == "writepend" {
					r.text = fmt.Sprintf("%s cache write pending %.0f%%", arrayName(str0(cm, "Array")), num0(cm, "Pending"))
				} else {
					r.text = fmt.Sprintf("SRDF/S RDF group %s on %s", str0(cm, "Group"), arrayName(str0(cm, "Array")))
					if rm := str0(cm, "Remote"); rm != "" {
						r.text += " to " + arrayName(rm)
					}
					r.text += fmt.Sprintf(", remote write time %.1f ms", num0(cm, "RDFTime"))
				}
				r.text += fmt.Sprintf(": %d group%s, %d VMs slow on writes", n, plural(n), v)
				rows = append(rows, r)
				continue
			case "group":
			default:
				continue
			}
			now, norm := num0(cm, "Now"), num0(cm, "Normal")
			r := nowRow{crit: slowRule2(now, norm, slowMs, ratio), count: int(num0(cm, "Count"))}
			r.text = fmt.Sprintf("Storage group %s on %s: %.1f ms", str0(cm, "Group"), arrayName(str0(cm, "Array")), now)
			if norm > 0 {
				r.text += ", " + ratioText(normRatio(now, norm)) + " normal"
			}
			r.text += fmt.Sprintf(", %d VMs", r.count)
			rows = append(rows, r)
		}
		if h, v := int(num0(e, "HostSideHosts")), int(num0(e, "HostSideVMs")); v > 0 {
			rows = append(rows, nowRow{count: v, text: fmt.Sprintf("Host side on %d host%s: %d VMs slow, storage normal", h, plural(h), v)})
		}
	}
	if m, ok := call("estate_summary", nil); !ok {
		unread = append(unread, "the estate summary")
	} else {
		sum, _ := m["Summary"].(map[string]any)
		iss, _ := sum["Issues"].(map[string]any)
		if n := num0(iss, "hba_not_logged_in"); n > 0 {
			rows = append(rows, nowRow{crit: true, text: fmt.Sprintf("%.0f HBA%s not logged in to any switch", n, plural(int(n)))})
		}
		if n := num0(iss, "single_fabric"); n > 0 {
			rows = append(rows, nowRow{count: int(n), text: fmt.Sprintf("%.0f VM%s with storage on one fabric only", n, plural(int(n)))})
		}
		if n := num0(iss, "hba_not_zoned"); n > 0 {
			rows = append(rows, nowRow{text: fmt.Sprintf("%.0f HBA%s logged in but in no active zone", n, plural(int(n)))})
		}
	}
	if m, ok := call("sources", nil); !ok {
		unread = append(unread, "source freshness")
	} else {
		src, _ := m["Sources"].([]any)
		for _, x := range src {
			xm, _ := x.(map[string]any)
			if st := str0(xm, "Status"); st == "late" || st == "failing" {
				t := fmt.Sprintf("Source %s is %s", str0(xm, "Name"), st)
				if why := str0(xm, "Why"); why != "" {
					t += ": " + why
				}
				rows = append(rows, nowRow{crit: st == "failing", text: t})
			}
		}
	}
	if m, ok := call("problems", nil); !ok {
		unread = append(unread, "Home's problems")
	} else {
		ps, _ := m["Problems"].([]any)
		for _, p := range ps {
			pm, _ := p.(map[string]any)
			t := str0(pm, "Title")
			if n := num0(pm, "Count"); n == 1 && str0(pm, "Detail") != "" {
				t += ": " + strings.TrimSuffix(str0(pm, "Detail"), ".")
			}
			rows = append(rows, nowRow{crit: true, text: t})
		}
	}
	if len(rows) == 0 && len(unread) == 0 {
		return "Nothing is wrong right now: no slow storage, no critical problem, every source is current."
	}
	if len(rows) == 0 {
		return "No problem found, but SANset could not read " + strings.Join(unread, ", ") + ", so this is not a clean bill of health. Check Home."
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].impact() > rows[j].impact() })
	var b strings.Builder
	fmt.Fprintf(&b, "%d open problem%s, worst first (as on Home):", len(rows), plural(len(rows)))
	for _, r := range rows[:min(len(rows), 8)] {
		mark := ""
		if r.crit {
			mark = " (critical)"
		}
		fmt.Fprintf(&b, "\n- %s%s", r.text, mark)
	}
	if len(rows) > 8 {
		fmt.Fprintf(&b, "\n%d more on Home.", len(rows)-8)
	}
	if len(unread) > 0 {
		fmt.Fprintf(&b, "\nNot read: %s, so the list may be incomplete.", strings.Join(unread, ", "))
	}
	return b.String()
}

// slowRule2 is slowRule with the limits the answer came with.
func slowRule2(now, norm, slowMs, ratio float64) bool {
	return now >= slowMs && (norm <= 0 || now >= ratio*norm)
}

// fabricPlain answers "is the fabric ok": congestion culprits, ports down or
// flapping, errors and switch health.
func fabricPlain(call askCall, fab string) string {
	var bad []string
	var lines []string
	where := "The fabric"
	if fab != "" {
		where = "Fabric " + fab
	}
	if m, ok := call("fabric_congestion", nil); ok {
		ports, _ := m["Ports"].([]any)
		n := int(num0(m, "Culprits"))
		if fab != "" { // the list holds every congested port: count this fabric's
			n = 0
			for _, p := range ports {
				pm, _ := p.(map[string]any)
				if str0(pm, "Role") == "culprit" && str0(pm, "Fabric") == fab {
					n++
				}
			}
		}
		if n > 0 {
			bad = append(bad, fmt.Sprintf("%d congestion culprits", n))
			k := 0
			for _, p := range ports {
				pm, _ := p.(map[string]any)
				if str0(pm, "Role") != "culprit" || k == 4 || fab != "" && str0(pm, "Fabric") != fab {
					continue
				}
				k++
				at := str0(pm, "Attached")
				if at == "" {
					at = "nothing logged in"
				}
				lines = append(lines, fmt.Sprintf("%s %s (%s): %s, TxWait %.0f%%, %.0f%% busy", str0(pm, "Switch"), str0(pm, "Port"), at,
					strings.ReplaceAll(str0(pm, "Cause"), "-", " "), num0(pm, "TxWaitPct"), 100*num0(pm, "Util")))
			}
		}
		if s := int(num0(m, "Spreading")); s > 0 && fab == "" {
			bad = append(bad, fmt.Sprintf("%d links spreading congestion", s))
		}
	}
	states := []struct{ state, text string }{{portFlap, "ports flapping"}, {portDown, "ports down"}, {portErrors, "ports with CRC errors"}}
	if fab == "" {
		if m, ok := call("fabric_health", nil); ok {
			pc, _ := m["ProblemCounts"].(map[string]any)
			for _, k := range states {
				if n := int(num0(pc, k.state)); n > 0 {
					bad = append(bad, fmt.Sprintf("%d %s", n, k.text))
				}
			}
			lines = append(lines, downLines(m, 4)...)
		}
	} else {
		// ProblemCounts counts both fabrics: ask per state for this one.
		for _, k := range states {
			if m, ok := call("fabric_health", map[string]any{"fabric": fab, "kind": k.state}); ok {
				if n := int(num0(m, "ProblemsTotal")); n > 0 {
					bad = append(bad, fmt.Sprintf("%d %s", n, k.text))
					if k.state != portErrors {
						lines = append(lines, downLines(m, 2)...)
					}
				}
			}
		}
	}
	if m, ok := call("fabric_switch_health", nil); ok {
		sw, _ := m["Switches"].([]any)
		fail := 0
		for _, x := range sw {
			xm, _ := x.(map[string]any)
			if str0(xm, "State") != "fail" || fab != "" && str0(xm, "Fabric") != fab {
				continue
			}
			fail++
			cs, _ := xm["Checks"].([]any)
			for _, c := range cs {
				cm, _ := c.(map[string]any)
				if str0(cm, "state") == "fail" {
					lines = append(lines, fmt.Sprintf("%s: %s, %s", str0(xm, "Switch"), str0(cm, "title"), strings.TrimSuffix(str0(cm, "reason"), ".")))
					break
				}
			}
		}
		if fab == "" {
			fail = int(num0(m, "Fail"))
		}
		if fail > 0 {
			bad = append(bad, fmt.Sprintf("%d switches failing a health check", fail))
		}
	}
	if len(bad) == 0 {
		return where + " looks OK: no congestion, no port down or flapping, no CRC errors, every switch passes its checks."
	}
	var b strings.Builder
	b.WriteString(where + " is not OK: " + strings.Join(bad, ", ") + ".")
	for _, l := range lines {
		b.WriteString("\n- " + l)
	}
	b.WriteString("\nCongestion, Fabrics and Switch health pages have the lists.")
	return b.String()
}

// downLines: the first ports down or flapping of a fabric_health answer.
func downLines(m map[string]any, most int) []string {
	var lines []string
	ps, _ := m["Problems"].([]any)
	for _, p := range ps {
		pm, _ := p.(map[string]any)
		if st := str0(pm, "State"); (st != portFlap && st != portDown) || len(lines) == most {
			continue
		}
		at := str0(pm, "Attached")
		if at == "" {
			at = "nothing logged in"
		}
		lines = append(lines, fmt.Sprintf("%s %s (%s): %s", str0(pm, "Switch"), str0(pm, "Port"), at, str0(pm, "Cause")))
	}
	return lines
}

// askFabric is the fabric a question names ("" for both).
func askFabric(has func(...string) bool) string {
	switch {
	case has("fabric a", "fabric-a"):
		return "A"
	case has("fabric b", "fabric-b"):
		return "B"
	}
	return ""
}

// vmHit is a search hit.
type vmHit struct{ Kind, Ref, Name, Page string }

// sameNamed keeps the VM hits named name, one per vCenter. When the
// question names one of their vCenters, only that one.
func sameNamed(hits []vmHit, name string, tokens []string) []vmHit {
	return sameNamedKind(hits, "vm", name, tokens)
}

// sameNamedKind is sameNamed for any kind with a vCenter in its ref (vm, host).
func sameNamedKind(hits []vmHit, kind, name string, tokens []string) []vmHit {
	var out []vmHit
	seen := map[string]bool{}
	for _, h := range hits {
		if h.Kind == kind && strings.EqualFold(h.Name, name) && !seen[h.Ref] {
			seen[h.Ref] = true
			out = append(out, h)
		}
	}
	for _, h := range out {
		vc, _, _ := strings.Cut(h.Ref, "/")
		for _, t := range tokens {
			if strings.EqualFold(t, vc) || strings.EqualFold(t, h.Ref) {
				return []vmHit{h}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out
}
