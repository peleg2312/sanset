package api

// More of Ask without a model: the objects a question names (short host
// names, WWPNs, datastores, storage groups, pools, systems), and the plain
// answers for them. Each reads the same API the page shows, so the numbers
// match the page; a name that repeats (VMs across vCenters, datastores
// across vCenters, groups and pools across arrays) gets one line per owner.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// askFound is what a question names: search's exact hits.
type askFound struct {
	hit    vmHit   // the longest exact hit
	all    []vmHit // every hit search gave (same-named twins)
	exact  []vmHit // every exact hit, any kind
	tokens []string
	near   map[string][]vmHit // token -> prefix hits when nothing matched exactly
}

// byKind is the exact hits of one kind.
func (f *askFound) byKind(kind string) []vmHit {
	var out []vmHit
	seen := map[string]bool{}
	for _, h := range f.exact {
		if h.Kind == kind && !seen[h.Ref] {
			seen[h.Ref] = true
			out = append(out, h)
		}
	}
	return out
}

var reWWPN = regexp.MustCompile(`^(?i:[0-9a-f]{2}(?::[0-9a-f]{2}){7}|[0-9a-f]{16})$`)

// shortName is a host name without its domain.
func shortName(n string) string { s, _, _ := strings.Cut(n, "."); return s }

// askFind runs search for each token of the question and keeps the hits
// that name it exactly: the VM or datastore name, a host by its full or
// short name, a host by one of its WWPNs.
func (s *Server) askFind(ctx context.Context, q string) askFound {
	f := askFound{tokens: reToken.FindAllString(q, -1), near: map[string][]vmHit{}}
	for _, tok := range f.tokens {
		if len(tok) < 4 || stopWords[strings.ToLower(tok)] {
			continue
		}
		v, err := s.get(ctx, "/api/search", url.Values{"q": {tok}, "limit": {"20"}}) // 14 vCenters may share a name
		if err != nil {
			continue
		}
		var hits []vmHit
		m, _ := v.(map[string]any)
		decodeInto(m["Hits"], &hits)
		f.all = append(f.all, hits...)
		wwpn := reWWPN.MatchString(tok)
		matched := false
		for _, h := range hits {
			exact := strings.EqualFold(h.Name, tok) ||
				h.Kind == "host" && (strings.EqualFold(shortName(h.Name), tok) || wwpn) ||
				h.Kind == "lun" && strings.EqualFold(toolNAA(tok), h.Name) // a bare or upper-case NAA
			if !exact {
				continue
			}
			matched = true
			f.exact = append(f.exact, h)
			if len(h.Name) > len(f.hit.Name) || f.hit.Ref == "" {
				f.hit = h
			}
		}
		if !matched {
			if f.hit.Ref == "" && len(hits) == 1 && hits[0].Kind != "port" {
				f.hit = hits[0] // a prefix only one object has
				f.exact = append(f.exact, hits[0])
			} else {
				f.near[tok] = hits
			}
		}
	}
	return f
}

// nameLike: a token that looks like an object name (has a digit, a dash or
// an underscore), not a number with a unit.
var reNumUnit = regexp.MustCompile(`(?i)^\d+(\.\d+)?(ms|s|m|h|d|w|gb|gib|tb|tib|%|k)?$`)

func nameLike(tok string) bool {
	if len(tok) < 4 || reNumUnit.MatchString(tok) {
		return false
	}
	return strings.ContainsAny(tok, "0123456789-_")
}

// askMissing is the answer when the question names something SANset does
// not know: never another object's answer, never "what is slow" instead.
func askMissing(f askFound, known func(string) bool) string {
	var miss []string
	var close []string
	for _, tok := range f.tokens {
		if !nameLike(tok) || known(tok) {
			continue
		}
		if _, ok := f.near[tok]; !ok {
			if len(tok) >= 4 && !stopWords[strings.ToLower(tok)] {
				// search failed or found exactly: not missing
				found := false
				for _, h := range f.exact {
					if strings.EqualFold(h.Name, tok) || strings.EqualFold(shortName(h.Name), tok) {
						found = true
					}
				}
				if found {
					continue
				}
			}
		}
		miss = append(miss, tok)
		for _, h := range f.near[tok] {
			if (h.Kind == "vm" || h.Kind == "host" || h.Kind == "datastore") && len(close) < 5 {
				close = append(close, h.Name+" ("+h.Ref[:max(0, strings.IndexByte(h.Ref, '/'))]+")")
			}
		}
	}
	if len(miss) == 0 {
		return ""
	}
	out := fmt.Sprintf("SANset knows no VM, host, datastore or LUN named %s.", strings.Join(miss, ", "))
	if len(close) > 0 {
		out += " Names that start like it: " + strings.Join(close, ", ") + "."
	} else {
		out += " Check the spelling, or search for part of the name."
	}
	return out
}

