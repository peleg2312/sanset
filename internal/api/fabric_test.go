package api

import (
	"fmt"
	"testing"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

func TestFabricHealthCut(t *testing.T) {
	h := &FabricHealth{PortsSeen: 6260}
	// worst first, as loadFabric leaves them: down, errors, drain, busy
	for i, st := range []string{portDown, portErrors, portErrors, portDrain, portDrain, portDrain, portBusy} {
		f := "A"
		if i%2 == 1 {
			f = "B"
		}
		h.Problems = append(h.Problems, ProblemPort{Switch: "mds", Port: fmt.Sprint(i), Fabric: f, State: st})
	}
	for _, c := range []struct {
		name            string
		fabric, kind    string
		limit           int
		want, wantTotal int
		truncated       bool
		firstPort       string
	}{
		{"all fits", "", "", 200, 7, 7, false, "0"},
		{"worst two", "", "", 2, 2, 7, true, "0"},
		{"drain only", "", portDrain, 2, 2, 3, true, "3"},
		{"fabric B", "B", "", 10, 3, 3, false, "1"},
		{"fabric B drain", "B", portDrain, 10, 2, 2, false, "3"},
		{"none", "", portNoZone, 10, 0, 0, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := h.cut(c.fabric, c.kind, c.limit)
			if len(out.Problems) != c.want || out.ProblemsTotal != c.wantTotal || out.Truncated != c.truncated {
				t.Fatalf("%d rows, total %d, truncated %t; want %d, %d, %t", len(out.Problems), out.ProblemsTotal, out.Truncated, c.want, c.wantTotal, c.truncated)
			}
			if c.want > 0 && out.Problems[0].Port != c.firstPort {
				t.Errorf("first row %s, want %s", out.Problems[0].Port, c.firstPort)
			}
			if out.ProblemCounts[portDrain] != 3 || out.ProblemCounts[portErrors] != 2 || out.ProblemCounts[portDown] != 1 {
				t.Errorf("counts per kind cover every problem port: %v", out.ProblemCounts)
			}
			if out.Problems == nil {
				t.Error("Problems must stay a list, not null")
			}
		})
	}
	if len(h.Problems) != 7 || h.ProblemCounts != nil {
		t.Error("cut changed the cached answer")
	}
}

func TestClassifyPortUsesThresholds(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	used := topology.FabricPort{Logins: 1, WWPN: "10:00:00:00:00:00:00:01", Zoned: true}
	def := config.DefaultThresholds
	strict := def
	strict.PortWarn, strict.PortBad, strict.TxWaitWarn = 50, 60, 0.5
	for _, c := range []struct {
		name      string
		util, txw *float64
		th        config.Thresholds
		want      string
	}{
		{"util 65% default", f(0.65), nil, def, portOK},
		{"util 65% strict", f(0.65), nil, strict, portBusy},
		{"util 75% default", f(0.75), nil, def, portBusy},
		{"txwait 0.6% default", nil, f(0.6), def, portOK},
		{"txwait 0.6% strict", nil, f(0.6), strict, portDrain},
		{"txwait 1% default", nil, f(1), def, portDrain},
	} {
		pp := ProblemPort{Util: c.util, TxWaitPct: c.txw}
		classifyPort(&pp, used, false, &c.th)
		if pp.State != c.want {
			t.Errorf("%s: %s, want %s", c.name, pp.State, c.want)
		}
	}
	pp := ProblemPort{Util: f(0.95)}
	classifyPort(&pp, used, false, &def)
	if pp.Cause != "Port saturated" {
		t.Errorf("95%%: cause %q", pp.Cause)
	}
}
