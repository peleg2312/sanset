package demo_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/topology"
)

// The demo shows port-channel members leaving, joining and going down in
// What changed, and its planted duplicate FLOGI in the health checks.
func TestDemoPortChannelAndDupFLOGI(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the demo history")
	}
	ctx := context.Background()
	scale := demo.Scale{VCenters: 2, Hosts: 64, VMs: 300}
	path := filepath.Join(t.TempDir(), "topology.db")
	now := time.Now().Truncate(time.Minute)
	for _, p := range demo.Past(now) {
		past := demo.Build(scale)
		p.Shape(past)
		past.Inputs.At = p.At
		if _, err := topology.Build(ctx, path, past.Exports, past.Inputs); err != nil {
			t.Fatal(err)
		}
	}
	e := demo.Build(scale)
	e.Inputs.At = now
	if _, err := topology.Build(ctx, path, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	s, err := topology.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pg, err := s.Changes(ctx, topology.ChangeQuery{Kinds: []string{topology.ChangePortChannel}}, topology.Page{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	acts := map[string]int{}
	for _, r := range pg.Rows {
		acts[r.Action]++
		t.Logf("%s %s: %s", r.At, r.Action, r.Detail)
	}
	for _, a := range []string{"left", "joined", "member down", "member up"} {
		if acts[a] != 1 {
			t.Errorf("%d %q rows, want 1 (%v)", acts[a], a, acts)
		}
	}
	if demo.DupFLOGI[0] == "" {
		t.Fatal("no duplicate FLOGI planted")
	}
	fs, err := s.Findings(ctx, "wwpn_dup_flogi")
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 1 || !strings.HasPrefix(fs[0].Object, demo.DupFLOGI[0]) {
		t.Errorf("findings %v, want one for %v", fs, demo.DupFLOGI)
	}
}
