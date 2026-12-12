package api

// Health score (docs/health-score.md): a 0-100 score per PowerMax array,
// PowerFlex system, NetApp cluster, MDS switch and ESXi host, in the style of
// Dell CloudIQ. Each object starts at 100 and every open issue deducts by its
// severity (critical 30, warning 10, info 2; floor 0). Issues fall in five
// categories; the score's colour is that of its worst category, so one
// critical issue shows red even when the number is still 70.
//
// Built only from what SANset already knows: the same cached answers the
// estate, Insights, Capacity, Noisy neighbours, Replication, Congestion,
// Optics, Switch health and Fabric pages use, plus the SAN health check
// findings in the topology. No extra source call and, when those answers are
// warm, no extra VictoriaMetrics query. Stale data marks a score uncertain;
// it never lowers it.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// Object kinds.
const (
	hkPowerMax  = "powermax"
	hkPowerFlex = "powerflex"
	hkNetApp    = "netapp"
	hkSwitch    = "switch"
	hkHost      = "host"
)

var healthKinds = []struct{ Kind, Label string }{
	{hkPowerMax, "PowerMax arrays"}, {hkPowerFlex, "PowerFlex systems"}, {hkNetApp, "NetApp clusters"},
	{hkSwitch, "MDS switches"}, {hkHost, "ESXi hosts"},
}

// Categories, in display order.
const (
	catPerf   = "performance"
	catCap    = "capacity"
	catConfig = "configuration"
	catProt   = "protection"
	catComp   = "components"
)

var healthCats = []string{catPerf, catCap, catConfig, catProt, catComp}

// Points each open issue deducts, by severity.
var sevPoints = map[string]int{"crit": 30, "warn": 10, "info": 2}

// Pool used share that is critical (Home lists it whatever its growth) and warning.
const (
	poolFullCrit = 0.95
	poolFullWarn = 0.85
)

// Colour bands (CloudIQ): good 95-100, fair 71-94, poor 0-70.
const (
	healthGood = 95
	healthFair = 71
)

// HealthDeduction is one open issue and what it costs.
type HealthDeduction struct {
	Category string // performance | capacity | configuration | protection | components
	Severity string // crit | warn | info
	Points   int
	Rule     string // what found it: slow_storage, pool_runway, srdf, congestion, check:<id>, ...
	Title    string // short
	Detail   string // one line for people
	Link     string // the UI page that shows it
	// Triage: who acknowledged or owns a check finding (docs/triage.md).
	Triage *TriageState `json:",omitempty"`
	// subject is the object the deduction is about ("Pool SP_ESX"), for the
	// neutral title of a detective game day (blindHealth).
	subject string
}

// HealthCategory is one category's own score.
type HealthCategory struct {
	Name   string
	Score  int
	Issues int
	// NotRead: nothing of this category is read for the object (components
	// of an array whose alerts SANset cannot read): not a clean 100.
	NotRead bool `json:",omitempty"`
}

// HealthScore is one object's score.
type HealthScore struct {
	Kind, Name string
	Label      string // "PowerMax 000197900412", the host name, ...
	Link       string // the object's own page, when there is one
	Score      int
	Color      string // good | fair | poor: its worst category's band
	Worst      string // worst category ("" when nothing is open)
	Categories []HealthCategory
	Issues     int
	Top        string            // the costliest issue's title
	Uncertain  bool              // some of its data is stale or was not read: the score may be too good
	Note       string            // why it is uncertain
	Deductions []HealthDeduction `json:",omitempty"` // worst first; drill-down only
}

// band is the colour of a (category) score.
func band(score int) string {
	switch {
	case score >= healthGood:
		return "good"
	case score >= healthFair:
		return "fair"
	}
	return "poor"
}

// scoreObject totals deductions. Pure: the scoring rules in one place.
func scoreObject(ds []HealthDeduction) (score int, cats []HealthCategory, color, worst string) {
	lost := map[string]int{}
	n := map[string]int{}
	total := 0
	for _, d := range ds {
		lost[d.Category] += d.Points
		n[d.Category]++
		total += d.Points
	}
	score = max(0, 100-total)
	low := 101
	for _, c := range healthCats {
		cs := max(0, 100-lost[c])
		cats = append(cats, HealthCategory{Name: c, Score: cs, Issues: n[c]})
		if n[c] > 0 && cs < low {
			low, worst = cs, c
		}
	}
	color = "good"
	if worst != "" {
		color = band(low)
	}
	return score, cats, color, worst
}

// topIssue is the costliest issue of the worst category (ds is sorted costliest
// first), so the list's Worst and Top issue columns name the same thing: several
// small protection issues can make protection the worst category while one
// performance issue is the single costliest.
func topIssue(ds []HealthDeduction, worst string) string {
	for _, d := range ds {
		if d.Category == worst {
			return d.Title
		}
	}
	if len(ds) > 0 {
		return ds[0].Title
	}
	return ""
}

// storageCheckCat is the category of each storage-area check: two owners on
// one volume is data protection (Home lists it), the rest configuration.
var storageCheckCat = map[string]string{"volume_two_owners": catProt}

