package api

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestVMIndex(t *testing.T) {
	vi := newVMIndex([]topology.VMKey{{VC: "vc01", Name: "app01"}, {VC: "vc02", Name: "app01"}, {VC: "vc01", Name: "db01"}, {VC: "vc02", Name: "a/b"}})
	tests := []struct {
		key, want string
	}{
		{"vc01/app01", "vc01/app01"}, // names its vCenter: itself
		{"vc09/app01", "vc09/app01"}, // even one the topology does not know (matches no VM)
		{"/db01", "vc01/db01"},       // no vCenter, unique name: that VM
		{"/app01", ""},               // no vCenter, name in two: dropped
		{"/web01", ""},               // not in the topology
		{"/a/b", "vc02/a/b"},         // names may hold "/"
		{vmKeyOf(map[string]string{"vm": "db01"}), "vc01/db01"}, // a series without the vc label
	}
	for _, tc := range tests {
		if got := vi.resolve(tc.key); got != tc.want {
			t.Errorf("resolve(%q) = %q, want %q", tc.key, got, tc.want)
		}
	}

	m := map[string]float64{"vc01/app01": 1, "vc02/app01": 2, "/app01": 99, "/db01": 3, "vc01/db01": 4, "/a/b": 5}
	c := vi.canon(m)
	want := map[string]float64{"vc01/app01": 1, "vc02/app01": 2, "vc01/db01": 4, "vc02/a/b": 5}
	if len(c) != len(want) {
		t.Fatalf("canon %v, want %v", c, want)
	}
	for k, v := range want {
		if c[k] != v {
			t.Errorf("canon[%s] = %v, want %v (a series with its vCenter wins)", k, c[k], v)
		}
	}
	if p := vi.pick(m, []string{"vc02/app01"}); len(p) != 1 || p["vc02/app01"] != 2 {
		t.Errorf("pick %v", p)
	}

	old := map[string]float64{"/db01": 3, "/app01": 99}
	for _, tc := range []struct {
		vc, name string
		want     float64
		ok       bool
	}{{"vc01", "db01", 3, true}, {"vc01", "app01", 0, false}, {"vc02", "db01", 0, false}} {
		if v, ok := vi.get(old, tc.vc, tc.name); v != tc.want || ok != tc.ok {
			t.Errorf("get(%s/%s) = %v %v, want %v %v", tc.vc, tc.name, v, ok, tc.want, tc.ok)
		}
	}

	if got := vi.sel1("vc01", "db01"); got != `{vc=~"|vc01",vm="db01"}` {
		t.Errorf("sel1 unique: %s", got)
	}
	if got := vi.sel1("vc01", "app01"); got != `{vc="vc01",vm="app01"}` {
		t.Errorf("sel1 shared name: %s", got)
	}
	if got := vi.sel([]string{"vc02/app01", "vc01/app01"}); got != `{vc=~"vc01|vc02",vm=~"app01"}` {
		t.Errorf("sel shared: %s", got)
	}
	if got := vi.sel([]string{"vc01/db01", "vc02/app01"}); got != `{vc=~"vc01|vc02|",vm=~"app01|db01"}` {
		t.Errorf("sel with a unique name: %s", got)
	}
	if got := baselineVMKey(map[string]string{"id": "db01"}); got != "/db01" {
		t.Errorf("old baseline id: %s", got)
	}
	if got := baselineVMKey(map[string]string{"id": "vc01/db01"}); got != "vc01/db01" {
		t.Errorf("baseline id: %s", got)
	}
}

