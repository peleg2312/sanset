package sim

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/aria"
)

// aria-peak-keys: the collector finds the KB-style peaks on the statkeys
// answer and stores them under the peak metric names; the probe names them.
func TestAriaPeakKeys(t *testing.T) {
	e := New(Small, 1)
	if err := e.SetFaults(FaultAriaPeakKeys); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e.Aria(0))
	defer srv.Close()
	t.Setenv("SIM_PW", "x")
	src := config.Source{Name: "aria-sim", Type: config.TypeAria, URL: srv.URL, Username: "ro", PasswordEnv: "SIM_PW"}
	src.Interval.Duration = 5 * time.Minute
	src.Budget = config.Budget{MaxSessions: 2, MaxCallsPerSecond: 1000}
	src.Aria = config.AriaOptions{BatchSize: 50, PageSize: 1000, ResourceKind: "VirtualMachine", StatKeys: config.DefaultAriaStatKeys}
	c, err := aria.New(src, nil)
	if err != nil {
		t.Fatal(err)
	}
	col := aria.NewCollector(c)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	now := time.Now()
	got := map[string]int{}
	for i := range 2 { // the first cycle learns the keys, the second asks them
		r, err := col.Cycle(ctx, now.Add(time.Duration(i-1)*5*time.Minute))
		if err != nil || !r.Pull.OK {
			t.Fatalf("cycle failed: %v", err)
		}
		if i == 1 {
			for _, s := range r.Samples {
				got[s.Name]++
			}
		}
	}
	for _, m := range []string{aria.PeakReadLatency, aria.PeakWriteLatency, aria.PeakLatency, aria.PeakReadIOPS, aria.PeakWriteIOPS, aria.PeakDiskQueue, aria.PeakReadKBps, aria.PeakWriteKBps} {
		if got[m] == 0 {
			t.Errorf("no %s samples", m)
		}
	}
	pc, _ := aria.New(src, nil)
	rep := pc.Probe(ctx, time.Now())
	var lines []string
	for _, ch := range rep.Checks {
		lines = append(lines, ch.Detail)
	}
	if all := strings.Join(lines, "\n"); !strings.Contains(all, "virtualDisk|peakReadLatency") {
		t.Errorf("probe does not name the peak keys:\n%s", all)
	}
}