// storageFindings charges storage-area check findings to the arrays and
// systems they name (refs array:, pflex:, ontap:), one deduction per system
// and check.
func storageFindings(meta map[string]topology.Check, fs []topology.Finding, add func(kind, name string, d HealthDeduction)) {
	type grp struct {
		kind, name string
		c          topology.Check
		first      topology.Finding
		n          int
	}
	g := map[string]*grp{}
	var order []string
	for _, f := range fs {
		c := meta[f.Check]
		if c.Area != "storage" {
			continue
		}
		for _, r := range f.Refs {
			k, v, _ := strings.Cut(r, ":")
			kind := map[string]string{"array": hkPowerMax, "pflex": hkPowerFlex, "ontap": hkNetApp}[k]
			if kind == "" || v == "" {
				continue
			}
			key := kind + "\x00" + v + "\x00" + c.ID
			if g[key] == nil {
				g[key] = &grp{kind: kind, name: v, c: c, first: f}
				order = append(order, key)
			}
			g[key].n++
		}
	}
	for _, k := range order {
		x := g[k]
		title := x.c.Title
		if x.n > 1 {
			title = fmt.Sprintf("%s (%d)", title, x.n)
		}
		add(x.kind, x.name, HealthDeduction{Category: cmp.Or(storageCheckCat[x.c.ID], catConfig), Severity: x.c.Severity, Rule: "check:" + x.c.ID,
			Title: title, Detail: x.first.Object + ": " + x.first.Detail, Link: "/checks?open=" + x.c.ID})
	}
}

// healthInputs are the cached answers a score is built from. A nil field
// was not read (no metrics store, or its load failed: see notes).
type healthInputs struct {
	objs     *topology.HealthObjects
	arrays   map[string]string // PowerMax serial -> Unisphere source
	pflex    map[string]string // PowerFlex system -> source
	ontap    map[string]string // NetApp cluster -> "harvest" (topology, from Harvest's labels)
	switches []topology.Switch
	findings []topology.Finding // open ones (ignored findings left out)
	tri      func(topology.Finding) *TriageState
	est      *Estate
	ins      *insightsResp
	capr     *capacityResp
	neigh    *neighboursResp
	napress  *naPressureResp // NetApp headroom and consistency points (netapp_pressure.go)
	nabox    *naBox          // NetApp disks, aggregate and RAID state, takeover (netapp_box.go)
	navol    *naVolFill      // NetApp LUN volumes that fill (netapp_volfill.go)
	repl     *replSet
	cong     *congestionResp
	opt      *opticsResp
	sh       *switchHealthResp
	fab      *FabricHealth
	fresh    *freshnessResp
	notes    map[string][]string // kind -> what could not be read
	dell     *dellHealthIn       // PowerMax alerts, PowerFlex MDM/SDS/disk states (dell_alerts.go)
}

type healthSet struct {
	all    []*HealthScore // worst first
	by     map[string]*HealthScore
	errors []string
}

func hkey(kind, name string) string { return kind + "\x00" + name }