// TestVMNameClash: two VMs share a name in two vCenters, one slow and one
// healthy. Each VM page, list row, slow list and diagnosis shows its own number.
func TestVMNameClash(t *testing.T) {
	e := demo.Build(demo.Scale{VCenters: 2, Hosts: 32, VMs: 300})
	// Rename a healthy VM of the second vCenter to a VM of the first.
	var a, b *demo.VMInfo
	for i := range e.VMs {
		v := &e.VMs[i]
		switch {
		case a == nil && v.VC == e.Exports[0].VC && v.Name != "legacy-app01":
			a = v
		case b == nil && v.VC == e.Exports[1].VC && v.Name != "legacy-app01":
			b = v
		}
	}
	if a == nil || b == nil {
		t.Fatal("no VM pair")
	}
	exB := e.Exports[1]
	exB.VMs[a.Name] = exB.VMs[b.Name]
	delete(exB.VMs, b.Name)
	b.Name = a.Name
	a.Hot, a.Base = 40, 1 // a is slow now (a ramp from the incident), b stays at its normal
	b.Hot, b.Base = 0, 0.5
	// A third VM's series has no vc (written before the label): matched by its unique name.
	var c *demo.VMInfo
	for i := range e.VMs {
		if v := &e.VMs[i]; v.VC == e.Exports[0].VC && v != a && v.Name != "legacy-app01" {
			c = v
			break
		}
	}
	cVC := c.VC
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	c.VC = "" // metrics only: the topology keeps its vCenter
	vm := httptest.NewServer(&demo.Metrics{E: e})
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	name := a.Name
	ka, kb := a.VC+"/"+name, b.VC+"/"+name

	var ha, hb HopHealth
	get(t, h, "/api/vms/"+ka+"/hops", &ha)
	get(t, h, "/api/vms/"+kb+"/hops", &hb)
	if ha.Write.Now == nil || hb.Write.Now == nil || *ha.Write.Now < 20 || *hb.Write.Now > 5 {
		t.Fatalf("hops: %s %v, %s %v; want slow and healthy", ka, fv(ha.Write.Now), kb, fv(hb.Write.Now))
	}

	var st map[string]*VMStat
	get(t, h, "/api/vmstats?"+url.Values{"vm": {ka, kb, cVC + "/" + c.Name, name}}.Encode(), &st)
	if st[ka] == nil || st[kb] == nil || st[ka].Write == nil || st[kb].Write == nil {
		t.Fatalf("vmstats: %+v", st)
	}
	if !near(*st[ka].Write, *ha.Write.Now) || !near(*st[kb].Write, *hb.Write.Now) {
		t.Errorf("vmstats %v / %v, hops %v / %v", *st[ka].Write, *st[kb].Write, *ha.Write.Now, *hb.Write.Now)
	}
	if len(st[ka].Spark) == 0 || len(st[kb].Spark) == 0 || st[ka].Spark[len(st[ka].Spark)-1] < 20 || st[kb].Spark[len(st[kb].Spark)-1] > 5 {
		t.Errorf("sparklines mixed: %v / %v", st[ka].Spark, st[kb].Spark)
	}
	if x := st[cVC+"/"+c.Name]; x == nil || x.Write == nil {
		t.Errorf("series without vc, unique name: no number (%+v)", x)
	}
	if x := st[name]; x == nil || x.Write != nil {
		t.Errorf("bare shared name answered %+v: it could be either VM", x)
	}

	// Ask without a model answers for both, saying which vCenter, the slow one first.
	var ask askResp
	post(t, h, "/api/ai/ask", askReq{Question: "why is " + name + " slow"}, &ask)
	ia, ib := strings.Index(ask.Answer, "in "+a.VC+":"), strings.Index(ask.Answer, "in "+b.VC+":")
	if !strings.HasPrefix(ask.Answer, "2 VMs are named "+name) || ia < 0 || ib < ia {
		t.Errorf("ask with a shared name: %s", ask.Answer)
	}
	post(t, h, "/api/ai/ask", askReq{Question: "why is " + name + " in " + b.VC + " slow"}, &ask)
	if !strings.HasPrefix(ask.Answer, name+": ") || len(ask.Steps) == 0 || ask.Steps[len(ask.Steps)-1].Args["vcenter"] != b.VC {
		t.Errorf("ask naming the vCenter: %s %+v", ask.Answer, ask.Steps)
	}

	var list struct {
		Rows  []topology.VMRow
		Total int
	}
	get(t, h, "/api/vms?sort=-lat&limit=500&q="+url.QueryEscape(name), &list)
	if len(list.Rows) != 2 || list.Rows[0].VC != a.VC || list.Rows[1].VC != b.VC {
		t.Errorf("list sorted by latency: %+v", list.Rows)
	}

	var est Estate
	get(t, h, "/api/estate", &est)
	var slowA, slowB bool
	for _, s := range est.Slow {
		if s.Name == name {
			slowA = slowA || s.VC == a.VC
			slowB = slowB || s.VC == b.VC
			if s.VC == a.VC && (s.Now == nil || !near(*s.Now, *ha.Write.Now)) {
				t.Errorf("slow list: %s at %v, hops say %v", ka, fv(s.Now), *ha.Write.Now)
			}
		}
	}
	if !slowA || slowB {
		t.Errorf("slow list: %s slow %v (want true), %s slow %v (want false)", ka, slowA, kb, slowB)
	}

	var da, dbg Diagnosis
	get(t, h, "/api/vms/"+ka+"/diagnosis", &da)
	get(t, h, "/api/vms/"+kb+"/diagnosis", &dbg)
	if da.VM.WriteNow == nil || dbg.VM.WriteNow == nil || !near(*da.VM.WriteNow, *ha.Write.Now) || !near(*dbg.VM.WriteNow, *hb.Write.Now) {
		t.Errorf("diagnosis write now %v / %v, hops %v / %v", fv(da.VM.WriteNow), fv(dbg.VM.WriteNow), *ha.Write.Now, *hb.Write.Now)
	}
	if !da.VM.Slow || dbg.VM.Slow {
		t.Errorf("diagnosis slow: %s %v, %s %v", ka, da.VM.Slow, kb, dbg.VM.Slow)
	}

	var lat struct{ Series map[string][]Series }
	get(t, h, "/api/vms/"+kb+"/latency?range=1h", &lat)
	for _, s := range lat.Series["sanset_vm_write_latency_ms"] {
		if s.Labels["vc"] != b.VC {
			t.Errorf("latency chart of %s carries %v", kb, s.Labels)
		}
	}
}