// decodeInto converts a decoded JSON value into a typed one.
func decodeInto(v any, out any) {
	b, err := json.Marshal(v)
	if err == nil {
		json.Unmarshal(b, out)
	}
}

// datastorePlain: the VMs and hosts on each datastore of that name (one per vCenter).
func datastorePlain(call askCall, dss []vmHit, pageOf func(vmHit) string) string {
	var b strings.Builder
	if len(dss) > 1 {
		fmt.Fprintf(&b, "%d datastores are named %s, one per vCenter:\n", len(dss), dss[0].Name)
	}
	for i, d := range dss[:min(len(dss), 6)] {
		naa := strings.TrimPrefix(pageOf(d), "/luns/")
		vc, _, _ := strings.Cut(d.Ref, "/")
		if naa == "" {
			fmt.Fprintf(&b, "- %s in %s: SANset does not know its device.\n", d.Name, vc)
			continue
		}
		m, ok := call("lun", map[string]any{"naa": naa})
		if !ok {
			return ""
		}
		vms := anyStrs(m["VMRefs"])
		line := fmt.Sprintf("%s in %s (%s): %s VMs", d.Name, vc, naa, commas(num0(m, "VMs")))
		if len(vms) > 0 {
			names := make([]string, 0, 8)
			for _, r := range vms[:min(len(vms), 8)] {
				_, n, _ := strings.Cut(r, "/")
				names = append(names, n)
			}
			line += " (" + strings.Join(names, ", ")
			if len(vms) > 8 {
				line += fmt.Sprintf(" and %d more", len(vms)-8)
			}
			line += ")"
		}
		line += fmt.Sprintf(", seen by %s hosts", commas(num0(m, "Hosts")))
		if a := str0(m, "Array"); a != "" {
			line += fmt.Sprintf(", PowerMax %s device %s in %s", a, str0(m, "Device"), str0(m, "Group"))
		} else if sys := str0(m, "System"); sys != "" {
			line += fmt.Sprintf(", PowerFlex %s volume %s", sys, str0(m, "Volume"))
		}
		line += "."
		if note := str0(m, "VMCountNote"); note != "" && strings.Contains(note, "check first") {
			line += " VMs with only a second disk there may be missing from the count."
		}
		if len(dss) > 1 {
			line = "- " + line
		}
		b.WriteString(line)
		if i < len(dss)-1 {
			b.WriteString("\n")
		}
	}
	if len(dss) > 6 {
		fmt.Fprintf(&b, "\n%d more in other vCenters.", len(dss)-6)
	}
	return strings.TrimSpace(b.String())
}

