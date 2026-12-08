package demo

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// The demo's PowerFlex system has a healthy protection domain (one SDS down
// is survivable) and a rebuilding one (check first).
func TestDemoPowerFlexImpact(t *testing.T) {
	e := Build(Full) // the PowerFlex case pools need site scale (cases pick hosts)
	path := filepath.Join(t.TempDir(), "topology.db")
	if _, err := topology.Build(context.Background(), path, e.Exports, e.Inputs); err != nil {
		t.Fatal(err)
	}
	s, err := topology.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, c := range []struct{ value, verdict, reason string }{
		{pfSystem + "/sds-02", topology.PFSurvivable, "One copy"},
		{pfSystem + "/sds-08", topology.PFCheckFirst, "SP_REBUILD: rebuild running"},
	} {
		im, err := s.Impact(context.Background(), "sds", c.value)
		if err != nil {
			t.Fatal(err)
		}
		pf := im.PowerFlex
		if pf == nil || pf.Verdict != c.verdict || !strings.Contains(strings.Join(pf.Reasons, " "), c.reason) || pf.VMs == 0 {
			t.Errorf("%s: %+v", c.value, pf)
		}
	}
}
