package appdisco

import (
	"os"

	"fmt"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"hash/fnv"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/sim"
)

func TestAppToken(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"ora-prod-db71", "ora"},
		{"sap-prd-03", "sap"},
		{"PRD-SAP-03", "sap"},
		{"vdi-a-0014", "vdi"},
		{"exch-mbx02", "exch"},
		{"app-0420", ""},
		{"vm00042", ""},
		{"db00042", ""},
		{"srv-billing-02.corp.local", "billing"},
		{"web_portal_t1", "portal"},
		{"x1", ""},
	} {
		if got := AppToken(c.in); got != c.want {
			t.Errorf("AppToken(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestDiscoverRules(t *testing.T) {
	sg := map[string][]string{"r1": {"A/SG_RAC1_RDM"}, "r2": {"A/SG_RAC1_RDM"}, "d1": {"A/SG_GEN"}, "d2": {"A/SG_PAY"},
		"big": {"A/SG_ALL_RDM"}}
	vms := []VM{
		// Two RAC nodes share an RDM: one app though the names say nothing.
		{Key: "vc/n1", Name: "zx81", Disks: []string{"d1"}, RDMs: []string{"r1"}},
		{Key: "vc/n2", Name: "qq17", Disks: []string{"d1"}, RDMs: []string{"r1", "r2"}},
		// Tagged: the tag wins over the name.
		{Key: "vc/t1", Name: "pay-01", Disks: []string{"d2"}, Tags: map[string]string{"Application": "Payroll"}},
		{Key: "vc/t2", Name: "pay-02", Disks: []string{"d2"}, Tags: map[string]string{"application": "Payroll"}},
		// A one-VM tag and a one-VM name: other.
		{Key: "vc/o1", Name: "lonely-01", Disks: []string{"d1"}, Tags: map[string]string{"App": "Lonely"}},
		// Name only.
		{Key: "vc/c1", Name: "crm-01", Disks: []string{"d1"}},
		{Key: "vc/c2", Name: "crm-02", Disks: []string{"d1"}},
	}
	// 40 unrelated VMs with one RDM each in one shared RDM group: infrastructure, not an app.
	for i := 0; i < 40; i++ {
		vms = append(vms, VM{Key: fmt.Sprintf("vc/u%d", i), Name: fmt.Sprintf("vm%05d", i), Disks: []string{"d1"}, RDMs: []string{fmt.Sprintf("u%d", i)}})
		sg[fmt.Sprintf("u%d", i)] = []string{"A/SG_ALL_RDM"}
	}
	r := Discover(vms, sg, Options{MaxShare: 0.1})
	got := map[string]string{}
	for _, a := range r.Apps {
		got[a.Name] = a.Source + ":" + strings.Join(a.VMs, ",")
	}
	want := map[string]string{
		"Payroll": "tag:vc/t1,vc/t2",
		"rac1":    "shared-rdm:vc/n1,vc/n2",
		"crm":     "name:vc/c1,vc/c2",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("app %s = %q, want %q", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("apps = %v, want only %v", got, want)
	}
}

func TestSitePrefix(t *testing.T) {
	var vms []VM
	for _, site := range []string{"tlv", "hfa"} {
		for _, app := range []string{"sap", "crm", "ora", "billing", "hr"} {
			for i := 1; i <= 3; i++ {
				k := fmt.Sprintf("%s-%s-%02d", site, app, i)
				vms = append(vms, VM{Key: "vc/" + k, Name: k, Cluster: site + "-" + app, Disks: []string{site + app}})
			}
		}
	}
	sg := map[string][]string{}
	for _, v := range vms {
		sg[v.Disks[0]] = []string{"A/SG_" + v.Disks[0]}
	}
	r := Discover(vms, sg, Options{})
	var names []string
	for _, a := range r.Apps {
		names = append(names, a.Name)
	}
	sort.Strings(names)
	if got := strings.Join(names, ","); got != "billing,crm,hr,ora,sap" {
		t.Errorf("apps = %s, want billing,crm,hr,ora,sap (site codes are not apps)", got)
	}
}

// truth: what the generator meant. "" = no known app.
type estate struct {
	vms   []VM
	sgOf  map[string][]string
	truth map[string]string
}

func demoEstate(sc demo.Scale) estate {
	e := demo.Build(sc)
	es := estate{sgOf: map[string][]string{}, truth: map[string]string{}}
	for _, inv := range e.Inputs.PowerMax {
		for _, a := range inv.Arrays {
			for _, v := range a.Volumes {
				for _, g := range v.SGs {
					es.sgOf[v.NAA] = append(es.sgOf[v.NAA], a.Array+"/"+g)
				}
			}
		}
	}
	cl := map[string]string{}
	for _, v := range e.VMs {
		cl[v.VC+"/"+v.Name] = v.Cluster
	}
	trim := regexp.MustCompile(`-\d+$`)
	for _, ex := range e.Exports {
		for name, v := range ex.VMs {
			k := ex.VC + "/" + name
			x := VM{Key: k, Name: name, Cluster: cl[k], RDMs: v.NAAs}
			for _, ds := range v.AllDatastores() {
				if d, ok := ex.DS[ds]; ok && d.NAA != "" {
					x.Disks = append(x.Disks, d.NAA)
				}
			}
			es.vms = append(es.vms, x)
			w := trim.ReplaceAllString(cl[k], "")
			if w == "VDI-A" || w == "VDI-B" { // two desktop pools of one app
				w = "VDI"
			}
			if w != "GEN" && w != "" {
				es.truth[k] = w
			}
		}
	}
	sort.Slice(es.vms, func(i, j int) bool { return es.vms[i].Key < es.vms[j].Key })
	return es
}

func simEstate(sc sim.Scale) estate {
	e := sim.New(sc, 1)
	es := estate{sgOf: map[string][]string{}, truth: map[string]string{}}
	for _, d := range e.Devices {
		for _, g := range d.SGs {
			es.sgOf[d.NAA] = append(es.sgOf[d.NAA], sim.ArrayID(d.Array)+"/"+g)
		}
	}
	dsNAA := map[string]string{}
	for vc, dss := range e.DS {
		for _, d := range dss {
			dsNAA[vc+"/"+d.Name] = d.NAA
		}
	}
	hostCl := map[string]string{}
	for _, h := range e.Hosts {
		hostCl[h.VC+"/"+h.Name] = h.Cluster
	}
	for _, v := range e.VMs {
		x := VM{Key: v.VC + "/" + v.Name, Name: v.Name, Cluster: hostCl[v.VC+"/"+v.Host], RDMs: v.RDMs}
		for _, ds := range append([]string{v.Datastore}, v.DataDS...) {
			if n := dsNAA[v.VC+"/"+ds]; n != "" {
				x.Disks = append(x.Disks, n)
			}
		}
		es.vms = append(es.vms, x)
	}
	return es
}

// scramble gives every VM a random name: what naming gives on a site with no convention.
func scramble(es estate) estate {
	out := es
	out.vms = append([]VM(nil), es.vms...)
	for i := range out.vms {
		h := fnv.New32a()
		h.Write([]byte(out.vms[i].Key))
		out.vms[i].Name = fmt.Sprintf("%c%c%c%d", 'a'+h.Sum32()%26, 'a'+(h.Sum32()>>5)%26, 'a'+(h.Sum32()>>10)%26, h.Sum32()%1000)
	}
	return out
}

// score: share of VMs in medium or high apps (with a known truth) whose app's
// majority truth is theirs, and how many apps each true app is split into on
// average. Low apps are not counted: they would not be shown.
func score(es estate, r Result) (precision, split float64) {
	maj := make([]string, len(r.Apps))
	for i, a := range r.Apps {
		cnt := map[string]int{}
		for _, k := range a.VMs {
			cnt[es.truth[k]]++
		}
		n := 0
		for t, c := range cnt {
			if c > n || (c == n && t < maj[i]) {
				maj[i], n = t, c
			}
		}
	}
	ok, all := 0, 0
	parts := map[string]map[int]bool{}
	for k, i := range r.AppOf {
		t := es.truth[k]
		if t == "" || r.Apps[i].Level() == "low" {
			continue
		}
		all++
		if maj[i] == t {
			ok++
		}
		if parts[t] == nil {
			parts[t] = map[int]bool{}
		}
		parts[t][i] = true
	}
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	if all == 0 {
		return 0, 0
	}
	return float64(ok) / float64(all), float64(n) / float64(len(parts))
}

func report(t *testing.T, label string, es estate, r Result) {
	h, m, l, o := r.Coverage(len(es.vms))
	p, s := score(es, r)
	src := map[string]int{}
	for _, a := range r.Apps {
		src[a.Source] += len(a.VMs)
	}
	pct := func(n int) string { return fmt.Sprintf("%d (%.0f%%)", n, 100*float64(n)/float64(len(es.vms))) }
	t.Logf("%-22s VMs %d apps %d | high %s medium %s low %s other %s | by source %v | precision %.2f split %.1f",
		label, len(es.vms), len(r.Apps), pct(h), pct(m), pct(l), pct(o), src, p, s)
}

func TestDiscoverDemoAndSim(t *testing.T) {
	dsc, ssc := demo.Scale{VCenters: 2, Hosts: 320, VMs: 4000}, sim.Small
	if !testing.Short() {
		dsc, ssc = demo.Full, sim.Full
	}
	d := demoEstate(dsc)
	r := Discover(d.vms, d.sgOf, Options{})
	report(t, "demo", d, r)
	for _, a := range r.Apps {
		t.Logf("  demo app %-10s %-10s %.2f %5d VMs  %s", a.Name, a.Source, a.Confidence, len(a.VMs), a.Evidence)
	}
	if p, _ := score(d, r); p < 0.95 {
		t.Errorf("demo precision %.2f < 0.95", p)
	}
	for _, a := range r.Apps {
		if len(a.VMs) < 2 {
			t.Errorf("one-VM app %s", a.Name)
		}
	}

	ds := scramble(d)
	rs := Discover(ds.vms, ds.sgOf, Options{})
	report(t, "demo, random names", ds, rs)
	for _, a := range rs.Apps {
		if a.Source == "name" && a.Level() == "high" {
			t.Errorf("random names gave a high-confidence name app %s (%d VMs)", a.Name, len(a.VMs))
		}
	}

	// sansim names (vm00001, db00001) and storage carry no app on purpose:
	// precision is meaningless there; what matters is that names give nothing.
	s := simEstate(ssc)
	rsim := Discover(s.vms, s.sgOf, Options{})
	report(t, "sansim", s, rsim)
	for _, a := range rsim.Apps {
		if a.Source == "name" {
			t.Errorf("sansim names gave app %s", a.Name)
		}
	}
}

// TestSiteExports measures discovery on real kuparashit exports, offline:
// APPDISCO_KUPDIR=/path/to/exports go test -run TestSiteExports -v ./internal/appdisco
// With no storage groups it can only use compute clusters to confirm names.
func TestSiteExports(t *testing.T) {
	dir := os.Getenv("APPDISCO_KUPDIR")
	if dir == "" {
		t.Skip("APPDISCO_KUPDIR not set")
	}
	exs, err := kuparashit.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	es := estate{sgOf: map[string][]string{}, truth: map[string]string{}}
	for _, ex := range exs {
		for name, v := range ex.VMs {
			x := VM{Key: ex.VC + "/" + name, Name: name, Cluster: ex.ESX[v.Hostname].Cluster, RDMs: v.NAAs}
			for _, ds := range v.AllDatastores() {
				if d, ok := ex.DS[ds]; ok && d.NAA != "" {
					x.Disks = append(x.Disks, d.NAA)
				}
			}
			es.vms = append(es.vms, x)
		}
	}
	r := Discover(es.vms, es.sgOf, Options{})
	report(t, "site", es, r)
	sort.Slice(r.Apps, func(i, j int) bool { return len(r.Apps[i].VMs) > len(r.Apps[j].VMs) })
	for i, a := range r.Apps {
		if i == 60 {
			break
		}
		t.Logf("  %-24s %-10s %-6s %5d VMs  %s", a.Name, a.Source, a.Level(), len(a.VMs), a.Evidence)
	}
}