func anyStrs(v any) []string {
	l, _ := v.([]any)
	out := make([]string, 0, len(l))
	for _, x := range l {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// hostPlain: one host (each, when the name is in several vCenters).
func hostPlain(call askCall, hosts []vmHit, wwpn string) string {
	var b strings.Builder
	for i, h := range hosts[:min(len(hosts), 4)] {
		vc, name, _ := strings.Cut(h.Ref, "/")
		m, ok := call("host", map[string]any{"name": name, "vcenter": vc})
		if !ok {
			return ""
		}
		if i > 0 {
			b.WriteString("\n")
		}
		if wwpn != "" {
			fmt.Fprintf(&b, "%s is an HBA of ", wwpn)
		}
		fmt.Fprintf(&b, "%s (%s, cluster %s", name, vc, cmpOr(str0(m, "Cluster"), "none"))
		if fi := str0(m, "FI"); fi != "" {
			b.WriteString(", UCS " + fi)
		}
		fmt.Fprintf(&b, "): %s VMs, %s LUNs, %s HBAs", commas(num0(m, "VMs")), commas(num0(m, "LUNs")), commas(num0(m, "HBAs")))
		if w := anyStrs(m["WWPNs"]); len(w) > 0 {
			b.WriteString(" (" + strings.Join(w, ", ") + ")")
		}
		b.WriteString(".")
		if iss, _ := m["Issues"].([]any); len(iss) > 0 {
			fmt.Fprintf(&b, " %d path problem%s: %v.", len(iss), plural(len(iss)), issueText(iss[0]))
		}
	}
	if len(hosts) > 4 {
		fmt.Fprintf(&b, "\n%d more hosts of that name.", len(hosts)-4)
	}
	b.WriteString(" Ask \"what breaks if I reboot " + shortName(hosts[0].Name) + "\" for its maintenance impact.")
	return b.String()
}

func issueText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case map[string]any:
		for _, k := range []string{"Detail", "Text", "Title", "Kind"} {
			if s := str0(x, k); s != "" {
				return s
			}
		}
	}
	return fmt.Sprint(v)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// vmDisksPlain: which LUNs and datastores a VM uses (each VM of that name).
func vmDisksPlain(call askCall, vms []vmHit) string {
	var b strings.Builder
	if len(vms) > 1 {
		fmt.Fprintf(&b, "%d VMs are named %s. Add the vCenter to ask about one.\n", len(vms), vms[0].Name)
	}
	for _, h := range vms[:min(len(vms), 4)] {
		vc, name, _ := strings.Cut(h.Ref, "/")
		m, ok := call("vm", map[string]any{"name": name, "vcenter": vc})
		if !ok {
			return ""
		}
		// Where each device lives, from the VM's paths.
		where := map[string]string{}
		paths, _ := m["Paths"].([]any)
		for _, p := range paths {
			pm, _ := p.(map[string]any)
			naa := str0(pm, "NAA")
			if naa == "" || where[naa] != "" {
				continue
			}
			switch {
			case str0(pm, "Array") != "":
				w := "PowerMax " + str0(pm, "Array")
				if sg := anyStrs(pm["StorageGroups"]); len(sg) > 0 {
					w += " " + sg[0]
				}
				where[naa] = w
			case str0(pm, "PFSystem") != "":
				where[naa] = "PowerFlex " + str0(pm, "PFSystem") + " " + str0(pm, "PFVolume")
			case str0(pm, "NetAppSerial") != "":
				where[naa] = "NetApp"
			}
		}
		at := func(naa string) string {
			if w := where[naa]; w != "" {
				return naa + " on " + w
			}
			return naa
		}
		var parts []string
		dss, _ := m["Datastores"].([]any)
		for _, d := range dss {
			dm, _ := d.(map[string]any)
			naas := anyStrs(dm["NAAs"])
			p := "datastore " + str0(dm, "Name")
			if len(naas) > 0 {
				p += " (" + at(naas[0]) + ")"
			} else {
				p += " (NFS or no device known)"
			}
			parts = append(parts, p)
		}
		rdms := anyStrs(m["RDMs"])
		for _, r := range rdms[:min(len(rdms), 5)] {
			parts = append(parts, "RDM "+at(r))
		}
		if len(vms) > 1 {
			b.WriteString("- ")
		}
		fmt.Fprintf(&b, "%s in %s on host %s: %d datastore%s, %d RDM%s", name, vc, str0(m, "Host"), len(dss), plural(len(dss)), len(rdms), plural(len(rdms)))
		if len(parts) > 0 {
			b.WriteString(": " + strings.Join(parts, "; "))
		}
		if len(rdms) > 5 {
			fmt.Fprintf(&b, " and %d more RDMs", len(rdms)-5)
		}
		b.WriteString(".\n")
	}
	return strings.TrimSpace(b.String()) + " The VM page shows the whole path."
}

// slowPlain answers "what is slow right now" as Home does: slow VMs and
// their main causes (the estate), then storage off its normal.
func slowPlain(call askCall, tokens []string) string {
	e, ok := call("slow_now", map[string]any{"limit": 5})
	if !ok {
		return ""
	}
	// "Why is array 0009 slow": that array's row of the estate.
	arrs, _ := e["Arrays"].([]any)
	serials := map[string]bool{}
	for _, a := range arrs {
		am, _ := a.(map[string]any)
		serials[str0(am, "Array")] = true
	}
	for _, tok := range tokens {
		sys := matchSystem(tok, serials)
		if sys == "" {
			continue
		}
		for _, a := range arrs {
			am, _ := a.(map[string]any)
			if str0(am, "Array") != sys {
				continue
			}
			out := fmt.Sprintf("PowerMax %s: %s of %s storage groups slow now, %s IOPS, front-end directors up to %.0f%% busy.",
				sys, commas(num0(am, "SlowGroups")), commas(num0(am, "Groups")), commas(num0(am, "IOPS")), num0(am, "Busy"))
			if w := str0(am, "Worst"); w != "" && num0(am, "SlowGroups") > 0 {
				out += fmt.Sprintf(" The worst group is %s at %.1f ms.", w, num0(am, "WorstNow"))
			}
			switch str0(am, "Cause") {
			case "director":
				out += " The cause is the front end: a director is over its busy limit, so every group on its ports waits."
			case "array":
				out += " Many groups are slow at once, so the cause is array-wide (back end, pool or cache), not one group."
			case "group":
				out += " Only some groups are slow: ask \"why is <group> slow\" for one."
			}
			return out + " Ask \"VMs on array " + sys + " slower than 5 ms\" for the VMs."
		}
	}
	var b strings.Builder
	n := num0(e, "SlowTotal")
	capped, _ := e["SlowCapped"].(bool)
	switch {
	case e["VMsUnknown"] == true:
		b.WriteString("Slow VMs are not known now: Aria did not answer.")
	case n == 0:
		b.WriteString("No VM is slow now.")
	default:
		plus := ""
		if capped {
			plus = "+"
		}
		fmt.Fprintf(&b, "%s%s VMs are slow now (write latency over %.0f ms and well above their normal).", commas(n), plus, num0(e, "SlowMs"))
		causes, _ := e["Causes"].([]any)
		type c struct {
			n    float64
			text string
		}
		var cs []c
		for _, x := range causes {
			cm, _ := x.(map[string]any)
			if str0(cm, "Kind") == "host" || num0(cm, "Count") == 0 {
				continue
			}
			cs = append(cs, c{num0(cm, "Count"), causeLabel(cm)})
		}
		sort.SliceStable(cs, func(i, j int) bool { return cs[i].n > cs[j].n })
		if len(cs) > 0 {
			b.WriteString(" Most are on:")
			for _, x := range cs[:min(len(cs), 5)] {
				fmt.Fprintf(&b, "\n- %s: %s VMs", x.text, commas(x.n))
			}
		}
		if sl, _ := e["Slow"].([]any); len(sl) > 0 {
			b.WriteString("\nThe slowest:")
			for _, x := range sl[:min(len(sl), 5)] {
				vm, _ := x.(map[string]any)
				fmt.Fprintf(&b, "\n- %s (%s): %.1f ms", str0(vm, "Name"), str0(vm, "VC"), num0(vm, "Now"))
			}
		}
	}
	if as := str0(e, "VMsAsOf"); as != "" {
		if t, err := time.Parse(time.RFC3339, as); err == nil {
			fmt.Fprintf(&b, "\nAs of %s (Aria is behind).", t.Local().Format("15:04 MST"))
		}
	}
	b.WriteString("\nAsk \"why is <VM> slow\" for one VM.")
	return b.String()
}

// causeLabel names a slow-VM cause as Home does.
func causeLabel(cm map[string]any) string {
	plat := map[string]string{"powermax": "PowerMax", "powerflex": "PowerFlex", "ontap": "NetApp"}[str0(cm, "Platform")]
	arr := str0(cm, "Array")
	switch str0(cm, "Kind") {
	case "array":
		return strings.TrimSpace(plat + " " + arr)
	case "group":
		return fmt.Sprintf("storage group %s on %s %s", str0(cm, "Group"), plat, arr)
	case "director":
		return fmt.Sprintf("front-end director on PowerMax %s", arr)
	case "writepend":
		return fmt.Sprintf("cache write pending on PowerMax %s", arr)
	case "srdf":
		return fmt.Sprintf("SRDF/S group %s on PowerMax %s", str0(cm, "Group"), arr)
	}
	k := str0(cm, "Key")
	if kind, what, ok := strings.Cut(k, ":"); ok && arr == "" {
		return kind + " " + strings.ReplaceAll(what, "-", " ")
	}
	return cmpOr(strings.TrimSpace(plat+" "+arr), k)
}

// sgPlain: one storage group name, on every array that has it: latency now
// against its normal and who is hurting it (the Contention answer).
func (s *Server) sgPlain(ctx context.Context, call askCall, sgs []vmHit) string {
	var b strings.Builder
	if len(sgs) > 1 {
		fmt.Fprintf(&b, "%d storage groups are named %s, one per array:\n", len(sgs), sgs[0].Name)
	}
	for _, h := range sgs[:min(len(sgs), 4)] {
		u, _ := url.Parse(h.Ref)
		array, group, _ := strings.Cut(u.Query().Get("group"), "/")
		if array == "" {
			continue
		}
		line := fmt.Sprintf("%s on PowerMax %s", group, array)
		key := array + "/" + group
		if v, err := s.get(ctx, "/api/groupstats", url.Values{"g": {key}}); err == nil {
			gm, _ := v.(map[string]any)
			st, _ := gm[key].(map[string]any)
			if w, ok := st["Write"].(float64); ok {
				line += fmt.Sprintf(": writes %.1f ms", w)
				if nm, ok := st["Normal"].(float64); ok && nm > 0 {
					if nd := num0(st, "NormalDays"); nd >= 28 {
						line += fmt.Sprintf(" (normal %.1f ms)", nm)
					} else {
						line += fmt.Sprintf(" (24 h median %.1f ms; no 4-week normal yet)", nm)
					}
				}
				if r, ok := st["Read"].(float64); ok {
					line += fmt.Sprintf(", reads %.1f ms", r)
				}
				if io, ok := st["IOPS"].(float64); ok {
					line += fmt.Sprintf(", %s IOPS", commas(io))
				}
			} else {
				line += ": no latency for it now"
			}
		}
		if m, ok := call("who_is_hurting", map[string]any{"kind": "sg", "array": array, "sg": group}); ok {
			if t := str0(m, "Title"); t != "" && str0(m, "Verdict") != "nodata" {
				line += ". " + strings.TrimSuffix(t, ".")
				if sus, _ := m["Suspects"].([]any); len(sus) > 0 {
					var names []string
					for _, x := range sus[:min(len(sus), 3)] {
						sm, _ := x.(map[string]any)
						names = append(names, cmpOr(str0(sm, "Name"), str0(sm, "Object")))
					}
					line += " (rose first: " + strings.Join(names, ", ") + ")"
				}
			}
		}
		if len(sgs) > 1 {
			line = "- " + line
		}
		b.WriteString(line + ".\n")
	}
	return strings.TrimSpace(b.String())
}

// capPool is one pool of the capacity answer.
type capPool struct {
	Platform, Array, Name string
	Used, Total           float64
	DaysLeft              *float64
	Stale                 bool
	AgeHours              int
}

func (p capPool) usedPct() float64 { return 100 * p.Used / math.Max(p.Total, 1) }

func (p capPool) line() string {
	plat := map[string]string{"powermax": "PowerMax", "powerflex": "PowerFlex", "ontap": "NetApp"}[p.Platform]
	out := fmt.Sprintf("%s on %s %s: %.0f%% used (%s of %s)", p.Name, plat, p.Array, p.usedPct(), tib(p.Used), tib(p.Total))
	switch {
	case p.usedPct() >= 100*poolFullCrit:
		out += ", full now"
	case p.DaysLeft != nil:
		out += fmt.Sprintf(", %.0f days left at its growth", *p.DaysLeft)
	default:
		out += ", no growth trend"
	}
	if o := (Pool{Stale: p.Stale, AgeHours: p.AgeHours}).oldNote(); o != "" {
		out += " (" + o + ")"
	}
	return out
}

// capacityPlain answers pool questions from the Capacity page's numbers:
// a named pool (on every system that has one of that name), a named
// system's pools, or the pools that are full or fill within 90 days.
func capacityPlain(call askCall, tokens []string) string {
	m, ok := call("capacity", map[string]any{"limit": 500})
	if !ok {
		return ""
	}
	var pools []capPool
	decodeInto(m["Pools"], &pools)
	if len(pools) == 0 {
		return "SANset has no pool capacity yet."
	}
	systems := map[string]bool{}
	for _, p := range pools {
		systems[p.Array] = true
	}
	var wantPool, wantSys []string
	for _, t := range tokens {
		for _, p := range pools {
			if strings.EqualFold(p.Name, t) && !slices.Contains(wantPool, p.Name) {
				wantPool = append(wantPool, p.Name)
			}
		}
		if sys := matchSystem(t, systems); sys != "" && !slices.Contains(wantSys, sys) {
			wantSys = append(wantSys, sys)
		}
	}
	var sel []capPool
	for _, p := range pools {
		if (len(wantPool) == 0 || slices.Contains(wantPool, p.Name)) && (len(wantSys) == 0 || slices.Contains(wantSys, p.Array)) {
			sel = append(sel, p)
		}
	}
	fullest := func(ps []capPool) {
		sort.SliceStable(ps, func(i, j int) bool { return ps[i].usedPct() > ps[j].usedPct() })
	}
	var b strings.Builder
	if len(wantPool) > 0 || len(wantSys) > 0 {
		if len(sel) == 0 {
			return fmt.Sprintf("SANset has no pool %s on %s.", strings.Join(wantPool, ", "), strings.Join(wantSys, ", "))
		}
		fullest(sel)
		if len(wantPool) > 0 && len(wantSys) == 0 && len(sel) > 1 {
			fmt.Fprintf(&b, "%d pools are named %s. The fullest:", len(sel), strings.Join(wantPool, ", "))
		} else if len(sel) > 1 {
			fmt.Fprintf(&b, "%d pools:", len(sel))
		}
		for _, p := range sel[:min(len(sel), 8)] {
			if len(sel) > 1 {
				b.WriteString("\n- ")
			}
			b.WriteString(p.line())
		}
		if len(sel) > 8 {
			fmt.Fprintf(&b, "\n%d more; name the array or system to see one.", len(sel)-8)
		} else if len(sel) == 1 {
			b.WriteString(".")
		}
		return b.String()
	}
	var full, soon []capPool
	for _, p := range pools {
		switch {
		case p.usedPct() >= 100*poolFullWarn:
			full = append(full, p)
		case p.DaysLeft != nil && *p.DaysLeft <= 90:
			soon = append(soon, p)
		}
	}
	if len(full) == 0 && len(soon) == 0 {
		return fmt.Sprintf("No pool is over %.0f%% used, and none is on track to be full within 90 days at its current growth (%d pools).", 100*poolFullWarn, len(pools))
	}
	fullest(full)
	if len(full) > 0 {
		fmt.Fprintf(&b, "%d pools are over %.0f%% used now:", len(full), 100*poolFullWarn)
		for _, p := range full[:min(len(full), 8)] {
			b.WriteString("\n- " + p.line())
		}
		if len(full) > 8 {
			fmt.Fprintf(&b, "\n- and %d more", len(full)-8)
		}
	}
	sort.SliceStable(soon, func(i, j int) bool { return *soon[i].DaysLeft < *soon[j].DaysLeft })
	if len(soon) > 0 {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "%d more will be full within 90 days at their current growth:", len(soon))
		for _, p := range soon[:min(len(soon), 8)] {
			b.WriteString("\n- " + p.line())
		}
	} else {
		b.WriteString("\nNo other pool is on track to be full within 90 days.")
	}
	b.WriteString("\nThe Capacity page has every pool.")
	return b.String()
}

