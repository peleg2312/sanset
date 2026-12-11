package vcenter

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/sim"
)

// TestLivePaths: one host's per-path numbers in ONE call, the paths of one
// device or (no device) of the devices its VMs use, capped; the counter
// instances built from the WWNs are ESXi's own runtime names.
func TestLivePaths(t *testing.T) {
	e := sim.New(sim.Small, 1)
	srv := httptest.NewTLSServer(e.VCenter(0))
	defer srv.Close()
	src := simSource(t, "vc-a", srv.URL)
	src.VCenter.PathLUNs = 1 // keep the runtime names, to check the built ones against them
	cl, err := New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := NewCollector(cl)
	ctx := context.Background()
	defer col.Close(ctx)
	if _, err := col.LivePaths(ctx, "anything", "", time.Now()); err != ErrNoHost {
		t.Fatalf("before the first inventory: %v, want ErrNoHost", err)
	}
	if _, err := col.Cycle(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	var h *Host
	for _, x := range col.Inventory().Hosts {
		if len(x.MP) > 0 && (h == nil || x.MOID < h.MOID) {
			h = x
		}
	}
	if h == nil {
		t.Fatal("no host with a multipath table in the fake")
	}
	canon := map[string]string{}
	for _, l := range h.LUNs {
		canon[l.Key] = l.Canonical
	}
	var naa string
	built := 0
	for _, m := range h.MP {
		for _, p := range m.Paths {
			for _, a := range h.HBAs {
				if a.Key == p.Adapter {
					if b := fcPathName(a, p, canon[m.LUNKey]); b != p.Name {
						t.Fatalf("built path name %q, ESXi's %q", b, p.Name)
					}
					built++
				}
			}
		}
		if naa == "" && len(m.Paths) >= 2 {
			naa = canon[m.LUNKey]
		}
	}
	if built == 0 || naa == "" {
		t.Fatalf("no FC paths in the fake host (%d built)", built)
	}
	before := cl.Stats().Calls
	lp, err := col.LivePaths(ctx, strings.ToUpper(h.Name), strings.ToUpper(naa), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if n := cl.Stats().Calls - before; n != 1 {
		t.Errorf("live path read took %d calls, want 1", n)
	}
	if lp.Host != h.Name || len(lp.Paths) < 2 {
		t.Fatalf("live paths %+v", lp)
	}
	var share float64
	for _, p := range lp.Paths {
		if !strings.EqualFold(p.NAA, naa) || p.HBA == "" || p.HBAWWPN == "" || p.TargetWWPN == "" || p.State == "" || p.Policy == "" {
			t.Errorf("path %+v", p)
		}
		if !p.HasSamples || len(p.Points) < 10 || p.ReadIOPS == nil || p.ReadMs == nil || p.PeakMs == nil || p.Share == nil {
			t.Errorf("path numbers %+v", p)
			continue
		}
		share += *p.Share
	}
	if share < 0.98 || share > 1.02 {
		t.Errorf("shares add up to %.2f, want 1", share)
	}
	all, err := col.LivePaths(ctx, h.MOID, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Paths) == 0 || len(all.Paths) > LivePathCap {
		t.Errorf("host paths %d (cap %d)", len(all.Paths), LivePathCap)
	}
}