func fv(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// near: the demo's numbers move with the clock, and a slow run (-race) can
// read the same VM a moment apart; a namesake's numbers differ by far more.
func near(a, b float64) bool { return math.Abs(a-b) <= 0.01*math.Max(math.Abs(a), math.Abs(b))+1e-6 }

// A latency floor (minlat) with a name or cluster sort keeps that sort: it
// used to switch the list to slowest first while the header still showed
// the chosen sort.
func TestVMListMinLatKeepsSort(t *testing.T) {
	snaps := &Snapshots{}
	if err := snaps.LoadFile(fixtureDB(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	type row struct{ VC, Name, Cluster, Host string }
	var all struct {
		Rows  []row
		Total int
	}
	h0 := (&Server{Snaps: snaps}).Handler()
	if code := get(t, h0, "/api/vms?sort=name&limit=500", &all); code != 200 || len(all.Rows) < 3 {
		t.Fatalf("vms %d, %d rows", code, len(all.Rows))
	}
	// Latency grows down the name order, so slowest first is the reverse;
	// the first VM by name is under the floor.
	var res []string
	for i, r := range all.Rows {
		res = append(res, fmt.Sprintf(`{"metric":{"vc":%q,"vm":%q},"values":[[0,"%d"]]}`, r.VC, r.Name, 10+i))
	}
	vm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[%s]}}`, strings.Join(res, ","))
	}))
	defer vm.Close()
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()
	for _, sort := range []string{"name", "-name", "cluster", "-host"} {
		var want struct{ Rows []row }
		get(t, h, "/api/vms?limit=500&sort="+sort, &want)
		var exp []string
		for _, r := range want.Rows {
			if r != all.Rows[0] {
				exp = append(exp, r.VC+"/"+r.Name)
			}
		}
		var got struct {
			Rows  []row
			Total int
		}
		if code := get(t, h, "/api/vms?limit=500&minlat=10.5&sort="+sort, &got); code != 200 {
			t.Fatalf("%s: %d", sort, code)
		}
		var gk []string
		for _, r := range got.Rows {
			gk = append(gk, r.VC+"/"+r.Name)
		}
		if strings.Join(gk, ",") != strings.Join(exp, ",") || got.Total != len(exp) {
			t.Errorf("sort=%s minlat: got %v (total %d), want %v", sort, gk, got.Total, exp)
		}
	}
}

// A name in three vCenters (vcls agents, templates) must stay ambiguous: the
// third vCenter used to take it over, so a series without vc went to that VM.
func TestVMIndexThreeVCenters(t *testing.T) {
	vi := newVMIndex([]topology.VMKey{{VC: "vc01", Name: "tmpl"}, {VC: "vc02", Name: "tmpl"}, {VC: "vc03", Name: "tmpl"}})
	if got := vi.resolve("/tmpl"); got != "" {
		t.Errorf("resolve(/tmpl) = %q, want it dropped", got)
	}
	if vi.unique("vc03", "tmpl") {
		t.Error("tmpl is not unique to vc03")
	}
}
