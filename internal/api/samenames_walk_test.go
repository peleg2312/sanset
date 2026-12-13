package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/topology"
)

// Names repeat on site: a VM, an ESXi host and a datastore with the same
// name in two vCenters. Every way in (search, deep links, exports, tools,
// the plan and ticket readers, impact, changes) must reach both objects and
// never take one for the other, and a bare name must ask which one.

type dupEstate struct {
	h          *Server
	vcA, vcB   string
	host, vm   string // names that exist in both vCenters
	ds         string
	dsLUN      map[string]string // vc -> NAA of the datastore of that name
	hostVMsOfB []string
}

func buildDupEstate(t *testing.T) *dupEstate {
	t.Helper()
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 48, VMs: 300})
	a, b := e.Exports[0], e.Exports[1]
	d := &dupEstate{vcA: a.VC, vcB: b.VC, dsLUN: map[string]string{}}
	pick := func(m []string, skip string) string {
		sort.Strings(m)
		for _, k := range m {
			if k != skip {
				return k
			}
		}
		t.Fatal("nothing to pick")
		return ""
	}
	keys := func(n int, f func(add func(string))) []string {
		var out []string
		f(func(s string) { out = append(out, s) })
		return out
	}
	// A host, a VM and a datastore of vCenter B take the names of A's.
	hostA := pick(keys(0, func(add func(string)) {
		for k := range a.ESX {
			add(k)
		}
	}), "")
	hostB := pick(keys(0, func(add func(string)) {
		for k := range b.ESX {
			add(k)
		}
	}), hostA)
	vmA := pick(keys(0, func(add func(string)) {
		for k, v := range a.VMs {
			if v.Hostname == hostA {
				add(k)
			}
		}
	}), "")
	vmB := pick(keys(0, func(add func(string)) {
		for k, v := range b.VMs {
			if v.Hostname == hostB {
				add(k)
			}
		}
	}), vmA)
	dsA := pick(keys(0, func(add func(string)) {
		for k, v := range a.DS {
			if v.NAA != "" {
				add(k)
			}
		}
	}), "")
	dsB := pick(keys(0, func(add func(string)) {
		for k, v := range b.DS {
			if v.NAA != "" && v.NAA != a.DS[dsA].NAA { // not the LUN both vCenters share
				add(k)
			}
		}
	}), dsA)
	b.ESX[hostA] = b.ESX[hostB]
	delete(b.ESX, hostB)
	for k, v := range b.VMs {
		if v.Hostname == hostB {
			v.Hostname = hostA
			b.VMs[k] = v
		}
	}
	b.VMs[vmA] = b.VMs[vmB]
	delete(b.VMs, vmB)
	b.DS[dsA] = b.DS[dsB]
	delete(b.DS, dsB)
	for k, v := range b.VMs {
		if v.Datastore == dsB {
			v.Datastore = dsA
			b.VMs[k] = v
		}
	}
	d.host, d.vm, d.ds = hostA, vmA, dsA
	d.dsLUN[a.VC], d.dsLUN[b.VC] = a.DS[dsA].NAA, b.DS[dsA].NAA

	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	d.h = &Server{Snaps: snaps}
	return d
}

func (d *dupEstate) get(t *testing.T, path string, out any) int {
	t.Helper()
	return get(t, d.h.Handler(), path, out)
}

func (d *dupEstate) tool(t *testing.T, name string, a map[string]any) (string, bool) {
	t.Helper()
	d.h.Handler()
	txt, isErr, err := d.h.RunTool(context.Background(), name, a)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return txt, isErr
}