// buildHealth applies the rules. Pure, for tests.
func buildHealth(in healthInputs) *healthSet {
	set := &healthSet{by: map[string]*HealthScore{}}
	obj := func(kind, name string) *HealthScore {
		if name == "" {
			return nil
		}
		k := hkey(kind, name)
		if o := set.by[k]; o != nil {
			return o
		}
		o := &HealthScore{Kind: kind, Name: name, Label: name}
		switch kind {
		case hkPowerMax:
			o.Label = "PowerMax " + name
		case hkPowerFlex:
			o.Label = "PowerFlex " + name
		case hkNetApp:
			o.Label = "NetApp " + name
		case hkSwitch:
			o.Link = "/fabric/" + url.PathEscape(name)
		case hkHost:
			if vc, h, ok := strings.Cut(name, "/"); ok {
				o.Label = h
				o.Link = "/hosts/" + url.PathEscape(vc) + "/" + url.PathEscape(h)
			}
		}
		set.by[k] = o
		return o
	}
	add := func(kind, name string, d HealthDeduction) {
		if o := obj(kind, name); o != nil {
			d.Points = sevPoints[d.Severity]
			o.Deductions = append(o.Deductions, d)
		}
	}
	plat := map[string]string{"powermax": hkPowerMax, "PowerMax": hkPowerMax, "powerflex": hkPowerFlex,
		"ontap": hkNetApp, "NetApp": hkNetApp, "netapp": hkNetApp}

	// Every known object, so a clean one shows 100.
	if in.objs != nil {
		for h := range in.objs.Hosts {
			obj(hkHost, h)
		}
	}
	for a := range in.arrays {
		obj(hkPowerMax, a)
	}
	for p := range in.pflex {
		obj(hkPowerFlex, p)
	}
	for c := range in.ontap {
		obj(hkNetApp, c)
	}
	for _, sw := range in.switches {
		obj(hkSwitch, sw.Name)
	}
	if in.capr != nil {
		for _, p := range in.capr.Pools {
			if k := plat[p.Platform]; k != "" {
				obj(k, p.Array)
			}
		}
	}

	// Arrays: slow storage (the one slow rule Home and Insights use, all of
	// them, not the 15 shown).
	if in.ins != nil {
		type tally struct {
			n     int
			worst OffNormal
		}
		t := map[string]*tally{}
		var order []string
		for _, o := range in.ins.offAll {
			k := o.Kind + "\x00" + o.System
			x := t[k]
			if x == nil {
				x = &tally{worst: o}
				t[k] = x
				order = append(order, k)
			}
			x.n++
			if o.Ratio > x.worst.Ratio || x.worst.NoNormal && !o.NoNormal || x.worst.NoNormal && o.NowMs > x.worst.NowMs {
				x.worst = o
			}
		}
		fam := map[string]struct{ kind, what, link string }{
			"sg":    {hkPowerMax, "storage group", "/luns?slow=1&array="},
			"pflex": {hkPowerFlex, "volume", "/"},
			"ontap": {hkNetApp, "volume", "/"},
		}
		for _, k := range order {
			x := t[k]
			f, ok := fam[x.worst.Kind]
			if !ok {
				continue
			}
			sev := "warn"
			if x.n >= 3 || x.worst.Ratio >= 2*in.ins.SlowRatio {
				sev = "crit"
			}
			link := f.link
			if x.worst.Kind == "sg" {
				link += url.QueryEscape(x.worst.System)
			}
			title := fmt.Sprintf("%s slow", nWord(x.n, f.what))
			// The same numbers in the same words as the array page's table
			// and the object pages (normal.go: one normal, written alike).
			detail := fmt.Sprintf("%s: %s write latency, %s its normal %s", x.worst.ID, msWords(x.worst.NowMs), ratioText(x.worst.Ratio), msWords(x.worst.NormalMs))
			if x.worst.NoNormal {
				detail = fmt.Sprintf("%s: %s write latency, normal not known yet", x.worst.ID, msWords(x.worst.NowMs))
			}
			add(f.kind, x.worst.System, HealthDeduction{Category: catPerf, Severity: sev, Rule: "slow_storage", Title: title, Link: link, Detail: detail})
		}
	}

	// Arrays: a front end, SRP or pool under stress (Noisy neighbours).
	if in.neigh != nil {
		for _, r := range in.neigh.Resources {
			if r.Stress == nil || (!r.Stress.Warn && !r.Stress.Bad) {
				continue
			}
			kind := plat[r.Platform]
			if kind == "" {
				continue
			}
			sev := "warn"
			if r.Stress.Bad {
				sev = "crit"
			}
			cat := catPerf
			if strings.Contains(strings.ToLower(r.Stress.Label), "rebuild") {
				cat = catComp
			}
			what := map[string]string{"director": "FE director", "port": "FE port", "array": "Array", "pool": "Pool"}[r.Kind]
			title := strings.TrimSpace(what + " " + r.ID + " busy")
			switch {
			case cat == catComp:
				title = strings.TrimSpace("Pool " + r.ID + " rebuilding")
			case r.ID == "":
				title = r.Stress.Label + " high"
			}
			detail := fmt.Sprintf("%s %s", r.Stress.Label, unitText(r.Stress.Now, r.Stress.Unit))
			if r.Stress.Normal > 0 {
				detail += ", normal " + unitText(r.Stress.Normal, r.Stress.Unit)
			}
			if r.VictimsTotal > 0 {
				detail += fmt.Sprintf("; %d slowed", r.VictimsTotal)
			}
			add(kind, r.System, HealthDeduction{Category: cat, Severity: sev, Rule: "stress_" + r.Kind, Title: title, Detail: detail, Link: "/neighbours",
				subject: strings.TrimSpace(map[string]string{"director": "FE director", "port": "FE port", "array": "Array", "pool": "Pool"}[r.Kind] + " " + r.ID)})
		}
	}

	// NetApp: nodes and aggregates past their optimal point, CP trouble (netapp_pressure.go).
	naPressureDeductions(in.napress, add)
	naBoxDeductions(in.nabox, add)
	naVolDeductions(in.navol, add)

	// Arrays: pools filling up (Capacity's trend line).
	if in.capr != nil {
		for _, p := range in.capr.Pools {
			kind := plat[p.Platform]
			if kind == "" {
				continue
			}
			sev, detail := "", ""
			used := 0.0
			if p.Total > 0 {
				used = p.Used / p.Total
			}
			switch {
			case p.DaysLeft != nil && *p.DaysLeft <= 30:
				sev, detail = "crit", fmt.Sprintf("full in %.0f days at its growth (%.0f%% used)", *p.DaysLeft, used*100)
			case used >= poolFullCrit:
				sev, detail = "crit", fmt.Sprintf("%.0f%% used", used*100)
			case p.DaysLeft != nil && *p.DaysLeft <= 90:
				sev, detail = "warn", fmt.Sprintf("full in %.0f days at its growth (%.0f%% used)", *p.DaysLeft, used*100)
			case used >= poolFullWarn:
				sev, detail = "warn", fmt.Sprintf("%.0f%% used", used*100)
			}
			if sev != "" {
				detail += oldTail(p)
				title := "Pool " + p.Name + " filling up"
				if used >= poolFullCrit {
					title = fmt.Sprintf("Pool %s %.0f%% full", p.Name, used*100)
				}
				add(kind, p.Array, HealthDeduction{Category: catCap, Severity: sev, Rule: "pool_runway", Title: title, Detail: detail, Link: "/capacity"})
			}
		}
	}

	// Arrays: replication and snapshots.
	if in.repl != nil {
		type grp struct {
			sev   string
			n     int
			first ReplItem
		}
		g := map[string]*grp{}
		var order []string
		for _, it := range in.repl.Items {
			if it.Severity != "crit" && it.Severity != "warn" {
				continue
			}
			k := it.Platform + "\x00" + it.System + "\x00" + it.Kind
			x := g[k]
			if x == nil {
				x = &grp{sev: it.Severity, first: it}
				g[k] = x
				order = append(order, k)
			}
			x.n++
			if it.Severity == "crit" && x.sev != "crit" {
				x.sev, x.first = "crit", it
			}
		}
		for _, k := range order {
			x := g[k]
			kind := plat[x.first.Platform]
			if kind == "" {
				continue
			}
			name := map[string]string{"srdf": "SRDF", "snapmirror": "SnapMirror", "snapshots": "Snapshot"}[x.first.Kind]
			title := name + " problem"
			if x.n > 1 {
				title = fmt.Sprintf("%s problems (%d)", name, x.n)
			}
			add(kind, x.first.System, HealthDeduction{Category: catProt, Severity: x.sev, Rule: x.first.Kind, Title: title,
				Detail: x.first.Text, Link: "/replication?q=" + url.QueryEscape(x.first.System)})
		}
	}

	// Switches and host links: congestion.
	if in.cong != nil {
		type grp struct {
			n    int
			sev  string
			text string
		}
		bySw := map[string]map[string]*grp{} // switch -> role -> group
		var sws []string
		for _, p := range in.cong.Ports {
			sev := "warn"
			switch p.Role {
			case "culprit":
				if p.TxWaitPct >= lim().TxWaitBad || p.Util >= lim().PortBad/100 {
					sev = "crit"
				}
				if p.Host != "" {
					add(hkHost, p.Host, HealthDeduction{Category: catPerf, Severity: sev, Rule: "congestion",
						Title: "HBA link congested", Detail: p.Switch + " " + p.Port + ": " + p.Text, Link: "/congestion"})
				}
			case "victim":
				sev = "info"
			}
			m := bySw[p.Switch]
			if m == nil {
				m = map[string]*grp{}
				bySw[p.Switch] = m
				sws = append(sws, p.Switch)
			}
			x := m[p.Role]
			if x == nil {
				x = &grp{sev: sev, text: p.Port + ": " + p.Text}
				m[p.Role] = x
			}
			x.n++
			if sev == "crit" && x.sev != "crit" {
				x.sev, x.text = "crit", p.Port+": "+p.Text
			}
		}
		for _, sw := range sws {
			for _, role := range []string{"culprit", "spreading", "victim"} {
				x := bySw[sw][role]
				if x == nil {
					continue
				}
				title := map[string]string{"culprit": "congestion culprit", "spreading": "ISL spreading congestion", "victim": "congestion victim"}[role]
				add(hkSwitch, sw, HealthDeduction{Category: catPerf, Severity: x.sev, Rule: "congestion_" + role,
					Title: strings.ToUpper(title[:1]) + title[1:] + " (" + nWord(x.n, "port") + ")", Detail: x.text, Link: "/congestion"})
			}
		}
	}

	// Switches and host links: optics.
	if in.opt != nil {
		sevOf := map[string]string{"bad": "crit", "weak": "warn", "dropping": "info"}
		titles := map[string]string{"bad": "optic below its alarm level", "weak": "weak optic", "dropping": "optic dropping"}
		type grp struct {
			n    int
			text string
		}
		bySw := map[string]map[string]*grp{}
		var sws []string
		for _, p := range in.opt.Ports {
			sev := sevOf[p.State]
			if sev == "" {
				continue
			}
			if p.Host != "" {
				add(hkHost, p.Host, HealthDeduction{Category: catComp, Severity: sev, Rule: "optics",
					Title: "HBA link " + titles[p.State], Detail: p.Switch + " " + p.Port + ": " + p.Text, Link: "/optics"})
			}
			m := bySw[p.Switch]
			if m == nil {
				m = map[string]*grp{}
				bySw[p.Switch] = m
				sws = append(sws, p.Switch)
			}
			if m[p.State] == nil {
				m[p.State] = &grp{text: p.Port + ": " + p.Text}
			}
			m[p.State].n++
		}
		for _, sw := range sws {
			for _, st := range []string{"bad", "weak", "dropping"} {
				if x := bySw[sw][st]; x != nil {
					t := titles[st]
					if x.n > 1 {
						t = fmt.Sprintf("%s (%d ports)", t, x.n)
					}
					add(hkSwitch, sw, HealthDeduction{Category: catComp, Severity: sevOf[st], Rule: "optics", Title: strings.ToUpper(t[:1]) + t[1:], Detail: x.text, Link: "/optics"})
				}
			}
		}
	}

	// Switches: their own health checks.
	if in.sh != nil {
		cat := map[string]string{"cpu": catPerf, "memory": catPerf, "creditloss": catPerf, "locks": catConfig, "fcns": catConfig}
		for _, sw := range in.sh.Switches {
			for _, c := range sw.Checks {
				sev := map[string]string{"fail": "crit", "warn": "warn"}[c.State]
				if sev == "" {
					continue
				}
				ct := cat[c.Name]
				if ct == "" {
					ct = catComp
				}
				add(hkSwitch, sw.Switch, HealthDeduction{Category: ct, Severity: sev, Rule: "switch_" + c.Name, Title: c.Title,
					Detail: c.Reason, Link: "/switch-health"})
			}
		}
	}

	// Switches and host links: ports down, CRC errors.
	if in.fab != nil {
		type grp struct {
			n     int
			ports []string
		}
		down, crc := map[string]*grp{}, map[string]*grp{}
		var sws []string
		for _, p := range in.fab.Problems {
			var m map[string]*grp
			switch p.State {
			case portDown:
				m = down
				if p.Host != "" {
					add(hkHost, p.Host, HealthDeduction{Category: catComp, Severity: "warn", Rule: "port_down",
						Title: "HBA link down", Detail: p.Switch + " " + p.Port + " is down", Link: "/fabric/" + url.PathEscape(p.Switch)})
				}
			case portErrors:
				m = crc
			default:
				continue
			}
			if down[p.Switch] == nil && crc[p.Switch] == nil {
				sws = append(sws, p.Switch)
			}
			if m[p.Switch] == nil {
				m[p.Switch] = &grp{}
			}
			m[p.Switch].n++
			if len(m[p.Switch].ports) < 6 {
				m[p.Switch].ports = append(m[p.Switch].ports, p.Port)
			}
		}
		for _, sw := range sws {
			link := "/fabric/" + url.PathEscape(sw)
			if x := down[sw]; x != nil {
				add(hkSwitch, sw, HealthDeduction{Category: catComp, Severity: "warn", Rule: "port_down", Title: nWord(x.n, "port") + " down",
					Detail: "link down with something cabled: " + strings.Join(x.ports, ", "), Link: link})
			}
			if x := crc[sw]; x != nil {
				add(hkSwitch, sw, HealthDeduction{Category: catComp, Severity: "warn", Rule: "port_crc", Title: nWord(x.n, "port") + " with CRC errors",
					Detail: "CRC errors in the last hour: " + strings.Join(x.ports, ", "), Link: link})
			}
		}
	}

	// Hosts: SAN health check findings (single path, single fabric, not zoned, ...).
	if len(in.findings) > 0 {
		meta := map[string]topology.Check{}
		for _, c := range topology.Checks {
			meta[c.ID] = c
		}
		type grp struct {
			n     int
			first topology.Finding
		}
		g := map[string]*grp{}
		var order []string
		for _, f := range in.findings {
			if meta[f.Check].Area == "storage" {
				continue // storageFindings
			}
			host := ""
			for _, r := range f.Refs {
				if h, ok := strings.CutPrefix(r, "host:"); ok {
					host = h
					break
				}
				if v, ok := strings.CutPrefix(r, "vm:"); ok && in.objs != nil {
					host = in.objs.VMHosts[v]
				}
			}
			if host == "" {
				continue
			}
			k := host + "\x00" + f.Check
			if g[k] == nil {
				g[k] = &grp{first: f}
				order = append(order, k)
			}
			g[k].n++
		}
		for _, k := range order {
			x := g[k]
			host, _, _ := strings.Cut(k, "\x00")
			c := meta[x.first.Check]
			title := c.Title
			if x.n > 1 {
				title = fmt.Sprintf("%s (%d)", title, x.n)
			}
			detail := x.first.Detail
			if strings.HasPrefix(c.ID, "vm_") {
				detail = x.first.Object + ": " + detail
			}
			d := HealthDeduction{Category: catConfig, Severity: c.Severity, Rule: "check:" + c.ID, Title: title, Detail: detail, Link: "/checks?open=" + c.ID}
			if in.tri != nil && x.n == 1 {
				d.Triage = in.tri(x.first)
			}
			add(hkHost, host, d)
		}
		storageFindings(meta, in.findings, add)
	}

	// Hosts: slow VMs with nothing slow on the array (the host side or its links).
	if in.est != nil {
		for _, c := range in.est.Causes {
			if c.Kind != "host" {
				continue
			}
			host := strings.TrimPrefix(c.Key, "host:")
			sev := "warn"
			if c.Count >= 5 {
				sev = "crit"
			}
			vc, h, _ := strings.Cut(host, "/")
			detail := "slow with nothing slow on the array: look at the host queue and its links"
			if len(c.VMs) > 0 {
				detail = strings.Join(c.VMs[:min(3, len(c.VMs))], ", ") + ": " + detail
			}
			add(hkHost, host, HealthDeduction{Category: catPerf, Severity: sev, Rule: "slow_vms", Title: nWord(c.Count, "slow VM"),
				Detail: detail, Link: "/vms?slow=1&vc=" + url.QueryEscape(vc) + "&host=" + url.QueryEscape(h)})
		}
	}

	dellDeductions(in, add) // PowerMax alerts, PowerFlex MDM, SDS maintenance, disk errors (dell_alerts.go)

	// Stale data and unread inputs: uncertain, never lower.
	stale := map[string]string{} // type/name -> note
	var aria []string            // notes for every host
	var as ariaStale             // an Aria marks only the hosts of the vCenters it reports
	ariaNote := map[string]string{}
	var allAria []string // every stale Aria, when their reach is not known: hosts of vCenters no vcenter source feeds
	if in.fresh != nil {
		as = in.fresh.ariaStale()
		for _, a := range in.fresh.Sources {
			if !a.Stale {
				continue
			}
			stale[a.Type+"/"+a.Name] = a.Note
			switch {
			case a.Type == "kuparashit":
				aria = append(aria, a.Note)
			case a.Type == config.TypeAria && as.all:
				allAria = append(allAria, a.Note)
			case a.Type == config.TypeAria:
				ariaNote[a.Name] = a.Note
			}
		}
	}
	for _, o := range set.by {
		var notes []string
		switch o.Kind {
		case hkPowerMax:
			if n := stale[config.TypeUnisphere+"/"+in.arrays[o.Name]]; n != "" {
				notes = append(notes, n)
			}
		case hkPowerFlex:
			if n := stale[config.TypePowerFlex+"/"+in.pflex[o.Name]]; n != "" {
				notes = append(notes, n)
			}
		case hkSwitch:
			if n := stale[config.TypeMDS+"/"+o.Name]; n != "" {
				notes = append(notes, n)
			}
		case hkHost:
			notes = append(notes, aria...)
			if vc, _, _ := strings.Cut(o.Name, "/"); len(allAria) > 0 && as.covers(vc) {
				notes = append(notes, allAria...)
			}
			if vc, _, _ := strings.Cut(o.Name, "/"); len(ariaNote) > 0 && as.covers(vc) {
				if n := ariaNote[in.fresh.Aria[vc]]; n != "" {
					notes = append(notes, n)
				} else {
					for _, n := range ariaNote { // an Aria of unknown reach
						notes = append(notes, n)
					}
				}
			}
		}
		notes = append(notes, in.notes[o.Kind]...)
		if o.Kind == hkNetApp && in.nabox != nil {
			notes = append(notes, naBoxNotes(in.nabox, o.Name)...)
		}
		if len(notes) > 0 {
			o.Uncertain, o.Note = true, strings.Join(notes, "; ")
		}
		sort.SliceStable(o.Deductions, func(i, j int) bool { return o.Deductions[i].Points > o.Deductions[j].Points })
		o.Score, o.Categories, o.Color, o.Worst = scoreObject(o.Deductions)
		dellNotRead(in, o)
		o.Issues = len(o.Deductions)
		o.Top = topIssue(o.Deductions, o.Worst)
		set.all = append(set.all, o)
	}
	rank := map[string]int{"poor": 0, "fair": 1, "good": 2}
	sort.Slice(set.all, func(i, j int) bool {
		a, b := set.all[i], set.all[j]
		if a.Score != b.Score {
			return a.Score < b.Score
		}
		if rank[a.Color] != rank[b.Color] {
			return rank[a.Color] < rank[b.Color]
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.Name < b.Name
	})
	seen := map[string]bool{}
	for _, l := range in.notes {
		for _, n := range l {
			if !seen[n] {
				seen[n] = true
				set.errors = append(set.errors, n)
			}
		}
	}
	sort.Strings(set.errors)
	return set
}

func unitText(v float64, unit string) string {
	switch unit {
	case "%":
		return fmt.Sprintf("%.0f%%", v)
	case "ms":
		return fmt.Sprintf("%.1f ms", v)
	case "B/s":
		return fmt.Sprintf("%.0f MB/s", v/1e6)
	}
	return fmt.Sprintf("%.1f %s", v, unit)
}

// loadHealth reads every input, side by side, through the caches the pages
// use (the same keys and loaders, so a page and the scores share one load).
func (s *Server) loadHealth(ctx context.Context, t *topology.Snapshot) (*healthSet, error) {
	in := healthInputs{notes: map[string][]string{}}
	var mu sync.Mutex
	note := func(what string, err error, kinds ...string) {
		if err == nil {
			return
		}
		mu.Lock()
		for _, k := range kinds {
			in.notes[k] = append(in.notes[k], what+" not read: "+err.Error())
		}
		mu.Unlock()
	}
	arrays := []string{hkPowerMax, hkPowerFlex, hkNetApp}
	sha, _ := s.Snaps.Info()
	bg := func(d time.Duration) (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), d)
	}
	var topoErr error
	loads := []func(){
		func() {
			in.objs, topoErr = t.HealthObjects(ctx)
		},
		func() {
			so, err := t.SourceObjects(ctx)
			if err == nil {
				in.arrays, in.pflex, in.ontap = so.Arrays, so.PowerFlex, so.ONTAP
			}
			note("arrays", err, hkPowerMax, hkPowerFlex, hkNetApp)
		},
		func() {
			var err error
			in.switches, err = t.Switches(ctx)
			note("switches", err, hkSwitch)
		},
		func() {
			all, err := t.Findings(ctx, "")
			rules := s.checkIgnores()
			tx, _ := s.triageNow()
			now := time.Now()
			in.tri = func(f topology.Finding) *TriageState {
				return tx.state(findingKey(f.Check, f.Object), findingObjects(f), now)
			}
			for _, f := range all {
				if s.countsFinding(rules, tx, f, now) {
					in.findings = append(in.findings, f)
				}
			}
			note("health checks", err, hkHost)
		},
		func() {
			var err error
			in.fab, err = s.fabCache.getFresh(sha, func() (*FabricHealth, error) {
				ctx, cancel := bg(30 * time.Second)
				defer cancel()
				return s.loadFabric(ctx, t)
			})
			note("fabric ports", err, hkSwitch, hkHost)
		},
	}
	loads = append(loads, func() { in.dell = s.loadDellHealth(ctx, t) })
	if s.Metrics == nil {
		for _, k := range healthKinds {
			in.notes[k.Kind] = append(in.notes[k.Kind], "metrics store not configured: only the topology's findings count")
		}
	} else {
		loads = append(loads,
			func() {
				var err error
				in.est, err = s.estateFor(t, true)
				note("slow VMs", err, hkHost)
			},
			func() {
				var err error
				in.ins, err = s.insCache.getFresh("all", func() (*insightsResp, error) {
					ctx, cancel := bg(40 * time.Second)
					defer cancel()
					return s.loadInsights(ctx)
				})
				note("storage latency", err, arrays...)
			},
			func() {
				var err error
				in.capr, err = s.capCache.getFresh("90d", func() (*capacityResp, error) {
					ctx, cancel := bg(20 * time.Second)
					defer cancel()
					return s.loadCapacity(ctx, "90d", 90, time.Now()), nil
				})
				note("capacity", err, arrays...)
			},
			func() {
				var err error
				in.neigh, err = s.neighCache.getFresh("all", func() (*neighboursResp, error) {
					ctx, cancel := bg(40 * time.Second)
					defer cancel()
					return s.loadNeighbours(ctx, t)
				})
				note("front-end and pool load", err, hkPowerMax, hkPowerFlex)
			},
			func() {
				var err error
				in.napress, err = s.naPressCache.getFresh("all", func() (*naPressureResp, error) {
					ctx, cancel := bg(30 * time.Second)
					defer cancel()
					return s.loadNAPressure(ctx, t)
				})
				note("NetApp headroom and consistency points", err, hkNetApp)
			},
			func() {
				in.nabox = s.naBox(ctx)
				if in.nabox == nil {
					note("NetApp disks, aggregate and RAID state", errors.New("no answer"), hkNetApp)
				}
				in.navol = s.naVolFillFor(t)
			},
			func() {
				var err error
				in.repl, err = s.replCache.getFresh("", func() (*replSet, error) {
					ctx, cancel := bg(30 * time.Second)
					defer cancel()
					return s.loadReplication(ctx)
				})
				note("replication", err, hkPowerMax, hkNetApp)
			},
			func() {
				var err error
				in.cong, err = s.congCache.getFresh(sha, func() (*congestionResp, error) {
					ctx, cancel := bg(30 * time.Second)
					defer cancel()
					return s.loadCongestion(ctx, t)
				})
				note("congestion", err, hkSwitch, hkHost)
			},
			func() {
				var err error
				in.opt, err = s.opticsCache.getFresh(sha, func() (*opticsResp, error) {
					ctx, cancel := bg(30 * time.Second)
					defer cancel()
					return s.loadOptics(ctx, t)
				})
				note("optics", err, hkSwitch, hkHost)
			},
			func() {
				var err error
				in.sh, err = s.shCache.getFresh(sha, func() (*switchHealthResp, error) {
					ctx, cancel := bg(30 * time.Second)
					defer cancel()
					return s.loadSwitchHealth(ctx, t)
				})
				note("switch health", err, hkSwitch)
			},
			func() {
				var err error
				in.fresh, err = s.loadFreshness()
				note("data age", err, hkPowerMax, hkPowerFlex, hkSwitch, hkHost)
			},
		)
	}
	parallel(loads...)
	if topoErr != nil {
		return nil, topoErr
	}
	// Answers that load but report partial failures still count, marked uncertain.
	partial := func(what string, errs []string, kinds ...string) {
		if len(errs) > 0 {
			note(what, errors.New(strings.Join(errs, "; ")), kinds...)
		}
	}
	if in.ins != nil {
		partial("storage latency", in.ins.Errors, arrays...)
	}
	if in.capr != nil {
		partial("capacity", in.capr.Errors, arrays...)
	}
	if in.repl != nil {
		partial("replication", in.repl.Errors, hkPowerMax, hkNetApp)
	}
	if in.cong != nil {
		partial("congestion", in.cong.Errors, hkSwitch)
	}
	if in.opt != nil {
		partial("optics", in.opt.Errors, hkSwitch)
	}
	if in.sh != nil {
		partial("switch health", in.sh.Errors, hkSwitch)
	}
	if in.fresh != nil && in.fresh.Error != "" {
		note("data age", errors.New(in.fresh.Error), hkPowerMax, hkPowerFlex, hkSwitch, hkHost)
	}
	return buildHealth(in), nil
}