// matchSystem is the array, PowerFlex system or NetApp cluster a token
// names: the whole name, or the end of a PowerMax serial ("0009", "…0009")
// when only one array ends so.
func matchSystem(tok string, systems map[string]bool) string {
	t := strings.TrimLeft(strings.ToLower(tok), "…")
	for s := range systems {
		if strings.EqualFold(s, t) {
			return s
		}
	}
	if len(t) < 3 || strings.Trim(t, "0123456789") != "" {
		return ""
	}
	found := ""
	for s := range systems {
		if len(s) == 12 && strings.Trim(s, "0123456789") == "" && strings.HasSuffix(s, t) {
			if found != "" {
				return "" // two arrays end so: not a guess
			}
			found = s
		}
	}
	return found
}

// busiestPlain ranks arrays by front-end IOPS now (PowerMax: front-end
// directors, PowerFlex: pools), the last 15 minutes.
func (s *Server) busiestPlain(ctx context.Context, n int, groups bool) string {
	if s.Metrics == nil {
		return "The metrics store is not configured, so SANset has no IOPS."
	}
	end := time.Now()
	type row struct {
		label string
		v     float64
	}
	var rows []row
	var errs []string
	queries := []struct{ q, label, key string }{
		{`sum by (array) (last_over_time(sanset_powermax_fe_director_host_ios[15m]))`, "PowerMax", "array"},
		{`sum by (system) (last_over_time(sanset_powerflex_pool_read_iops[15m])) + sum by (system) (last_over_time(sanset_powerflex_pool_write_iops[15m]))`, "PowerFlex", "system"},
	}
	head := "Busiest arrays by host IOPS, last 15 minutes (PowerMax front end, PowerFlex pools):"
	if groups {
		queries = queries[:1]
		queries[0].q = fmt.Sprintf(`topk(%d, max by (array, id) (last_over_time(sanset_powermax_storage_group_host_ios[15m])))`, n)
		queries[0].key = "id"
		head = "Busiest PowerMax storage groups by host IOPS, last 15 minutes:"
	}
	for _, c := range queries {
		ser, err := s.Metrics.QueryRange(ctx, c.q, end, end, time.Minute)
		if err != nil {
			errs = append(errs, c.label)
			continue
		}
		for _, x := range ser {
			if len(x.Points) == 0 || math.IsNaN(x.Points[len(x.Points)-1][1]) {
				continue
			}
			label := c.label + " " + x.Labels[c.key]
			if groups {
				label = x.Labels["id"] + " on PowerMax " + x.Labels["array"]
			}
			rows = append(rows, row{label, x.Points[len(x.Points)-1][1]})
		}
	}
	if len(rows) == 0 {
		if len(errs) > 0 {
			return "The metrics database did not answer, so SANset cannot rank the arrays now."
		}
		return "SANset has no array IOPS from the last 15 minutes."
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].v > rows[j].v })
	var b strings.Builder
	b.WriteString(head)
	for i, r := range rows[:min(len(rows), n)] {
		fmt.Fprintf(&b, "\n%d. %s: %s IOPS", i+1, r.label, commas(r.v))
	}
	if len(errs) > 0 {
		b.WriteString("\nNot read: " + strings.Join(errs, ", ") + " (the metrics database did not answer).")
	}
	if !groups {
		b.WriteString("\nNetApp clusters are not ranked here; see Grafana's Harvest dashboards.")
	}
	return b.String()
}

