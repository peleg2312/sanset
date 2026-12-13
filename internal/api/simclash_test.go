package api

import (
	"context"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sim"
	"github.com/peleg2312/sanset/internal/sources/aria"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestSimVMNameClash runs the simulator's same-named VMs (one slow and one
// healthy per pair, in two vCenters) through the real Aria collector, the
// topology build and the API: the VM page, the VM list sorted by latency
// and the diagnosis keep every pair apart. (One cycle of samples gives no
// normal, so "slow" itself is not judged here; TestVMNameClash covers it.)
func TestSimVMNameClash(t *testing.T) {
	e := sim.New(sim.Small, 1)
	dir := t.TempDir()
	if err := e.WriteExports(dir); err != nil {
		t.Fatal(err)
	}
	ex, err := kuparashit.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, ex, topology.Inputs{}); err != nil {
		t.Fatal(err)
	}

	ariaSrv := httptest.NewServer(e.Aria(0))
	defer ariaSrv.Close()
	t.Setenv("SIM_PW", "x")
	src := config.Source{Name: "aria-sim", Type: config.TypeAria, URL: ariaSrv.URL, Username: "ro", PasswordEnv: "SIM_PW"}
	src.Interval.Duration = 5 * time.Minute
	src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
	src.Aria = config.AriaOptions{BatchSize: 200, PageSize: 150, ResourceKind: "VirtualMachine", StatKeys: config.DefaultAriaStatKeys}
	c, err := aria.New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := aria.NewCollector(c)
	col.VCNames = func() []string { return []string{"vc01", "vc02"} }
	res, err := col.Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var store promFake
	for _, s := range res.Samples {
		l := map[string]string{}
		for _, x := range s.Labels {
			l[x.Name] = x.Value
		}
		store = append(store, promSeries{name: s.Name, labels: l, v: s.Value})
	}
	vm := httptest.NewServer(store)
	defer vm.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	h := (&Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}}).Handler()

	pairs := map[string][2]string{} // name -> slow key, healthy key
	for k, slow := range e.Clash {
		vc, name, _ := cutVM(k)
		p := pairs[name]
		if slow {
			p[0] = vc
		} else {
			p[1] = vc
		}
		pairs[name] = p
	}
	if len(pairs) < 2 {
		t.Fatalf("%d clash pairs", len(pairs))
	}
	for name, p := range pairs {
		ks, kh := p[0]+"/"+name, p[1]+"/"+name
		var hs, hh HopHealth
		get(t, h, "/api/vms/"+ks+"/hops", &hs)
		get(t, h, "/api/vms/"+kh+"/hops", &hh)
		if hs.Write.Now == nil || hh.Write.Now == nil || *hs.Write.Now <= 5 || *hh.Write.Now > 5 {
			t.Errorf("hops: %s %v (slow), %s %v (healthy)", ks, fv(hs.Write.Now), kh, fv(hh.Write.Now))
			continue
		}
		var list struct {
			Rows  []topology.VMRow
			Total int
		}
		get(t, h, "/api/vms?sort=-lat&limit=50&q="+url.QueryEscape(name), &list)
		var vcs []string
		for _, r := range list.Rows {
			if r.Name == name {
				vcs = append(vcs, r.VC)
			}
		}
		if len(vcs) != 2 || vcs[0] != p[0] || vcs[1] != p[1] {
			t.Errorf("list of %s sorted by latency: vCenters %v, want %s first", name, vcs, p[0])
		}
		var ds, dh Diagnosis
		get(t, h, "/api/vms/"+ks+"/diagnosis", &ds)
		get(t, h, "/api/vms/"+kh+"/diagnosis", &dh)
		if ds.VM.WriteNow == nil || dh.VM.WriteNow == nil || !near(*ds.VM.WriteNow, *hs.Write.Now) || !near(*dh.VM.WriteNow, *hh.Write.Now) {
			t.Errorf("diagnosis of %s: %v / %v, hops %v / %v", name, fv(ds.VM.WriteNow), fv(dh.VM.WriteNow), *hs.Write.Now, *hh.Write.Now)
		}
	}
}

func cutVM(k string) (vc, name string, ok bool) {
	for i := 0; i < len(k); i++ {
		if k[i] == '/' {
			return k[:i], k[i+1:], true
		}
	}
	return "", k, false
}