func TestSameNamesEverywhere(t *testing.T) {
	d := buildDupEstate(t)
	vcs := []string{d.vcA, d.vcB}

	t.Run("search", func(t *testing.T) {
		for _, c := range []struct{ kind, name string }{{"vm", d.vm}, {"host", d.host}, {"datastore", d.ds}} {
			var r struct{ Hits []topology.Hit }
			d.get(t, "/api/search?q="+url.QueryEscape(c.name), &r)
			var refs, links []string
			for _, h := range r.Hits {
				if h.Kind == c.kind && h.Name == c.name {
					refs = append(refs, h.Ref)
					links = append(links, h.Page+"|"+h.Ref)
				}
			}
			if len(refs) != 2 || refs[0] == refs[1] {
				t.Errorf("search %s %s: refs %v", c.kind, c.name, refs)
			}
			if c.kind == "datastore" && len(r.Hits) > 0 {
				var pages []string
				for _, h := range r.Hits {
					if h.Kind == "datastore" && h.Name == c.name {
						pages = append(pages, h.Page)
					}
				}
				if len(pages) != 2 || pages[0] == pages[1] || pages[0] == "" {
					t.Errorf("datastore hits open %v: want two different pages", pages)
				}
			}
		}
	})

	t.Run("deep links", func(t *testing.T) {
		for _, vc := range vcs {
			var vm struct{ VC, Name string }
			if c := d.get(t, "/api/vms/"+url.PathEscape(vc)+"/"+url.PathEscape(d.vm), &vm); c != 200 || vm.VC != vc {
				t.Errorf("vm %s/%s: HTTP %d, VC %q", vc, d.vm, c, vm.VC)
			}
			var h struct{ VC, Name string }
			if c := d.get(t, "/api/hosts/"+url.PathEscape(vc)+"/"+url.PathEscape(d.host), &h); c != 200 || h.VC != vc {
				t.Errorf("host %s/%s: HTTP %d, VC %q", vc, d.host, c, h.VC)
			}
		}
	})

	t.Run("lists", func(t *testing.T) {
		var vl struct{ Rows []topology.VMRow }
		d.get(t, "/api/vms?limit=50&q="+url.QueryEscape(d.vm), &vl)
		var got []string
		for _, r := range vl.Rows {
			if r.Name == d.vm {
				got = append(got, r.VC)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, vcs) {
			t.Errorf("VM list vCenters %v, want %v", got, vcs)
		}
		var hl struct{ Rows []topology.HostRow }
		d.get(t, "/api/hosts?limit=50&q="+url.QueryEscape(d.host), &hl)
		got = nil
		for _, r := range hl.Rows {
			if r.Name == d.host {
				got = append(got, r.VC)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, vcs) {
			t.Errorf("host list vCenters %v, want %v", got, vcs)
		}
	})

	t.Run("exports", func(t *testing.T) {
		for _, sheet := range []string{"vms", "hosts", "datastores", "paths"} {
			rec := httptest.NewRecorder()
			d.h.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/export/estate/"+sheet, nil))
			if rec.Code != 200 {
				t.Logf("export %s: HTTP %d", sheet, rec.Code)
				continue
			}
			body := rec.Body.String()
			for _, vc := range vcs {
				name := map[string]string{"vms": d.vm, "hosts": d.host, "datastores": d.ds, "paths": d.vm}[sheet]
				if !strings.Contains(body, vc) || !strings.Contains(body, name) {
					t.Errorf("export %s lacks %s", sheet, vc)
				}
			}
			n := 0
			for _, l := range strings.Split(body, "\n") {
				if strings.Contains(l, d.vm) || strings.Contains(l, d.host) || strings.Contains(l, d.ds) {
					n++
				}
			}
			if sheet != "paths" && n < 2 {
				t.Errorf("export %s: %d rows with the shared name, want 2 or more", sheet, n)
			}
		}
	})

	t.Run("tools ask which", func(t *testing.T) {
		for _, c := range []struct {
			tool string
			args map[string]any
		}{
			{"vm", map[string]any{"name": d.vm}},
			{"host", map[string]any{"name": d.host}},
			{"diagnose_vm", map[string]any{"name": d.vm}},
			{"vm_latency", map[string]any{"name": d.vm}},
			{"who_is_hurting", map[string]any{"kind": "vm", "name": d.vm}},
		} {
			txt, isErr := d.tool(t, c.tool, c.args)
			if !isErr || !strings.Contains(txt, d.vcA) || !strings.Contains(txt, d.vcB) {
				t.Errorf("%s with a shared name: err=%v, want a question naming both vCenters: %.200s", c.tool, isErr, txt)
			}
			for _, vc := range vcs {
				a := map[string]any{"vcenter": vc}
				for k, v := range c.args {
					a[k] = v
				}
				txt, isErr = d.tool(t, c.tool, a)
				if isErr && strings.Contains(txt, "matches") {
					t.Errorf("%s with vcenter %s still asks: %.200s", c.tool, vc, txt)
				}
				if !isErr && !strings.Contains(txt, vc) && c.tool != "vm_latency" {
					t.Errorf("%s with vcenter %s: answer does not name it: %.200s", c.tool, vc, txt)
				}
			}
		}
	})

	t.Run("ticket text finds both", func(t *testing.T) {
		for _, name := range []string{d.vm, d.host} {
			objs := d.h.objectsInText(context.Background(), fmt.Sprintf("%s is slow since Tuesday", name))
			var got []string
			for _, o := range objs {
				if o.Name == name {
					got = append(got, o.VC)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, vcs) {
				t.Errorf("ticket naming %s: objects in %v, want both %v", name, got, vcs)
			}
		}
	})

	t.Run("investigate by name", func(t *testing.T) {
		for _, kind := range []string{"vm", "host"} {
			name := map[string]string{"vm": d.vm, "host": d.host}[kind]
			if got := d.h.namedObjects(context.Background(), kind, name, ""); len(got) != 2 || got[0].VC == got[1].VC {
				t.Errorf("investigate %s %s without a vCenter: %v, want one object per vCenter", kind, name, got)
			}
			if got := d.h.namedObjects(context.Background(), kind, name, d.vcB); len(got) != 1 || got[0].VC != d.vcB {
				t.Errorf("investigate %s %s in %s: %v", kind, name, d.vcB, got)
			}
		}
	})

	t.Run("impact of a bare host", func(t *testing.T) {
		var im topology.Impact
		code := d.get(t, "/api/impact?kind=host&value="+url.QueryEscape(d.host), &im)
		if code == 200 {
			t.Errorf("a bare host name that is in two vCenters gave an impact")
		}
		for _, vc := range vcs {
			if c := d.get(t, "/api/impact?kind=host&value="+url.QueryEscape(vc+"/"+d.host), &im); c != 200 {
				t.Errorf("impact of %s/%s: HTTP %d", vc, d.host, c)
			}
		}
	})

	t.Run("plan", func(t *testing.T) {
		for _, text := range []string{"Reboot ESXi host " + d.host + " tonight", "Reboot " + d.host + " and then host " + d.host} {
			out, err := d.h.CheckPlan(context.Background(), text)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(out)
			for _, vc := range vcs {
				if !strings.Contains(string(b), vc) {
					t.Errorf("plan %q does not mention %s: %.600s", text, vc, b)
				}
			}
		}
	})
}

func TestSameNamesAsk(t *testing.T) {
	d := buildDupEstate(t)
	prom := httptest.NewServer(promFake{})
	defer prom.Close()
	d.h.Metrics = &VMClient{URL: prom.URL}
	d.h.Handler()
	run := func(ctx context.Context, tool string, a map[string]any) (string, bool) {
		txt, isErr, err := d.h.RunTool(ctx, tool, a)
		if err != nil {
			return err.Error(), true
		}
		return txt, isErr
	}
	for _, c := range []struct{ q, name string }{
		{"what changed on " + d.vm + " this week", d.vm},
		{"what changed on host " + d.host + " this week", d.host},
		{"tell me about " + d.host, d.host},
		{"which luns does " + d.vm + " use", d.vm},
		{"why is " + d.vm + " slow", d.vm},
		{"is datastore " + d.ds + " ok", d.ds},
	} {
		out := d.h.askPlain(context.Background(), c.q, run)
		if c.name == d.host && strings.Contains(c.q, "tell me") && strings.Count(out.Answer, d.host) < 2 {
			t.Errorf("%q: want both hosts, got %.300s", c.q, out.Answer)
		}
		for _, vc := range []string{d.vcA, d.vcB} {
			if !strings.Contains(out.Answer, vc) {
				t.Errorf("%q: the answer does not mention %s (never one picked): %.300s", c.q, vc, out.Answer)
			}
		}
	}

	// Rebooting a host that is in two vCenters: the plan reads both, one step each.
	out := d.h.askPlain(context.Background(), "what breaks if I reboot "+d.host, run)
	if strings.Count(out.Answer, "Maintenance mode first") < 2 {
		t.Errorf("reboot of a host in two vCenters: want an answer for each, got %.300s", out.Answer)
	}
}

// A claim (namespace/name) that exists in two OpenShift clusters: search
// finds both, each opens its own page, and the OpenShift list under each
// cluster shows its own.
func TestSameNamesOpenShift(t *testing.T) {
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 48, VMs: 300})
	if len(e.Inputs.OpenShift) < 2 {
		t.Skip("no two OpenShift clusters")
	}
	a, b := e.Inputs.OpenShift[0], e.Inputs.OpenShift[1]
	var claim string
	for _, pv := range a.PVs {
		if pv.Claim != "" && pv.NAA != "" {
			claim = pv.Claim
			break
		}
	}
	for i := range b.PVs {
		if b.PVs[i].NAA != "" && b.PVs[i].Claim != "" {
			b.PVs[i].Claim = claim
			break
		}
	}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps}).Handler()
	_, name, _ := strings.Cut(claim, "/")
	var r struct{ Hits []topology.Hit }
	get(t, h, "/api/search?limit=100&q="+url.QueryEscape(name), &r)
	places := map[string]string{}
	for _, x := range r.Hits {
		if x.Kind == "pvc" && x.Name == claim {
			places[x.Where] = x.Ref
		}
	}
	if len(places) < 2 || places["OpenShift "+a.Cluster] == places["OpenShift "+b.Cluster] {
		t.Errorf("claim %s in %s and %s: hits %v", claim, a.Cluster, b.Cluster, places)
	}
	var list struct {
		Rows []struct{ Cluster, Claim string }
	}
	for _, cl := range []string{a.Cluster, b.Cluster} {
		list.Rows = nil
		get(t, h, "/api/ocp/pvs?limit=500&cluster="+url.QueryEscape(cl)+"&q="+url.QueryEscape(name), &list)
		for _, row := range list.Rows {
			if row.Cluster != cl {
				t.Errorf("OpenShift list of %s shows a row of %s", cl, row.Cluster)
			}
		}
	}
	// The same namespace in both clusters is two rows of the summary, never one.
	var sum topology.OCPSummary
	get(t, h, "/api/ocp", &sum)
	ns, _, _ := strings.Cut(claim, "/")
	seen := map[string]int{}
	for _, n := range sum.Namespaces {
		if n.Namespace == ns {
			seen[n.Cluster]++
		}
	}
	if seen[a.Cluster] != 1 || seen[b.Cluster] != 1 {
		t.Errorf("namespace %s in the OpenShift summary: %v, want one row per cluster", ns, seen)
	}
}