// estateCounts answers "how many VMs/LUNs/hosts" from the estate summary.
func estateCounts(call askCall, has func(...string) bool) string {
	m, ok := call("estate_summary", map[string]any{})
	if !ok {
		return ""
	}
	sum, _ := m["Summary"].(map[string]any)
	if sum == nil {
		sum = m
	}
	type c struct {
		words     []string
		key, noun string
	}
	all := []c{{[]string{"vm", "virtual machine"}, "VMs", "VMs"}, {[]string{"host", "esx"}, "Hosts", "ESXi hosts"},
		{[]string{"lun", "device"}, "LUNs", "LUNs and devices"}, {[]string{"datastore"}, "Datastores", "datastores"},
		{[]string{"cluster"}, "Clusters", "clusters"}, {[]string{"vcenter"}, "VCenters", "vCenters"}}
	var parts []string
	for _, x := range all {
		if has(x.words...) {
			parts = append(parts, fmt.Sprintf("%s %s", commas(num0(sum, x.key)), x.noun))
		}
	}
	if len(parts) == 0 {
		for _, x := range all {
			parts = append(parts, fmt.Sprintf("%s %s", commas(num0(sum, x.key)), x.noun))
		}
	}
	return "SANset maps " + strings.Join(parts, ", ") + "."
}

