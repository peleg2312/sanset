package sim

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources"
	"github.com/peleg2312/sanset/internal/sources/aria"
)

func simAria(t *testing.T, e *Estate, idx int, user string) *aria.Collector {
	t.Helper()
	srv := httptest.NewServer(e.Aria(idx))
	t.Cleanup(srv.Close)
	t.Setenv("SIM_PW", "x")
	src := config.Source{Name: "aria-sim", Type: config.TypeAria, URL: srv.URL, Username: user, PasswordEnv: "SIM_PW"}
	src.Interval.Duration = 5 * time.Minute
	src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
	src.Aria = config.AriaOptions{BatchSize: 50, PageSize: 1000, ResourceKind: "VirtualMachine", StatKeys: config.DefaultAriaStatKeys}
	c, err := aria.New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := aria.NewCollector(c)
	col.VCNames = func() []string {
		var out []string
		for i := range e.Scale.VCenters {
			out = append(out, fmt.Sprintf("vc%02d", i+1))
		}
		return out
	}
	return col
}

func TestAriaBadPasswordNotHammered(t *testing.T) {
	e := New(Small, 1)
	e.SetFaults(FaultAriaBadPassword)
	col := simAria(t, e, 0, "svc-"+t.Name())
	before := AriaSignIns()
	now := time.Now()
	var err error
	for i := range 6 {
		_, err = col.Cycle(context.Background(), now.Add(time.Duration(i)*5*time.Minute))
	}
	if n := AriaSignIns() - before; n != 1 {
		t.Errorf("%d refused sign-ins in 6 cycles, want 1", n)
	}
	if !strings.Contains(sources.Explain(err), "lockout") {
		t.Errorf("reason %q", sources.Explain(err))
	}
}

func TestAriaNotCollecting(t *testing.T) {
	e := New(Small, 1)
	e.SetFaults(FaultAriaNotCollecting)
	r, err := simAria(t, e, 0, "nc").Cycle(context.Background(), time.Now())
	if err == nil || r.Pull.OK || !strings.Contains(err.Error(), "NO_DATA_RECEIVING") {
		t.Fatalf("err %v ok %v, want not collecting naming the adapters", err, r.Pull.OK)
	}
	if e.Scale.Arias > 1 {
		if _, err := simAria(t, e, 1, "nc").Cycle(context.Background(), time.Now()); err != nil {
			t.Errorf("aria-2 must not be hit: %v", err)
		}
	}
}

func TestAriaGoneVMs(t *testing.T) {
	e := New(Small, 1)
	e.SetFaults(FaultAriaGoneVMs)
	r, err := simAria(t, e, 0, "gone").Cycle(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	gone := -1.0
	for _, s := range r.State {
		if s.Name == "sanset_aria_resources_not_existing" {
			gone = s.Value
		}
	}
	if gone != 20 {
		t.Errorf("gone VMs %v, want 20", gone)
	}
	for _, s := range r.Samples {
		for _, l := range s.Labels {
			if l.Name == "vm" && strings.HasSuffix(l.Value, "-deleted") {
				t.Fatalf("numbers for a NOT_EXISTING VM: %+v", s)
			}
		}
	}
}