// health returns the cached scores for the served snapshot.
func (s *Server) health(t *topology.Snapshot) (*healthSet, error) {
	sha, _ := s.Snaps.Info()
	return s.healthCache.get(sha, func() (*healthSet, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		set, err := s.loadHealth(ctx, t)
		if err == nil && s.gameBlind {
			blindHealth(set) // a practice server's own cache: the normal one keeps its words
		}
		return set, err
	})
}

// healthSymptoms are the rules whose titles say what is seen, not why
// ("3 volumes slow", "1 port down", "full in 20 days"): they stay in a
// detective game day.
var healthSymptoms = map[string]bool{"slow_storage": true, "slow_vms": true, "pool_runway": true, "port_down": true}

// blindHealth takes SANset's reading off the health scores for a detective
// game day (gameday_routes.go): a deduction that names a cause ("Pool SP_ESX
// rebuilding", "FE director busy", a check's title) says only which object
// to look at; scores, severities and categories stay.
func blindHealth(set *healthSet) {
	for _, o := range set.all {
		for i := range o.Deductions {
			d := &o.Deductions[i]
			if healthSymptoms[d.Rule] {
				if d.Rule == "slow_vms" {
					d.Detail = "" // it says where to look ("nothing slow on the array: the host queue")
				}
				continue
			}
			what := d.subject
			if what == "" && d.Category != "" {
				what = strings.ToUpper(d.Category[:1]) + d.Category[1:]
			}
			if what == "" {
				what = "An open issue"
			}
			d.Title, d.Detail = what+": see the numbers", ""
			if strings.HasPrefix(d.Rule, "check:") { // the check's id names it
				d.Rule = "check"
			}
			if l, _, ok := strings.Cut(d.Link, "?"); ok && strings.HasPrefix(l, "/checks") {
				d.Link = l
			}
		}
		o.Top = topIssue(o.Deductions, o.Worst)
	}
}

