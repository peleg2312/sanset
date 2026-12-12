package demo

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/peleg2312/sanset/internal/topology"
)

// pfCasePool is the pool of a PowerFlex case (its VM's volume's pool).
func pfCasePool(e *Estate, cause string) string {
	_, vm := e.ScenarioVM(cause)
	for _, v := range e.PFCaseVols {
		if v.Name == "vol_"+vm {
			return v.Pool
		}
	}
	return ""
}

// The demo's PowerFlex system has a healthy protection domain (one SDS down
// is survivable) and a rebuilding one (check first).
func TestDemoPowerFlexImpact(t *testing.T) {
	e := Build(Scale{VCenters: 14, Hosts: 400, VMs: 4000})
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
		{pfSystem + "/sds-08", topology.PFCheckFirst, pfCasePool(e, "pf-rebuild") + ": rebuild running"},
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