// replicationPlain: replication problems first, as the Replication page.
func replicationPlain(call askCall) string {
	m, ok := call("replication_health", map[string]any{"limit": 5})
	if !ok {
		return ""
	}
	var parts []string
	for _, k := range []struct{ key, noun string }{{"SRDF", "SRDF groups"}, {"SnapMirror", "SnapMirror relationships"}, {"Snapshots", "snapshot sets"}} {
		t, _ := m[k.key].(map[string]any)
		if n := num0(t, "Crit") + num0(t, "Warn"); n > 0 {
			parts = append(parts, fmt.Sprintf("%s of %s %s (%s critical)", commas(n), commas(num0(t, "Total")), k.noun, commas(num0(t, "Crit"))))
		}
	}
	items, _ := m["Items"].([]any)
	if len(parts) == 0 || len(items) == 0 {
		return "No SRDF pair, SnapMirror relationship or snapshot set has a problem now."
	}
	var b strings.Builder
	b.WriteString("Replication problems: " + strings.Join(parts, ", ") + ". The worst:")
	for _, r := range items[:min(len(items), 5)] {
		rm, _ := r.(map[string]any)
		fmt.Fprintf(&b, "\n- %s %s %s: %s", str0(rm, "Platform"), str0(rm, "System"), str0(rm, "Object"), strings.TrimSuffix(cmpOr(str0(rm, "Text"), str0(rm, "Problem")), "."))
	}
	b.WriteString("\nThe Replication page lists them all.")
	return b.String()
}