// HealthKind is one tile: how many objects of a kind are in each band.
type HealthKind struct {
	Kind, Label             string
	Total, Good, Fair, Poor int
	Uncertain               int
	Lowest                  *int   // the worst score of the kind
	LowestName              string `json:",omitempty"` // the object with that score (the first, worst first)
	LowestLabel             string `json:",omitempty"`
}

type healthResp struct {
	Scores []HealthScore // worst first, this page
	Total  int           // matching the filters
	Kinds  []HealthKind
	Points map[string]int // points per severity
	Errors []string
	At     time.Time
}

// healthSorts are the orders /api/health/scores takes in sort. Each key has
// its natural direction (score: worst first; name and kind: A to Z; issues:
// most first); a leading "-" reverses it. Ties keep the default order
// (score, colour, kind, name), so paging is stable.
var healthSorts = map[string]func(a, b *HealthScore) int{
	"score":  func(a, b *HealthScore) int { return cmp.Compare(a.Score, b.Score) },
	"name":   func(a, b *HealthScore) int { return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) },
	"kind":   func(a, b *HealthScore) int { return cmp.Compare(a.Kind, b.Kind) },
	"issues": func(a, b *HealthScore) int { return cmp.Compare(b.Issues, a.Issues) },
}

// sortHealth orders all (already in the default order) by key. An empty or
// unknown key, or "score", keeps the default order and returns all as is.
func sortHealth(all []*HealthScore, key string) []*HealthScore {
	desc := strings.HasPrefix(key, "-")
	f := healthSorts[strings.TrimPrefix(key, "-")]
	if f == nil || key == "score" {
		return all
	}
	out := slices.Clone(all)
	slices.SortStableFunc(out, func(a, b *HealthScore) int {
		if desc {
			return f(b, a)
		}
		return f(a, b)
	})
	return out
}