// The same walk for two objects of ONE platform: two PowerFlex systems of
// two sites that both call themselves "pflex-dc1". Every list, search, LUN
// filter and page must hold both, keyed by the qualified name, and the bare
// name an old link carries still opens one.
func TestSameNamesTwoSites(t *testing.T) {
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 48, VMs: 300})
	pf := e.Inputs.PowerFlex
	if len(pf) < 2 {
		t.Skip("demo estate has fewer than two PowerFlex systems")
	}
	a, b := pf[0], pf[1]
	bare := a.System
	b.System = bare
	e.Inputs.Sites = config.SiteRules{Sites: []config.Site{{Name: "maof"}, {Name: "fn"}}, Sources: map[string]string{a.Name: "maof", b.Name: "fn"}}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	defer metrics.SetPFShared(nil)
	h := (&Server{Snaps: snaps}).Handler()
	qa, qb := bare+"@maof", bare+"@fn"

	var arrays struct{ Arrays []ArrayRow }
	get(t, h, "/api/arrays?platform=powerflex", &arrays)
	var got []string
	for _, r := range arrays.Arrays {
		if strings.HasPrefix(r.Name, bare) {
			got = append(got, r.Name+"|"+r.Site)
		}
	}
	slices.Sort(got)
	if want := []string{qb + "|fn", qa + "|maof"}; !slices.Equal(got, want) {
		t.Fatalf("arrays %v, want %v", got, want)
	}
	var sr struct{ Hits []topology.Hit }
	get(t, h, "/api/search?q="+url.QueryEscape(bare), &sr)
	refs := map[string]bool{}
	for _, hit := range sr.Hits {
		if hit.Kind == "array" {
			refs[hit.Name] = true
		}
	}
	if !refs[qa] || !refs[qb] {
		t.Errorf("search %q finds %v, want both systems", bare, refs)
	}
	for _, name := range []string{qa, qb, bare} {
		var pg struct {
			Name string
			Same []ArrayRef
		}
		if code := get(t, h, "/api/arrays/"+url.PathEscape(name), &pg); code != 200 || len(pg.Same) != 2 {
			t.Errorf("array %s: HTTP %d, Same %+v", name, code, pg.Same)
		}
	}
	// each system's volumes list on its own
	n := map[string]int{}
	for _, name := range []string{qa, qb} {
		var ll struct{ Total int }
		get(t, h, "/api/luns?platform=powerflex&array="+url.QueryEscape(name)+"&limit=1", &ll)
		n[name] = ll.Total
	}
	if n[qa] == 0 || n[qb] == 0 || n[qa] == n[qb] {
		t.Errorf("each system should list its own volumes: %v", n)
	}
}
