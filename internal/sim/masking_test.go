package sim

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/sources/unisphere"
	"github.com/peleg2312/sanset/internal/topology"
)

// TestSimPortGroupImpact runs the real MDS and Unisphere collectors against
// the small estate, builds the topology and takes down the two array ports of
// the planted narrow port group (NarrowPortGroup): the host is zoned to four
// array ports, its masking view uses two, so its VMs on that storage group
// lose access. With the masking data dropped the same window says fewer
// paths and that it judged by zoning alone.
func TestSimPortGroupImpact(t *testing.T) {
	e := New(Small, 1)
	np := e.NarrowPortGroup()
	if np == nil {
		t.Fatal("no narrow port group case")
	}
	dir := t.TempDir()
	if err := e.WriteExports(dir); err != nil {
		t.Fatal(err)
	}
	ex, err := kuparashit.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
	ctx := context.Background()
	parse := func(yaml, url string) config.Source {
		cfg, err := config.Parse([]byte("sources:\n  - " + yaml + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		s := cfg.Sources[0]
		s.URL = url
		s.Budget.MaxCallsPerSecond = 1000
		return s
	}
	var in topology.Inputs
	invDir := t.TempDir()
	for i := 0; i < Small.Switches; i++ {
		srv := httptest.NewServer(e.MDS(i))
		name, fab := e.SwitchName(i)
		resetMDSLogins(t) // one test's refused login must not hold the next one's
		c, err := mds.New(parse(fmt.Sprintf("{name: %s, type: mds, url: https://x.example, username: ro, password_file: %s, mds: {fabric: %s}}", name, pw, fab), srv.URL), nil)
		if err != nil {
			t.Fatal(err)
		}
		col := mds.NewCollector(c, invDir)
		if _, err := col.Cycle(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		srv.Close()
	}
	if in.Fabric, err = mds.LoadDir(invDir); err != nil || len(in.Fabric) != Small.Switches {
		t.Fatalf("fabric %d %v", len(in.Fabric), err)
	}
	for i := 0; i < Small.Unispheres; i++ {
		srv := httptest.NewServer(e.Unisphere(i))
		c, err := unisphere.New(parse(fmt.Sprintf("{name: unisphere-%d, type: unisphere, url: https://x.example, username: ro, password_file: %s}", i+1, pw), srv.URL), nil)
		if err != nil {
			t.Fatal(err)
		}
		col := unisphere.NewCollector(c)
		col.Dir = invDir
		if _, err := col.Cycle(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		srv.Close()
	}
	if in.PowerMax, err = unisphere.LoadDir(invDir); err != nil {
		t.Fatal(err)
	}
	views := 0
	for _, inv := range in.PowerMax {
		for _, a := range inv.Arrays {
			if a.Masking == nil {
				t.Fatalf("array %s: masking not read", a.Array)
			}
			views += len(a.Masking.Views)
		}
	}
	if views == 0 {
		t.Fatal("no masking views")
	}
	els := []topology.Element{{Kind: "arrayport", Value: np.Array + "/" + np.Ports[0]}, {Kind: "arrayport", Value: np.Array + "/" + np.Ports[1]}}
	impact := func(name string, in topology.Inputs) *topology.Impact {
		path := filepath.Join(t.TempDir(), name+".db")
		if _, err := topology.Build(ctx, path, ex, in); err != nil {
			t.Fatal(err)
		}
		snap, err := topology.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer snap.Close()
		im, err := snap.ImpactMany(ctx, els)
		if err != nil {
			t.Fatal(err)
		}
		return im
	}
	onHost := func(vs []topology.ImpactVM) int {
		n := 0
		for _, v := range vs {
			if v.Host == np.Host.Name {
				n++
			}
		}
		return n
	}

	im := impact("masked", in)
	if onHost(im.LoseAccess) == 0 {
		t.Errorf("with port groups: no VM of %s loses access; lose access %d, fewer paths %d (%d on the host)",
			np.Host.Name, len(im.LoseAccess), len(im.LoseRedundancy), onHost(im.LoseRedundancy))
	}
	for _, v := range im.LoseAccess {
		if v.Host != np.Host.Name {
			t.Errorf("only %s's VMs should lose access, got %+v", np.Host.Name, v)
		}
	}
	if im.ByZoning != 0 {
		t.Errorf("with port groups: %d lanes by zoning alone (%s)", im.ByZoning, im.ByZoningNote)
	}

	// No masking data (e.g. an older saved inventory): today's answer, said so.
	var bare []*unisphere.Inventory
	for _, inv := range in.PowerMax {
		c := *inv
		c.Arrays = append([]unisphere.ArrayInventory(nil), inv.Arrays...)
		for i := range c.Arrays {
			c.Arrays[i].Masking = nil
		}
		bare = append(bare, &c)
	}
	in.PowerMax = bare
	im = impact("zoning", in)
	if len(im.LoseAccess) != 0 || onHost(im.LoseRedundancy) == 0 || im.ByZoning == 0 || !strings.Contains(im.ByZoningNote, "zoning alone") {
		t.Errorf("zoning alone: lose access %d, fewer paths on host %d, by zoning %d %q", len(im.LoseAccess), onHost(im.LoseRedundancy), im.ByZoning, im.ByZoningNote)
	}
}