// healthScores answers /api/health/scores?kind=&color=&q=&sort=&offset=&limit=.
func (s *Server) healthScores(w http.ResponseWriter, r *http.Request) {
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
	q := r.URL.Query()
	kind, color, text := q.Get("kind"), q.Get("color"), strings.ToLower(strings.TrimSpace(q.Get("q")))
	p := page(r)
	out := &healthResp{Scores: []HealthScore{}, Points: sevPoints, Errors: set.errors, At: time.Now().UTC()}
	if out.Errors == nil {
		out.Errors = []string{}
	}
	kinds := map[string]*HealthKind{}
	for _, k := range healthKinds {
		out.Kinds = append(out.Kinds, HealthKind{Kind: k.Kind, Label: k.Label})
	}
	for i := range out.Kinds {
		kinds[out.Kinds[i].Kind] = &out.Kinds[i]
	}
	for _, o := range set.all {
		k := kinds[o.Kind]
		if k == nil {
			continue
		}
		k.Total++
		switch o.Color {
		case "good":
			k.Good++
		case "fair":
			k.Fair++
		default:
			k.Poor++
		}
		if o.Uncertain {
			k.Uncertain++
		}
		if k.Lowest == nil || o.Score < *k.Lowest {
			v := o.Score
			k.Lowest, k.LowestName, k.LowestLabel = &v, o.Name, o.Label
		}
	}
	for _, o := range sortHealth(set.all, q.Get("sort")) {
		if kind != "" && o.Kind != kind || color != "" && o.Color != color {
			continue
		}
		if text != "" && !strings.Contains(strings.ToLower(o.Name+" "+o.Top), text) {
			continue
		}
		if out.Total >= p.Offset && len(out.Scores) < p.Limit {
			row := *o
			row.Deductions = nil
			out.Scores = append(out.Scores, row)
		}
		out.Total++
	}
	writeJSON(w, out)
}

// healthScore answers /api/health/scores/{kind}/{name...}: one object with every deduction.
func (s *Server) healthScore(w http.ResponseWriter, r *http.Request) {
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
	o := set.by[hkey(r.PathValue("kind"), r.PathValue("name"))]
	if o == nil {
		writeErr(w, http.StatusNotFound, fmt.Errorf("no %s named %s", r.PathValue("kind"), r.PathValue("name")))
		return
	}
	out := *o
	if out.Deductions == nil {
		out.Deductions = []HealthDeduction{}
	}
	writeJSON(w, out)
}

// nWord: "1 port", "3 ports".
func nWord(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
