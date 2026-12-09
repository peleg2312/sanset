package powerflex

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/sim"
)

// pflex-wrong-password through the real collector: at most 2 failed
// sign-ins (4.x and 3.x login once each) over several cycles.
func TestCycleSimWrongPassword(t *testing.T) {
	e := sim.New(sim.Small, 1)
	if err := e.SetFaults(sim.FaultPFWrongPassword); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.PowerFlex(e.Scale.PowerFlex - 1))
	defer srv.Close()
	c, _ := New(source(t, srv.URL), nil)
	col := NewCollector(c, t.TempDir())
	before := sim.Refused401.Load()
	var err error
	for i := 0; i < 3; i++ {
		_, err = col.Cycle(context.Background(), time.Now().Add(time.Duration(i)*time.Hour))
	}
	if n := sim.Refused401.Load() - before; n > 2 {
		t.Fatalf("%d failed sign-ins, want at most 2", n)
	}
	if k, _, _ := httpx.Explain(err); k != httpx.KindAuthPaused {
		t.Fatalf("kind %q: %v", k, err)
	}
}
