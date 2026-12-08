package sim

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/ocp"
	"github.com/peleg2312/sanset/internal/sources/powerflex"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestSimTopologyCases builds a topology from the small estate through the
// real kuparashit, PowerFlex and OpenShift readers and finds every planted
// case: stale RDMs, LUN conflicts, two owners on one volume (PowerFlex in
// two clusters, a PowerMax datastore under a PV) and the unmapped PowerFlex
// datastores, and nothing else of those kinds.
func TestSimTopologyCases(t *testing.T) {
	s := Small
	s.OCPClusters = 2
	e := New(s, 1)
	dir := t.TempDir()
	if err := e.WriteExports(dir); err != nil {
		t.Fatal(err)
	}
	ex, err := kuparashit.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SIM_PW", "x")
	src := func(typ, url string, i int) config.Source {
		c := config.Source{Name: fmt.Sprintf("%s-%d", typ, i), Type: typ, URL: url, Username: "ro", PasswordEnv: "SIM_PW"}
		c.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
		return c
	}
	ctx := context.Background()
	var in topology.Inputs
	for i := 0; i < s.PowerFlex; i++ {
		srv := httptest.NewServer(e.PowerFlex(i))
		defer srv.Close()
		c, err := powerflex.New(src(config.TypePowerFlex, srv.URL, i), nil)
		if err != nil {
			t.Fatal(err)
		}
		inv, err := c.ReadInventory(ctx, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		in.PowerFlex = append(in.PowerFlex, inv)
	}
	for i := 0; i < s.OCPClusters; i++ {
		srv := httptest.NewServer(e.OpenShift(i))
		defer srv.Close()
		c, err := ocp.New(src(config.TypeOCP, srv.URL, i), nil)
		if err != nil {
			t.Fatal(err)
		}
		inv, err := c.ReadInventory(ctx, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		inv.Cluster = fmt.Sprintf("ocp%d", i+1)
		in.OpenShift = append(in.OpenShift, inv)
	}
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(ctx, path, ex, in); err != nil {
		t.Fatal(err)
	}
	snap, err := topology.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	issues, err := snap.IssueCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if issues["rdm_no_hosts"] != len(e.StaleRDMs) || issues["lun_conflict"] != len(e.Conflicts) {
		t.Errorf("issues %v: want %d stale RDMs and %d conflicts", issues, len(e.StaleRDMs), len(e.Conflicts))
	}
	// Volume 0 of every system is an ESXi datastore PowerFlex maps to no SDC.
	if issues["powerflex_unmapped_in_use"] != s.PowerFlex {
		t.Errorf("unmapped in use: %d, want %d", issues["powerflex_unmapped_in_use"], s.PowerFlex)
	}
	fs, err := snap.Findings(ctx, "volume_two_owners")
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != len(e.TwoOwners) {
		t.Fatalf("two owners: %d findings, want %d: %+v", len(fs), len(e.TwoOwners), fs)
	}
	all := ""
	for _, f := range fs {
		all += f.Object + " " + f.Detail + " " + strings.Join(f.Refs, " ") + "\n"
	}
	for _, c := range e.TwoOwners {
		want := c.Object
		if strings.Contains(want, "/") { // PowerFlex: the finding names the volume
			want = "2 OpenShift clusters"
		}
		if !strings.Contains(all, want) {
			t.Errorf("case %s (%s) not found in:\n%s", c.What, c.Object, all)
		}
	}
}
