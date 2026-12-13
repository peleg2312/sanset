package api

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestPathIODemo: per-path I/O on the demo estate: the live read names each
// path's HBA, switch port and array port, finds the planted slow path and
// idle path, and the stored view says how to get numbers when none are kept.
func TestPathIODemo(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a demo estate")
	}
	e := demo.Build(demo.Scale{VCenters: 3, Hosts: 160, VMs: 2400})
	db := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), db, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	dm := &demo.Metrics{E: e, NoBaselines: true}
	vm := httptest.NewServer(dm)
	defer vm.Close()
	col := httptest.NewServer(&demo.OnDemand{M: dm})
	defer col.Close()
	snaps := &Snapshots{}
	if err := snaps.LoadFile(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(snaps.Close)
	srv := &Server{Snaps: snaps, Metrics: &VMClient{URL: vm.URL}, CollectorURL: col.URL}
	h := srv.Handler()
	vcOf := func(host string) string {
		for _, x := range e.Exports {
			if _, ok := x.ESX[host]; ok {
				return x.VC
			}
		}
		t.Fatalf("no demo host %s", host)
		return ""
	}
	for _, c := range []struct{ host, flag string }{
		{demo.DemoSlowPathHost, "Much slower"},
		{demo.DemoIdlePathHost, "No I/O"},
	} {
		var a PathIOAnswer
		if code := get(t, h, "/api/hosts/"+vcOf(c.host)+"/"+c.host+"/paths/live", &a); code != 200 {
			t.Fatalf("%s live: %d", c.host, code)
		}
		if !a.Covered || !a.Live || len(a.Paths) < 4 {
			t.Fatalf("%s live: %+v", c.host, a)
		}
		named, flagged := 0, 0
		for _, p := range a.Paths {
			if p.Target != "" && p.Target != p.TargetWWPN && p.TargetHref != "" {
				named++
			}
			if strings.HasPrefix(p.Flag, c.flag) {
				flagged++
			}
		}
		if named == 0 {
			t.Errorf("%s: no path names its array port or LIF: %+v", c.host, a.Paths[0])
		}
		if flagged == 0 || len(a.Problems) == 0 {
			t.Errorf("%s: no path flagged %q; problems %+v", c.host, c.flag, a.Problems)
		}
		// One bad path over many devices is one line, not one per device.
		if flagged > 1 && (len(a.Problems) >= flagged || !strings.Contains(a.Problems[0].Text, "devices")) {
			t.Errorf("%s: %d flagged paths, problems not folded: %+v", c.host, flagged, a.Problems)
		}
		// One device only.
		naa := a.Paths[0].NAA
		var one PathIOAnswer
		get(t, h, "/api/hosts/"+vcOf(c.host)+"/"+c.host+"/paths/live?naa="+naa, &one)
		for _, p := range one.Paths {
			if !strings.EqualFold(p.NAA, naa) {
				t.Errorf("asked %s, got a path of %s", naa, p.NAA)
			}
		}
		if len(one.Paths) == 0 {
			t.Errorf("%s: no paths for %s", c.host, naa)
		}
	}
	// Stored view: the demo cycle keeps no per-path numbers: the paths are
	// listed and the note says to read them now.
	var st PathIOAnswer
	host := demo.DemoSlowPathHost
	if code := get(t, h, "/api/hosts/"+vcOf(host)+"/"+host+"/paths/io", &st); code != 200 || !st.Covered || st.Stored || len(st.Paths) == 0 || !strings.Contains(st.Note, "Read them now") {
		t.Errorf("stored view: %d %+v", code, st)
	}
}

// TestPathFindings: the path checks on made-up numbers.
func TestPathFindings(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	tr, fa := true, false
	cases := []struct {
		name  string
		paths []PathIO
		want  string // a word of the first problem, "" none
	}{
		{"even", []PathIO{
			{NAA: "naa.1", Policy: "VMW_PSP_RR", State: "active", ReadIOPS: f(50), ReadMs: f(1)},
			{NAA: "naa.1", Policy: "VMW_PSP_RR", State: "active", ReadIOPS: f(52), ReadMs: f(1.1)},
		}, ""},
		{"idle on round robin", []PathIO{
			{NAA: "naa.1", Policy: "VMW_PSP_RR", State: "active", ReadIOPS: f(100), ReadMs: f(1)},
			{NAA: "naa.1", Policy: "VMW_PSP_RR", State: "active", ReadIOPS: f(0), ReadMs: f(1)},
		}, "carries no I/O"},
		{"idle on fixed is fine", []PathIO{
			{NAA: "naa.1", Policy: "VMW_PSP_FIXED", State: "active", ReadIOPS: f(100), ReadMs: f(1)},
			{NAA: "naa.1", Policy: "VMW_PSP_FIXED", State: "active", ReadIOPS: f(0), ReadMs: f(1)},
		}, ""},
		{"idle non-optimized is fine", []PathIO{
			{NAA: "naa.1", Policy: "VMW_PSP_RR", State: "active", ALUA: "optimized", Working: &tr, ReadIOPS: f(100), ReadMs: f(1)},
			{NAA: "naa.1", Policy: "VMW_PSP_RR", State: "active", ALUA: "non-optimized", Working: &fa, ReadIOPS: f(0), ReadMs: f(1)},
		}, ""},
		{"slow path", []PathIO{
			{NAA: "naa.1", Policy: "VMW_PSP_RR", State: "active", ReadIOPS: f(50), ReadMs: f(1)},
			{NAA: "naa.1", Policy: "VMW_PSP_RR", State: "active", ReadIOPS: f(50), ReadMs: f(1.2)},
			{NAA: "naa.1", Policy: "VMW_PSP_RR", State: "active", ReadIOPS: f(50), ReadMs: f(22)},
		}, "runs 22.0 ms"},
		{"non-optimized carries it", []PathIO{
			{NAA: "naa.1", Policy: "VMW_PSP_RR", State: "active", ALUA: "optimized", ReadIOPS: f(5), ReadMs: f(1)},
			{NAA: "naa.1", Policy: "VMW_PSP_RR", State: "active", ALUA: "non-optimized", ReadIOPS: f(95), ReadMs: f(1.5)},
		}, "non-optimized"},
		{"dead", []PathIO{
			{NAA: "naa.1", State: "dead"},
			{NAA: "naa.1", State: "active", ReadIOPS: f(10)},
		}, "is dead"},
	}
	for _, c := range cases {
		shares(c.paths)
		got := pathFindings(c.paths)
		switch {
		case c.want == "" && len(got) > 0:
			t.Errorf("%s: unexpected %+v", c.name, got)
		case c.want != "" && (len(got) == 0 || !strings.Contains(got[0].Text, c.want)):
			t.Errorf("%s: got %+v, want %q", c.name, got, c.want)
		}
	}
}