// ransomPlain: the Ransomware signals page in a few lines.
func ransomPlain(call askCall) string {
	m, ok := call("ransomware_signals", map[string]any{})
	if !ok {
		return ""
	}
	sig, watch := num0(m, "Signals"), num0(m, "Watch")
	var b strings.Builder
	if sig == 0 && watch == 0 {
		b.WriteString("No PowerMax storage group shows a ransomware signal (no jump in data that does not reduce).")
	} else {
		fmt.Fprintf(&b, "%s storage groups show a signal and %s are on watch (their unreducible share jumped against their 2-week normal):", commas(sig), commas(watch))
		gs, _ := m["Groups"].([]any)
		for _, g := range gs[:min(len(gs), 5)] {
			gm, _ := g.(map[string]any)
			fmt.Fprintf(&b, "\n- %s on PowerMax %s (%s): %s", str0(gm, "SG"), str0(gm, "Array"), str0(gm, "Status"), strings.TrimSuffix(str0(gm, "Why"), "."))
		}
	}
	if oc, _ := m["ONTAPCounts"].(map[string]any); len(oc) > 0 {
		if off := num0(oc, "off"); off > 0 {
			fmt.Fprintf(&b, "\n%s NetApp SAN volumes have ARP off.", commas(off))
		}
	}
	if ev, _ := m["Events"].([]any); len(ev) > 0 {
		fmt.Fprintf(&b, "\n%d ARP events; the page lists them.", len(ev))
	}
	b.WriteString("\nThe Ransomware signals page has the evidence.")
	return b.String()
}

func nonEmpty(ss ...string) []string {
	var out []string
	for _, s := range ss {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// askKnown tells whether a token names something search does not index
// but Ask knows: a switch, fabric, PowerFlex system, SDS, pool or array.
func (s *Server) askKnown(ctx context.Context) func(string) bool {
	known := map[string]bool{}
	if ref, err := s.Snaps.Acquire(); err == nil {
		if n, err := ref.Snap.PlanNames(ctx); err == nil {
			for _, m := range []map[string]string{n.Switches, n.PFSystems, n.Domains} {
				for k, v := range m {
					known[strings.ToLower(k)], known[strings.ToLower(v)] = true, true
				}
			}
			for _, m := range []map[string][]string{n.SDSs, n.PDs, n.Pools, n.Clusters, n.ArrayPorts} {
				for k := range m {
					known[strings.ToLower(k)] = true
				}
			}
			for a := range n.Arrays {
				known[strings.ToLower(a)] = true
			}
		}
		ref.Release()
	}
	return func(tok string) bool {
		t := strings.ToLower(tok)
		if known[t] {
			return true
		}
		if sys, name, ok := strings.Cut(t, "/"); ok { // pflex-01/sds-03, mds-a02/fc1/4
			return known[sys] || known[name]
		}
		return false
	}
}

// askHelp is the answer when SANset cannot tell what the question asks.
const askHelp = "Without an AI model SANset answers these by keywords: why is <VM> slow, what is slow now, what breaks if I reboot <host, switch, port, FI or fabric A/B>, " +
	"can I remove <NAA>, which VMs use datastore <name>, which LUNs does <VM> use, how full is pool <name>, what changed since yesterday, what happened overnight, " +
	"is the fabric OK, what can I reclaim, top 10 busiest arrays, and lists like \"VMs on array <serial> slower than 10 ms\"."
