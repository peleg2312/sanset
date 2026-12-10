package collector

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources/mds"
)

// A switch added before others moves their stagger slots; their jobs keep
// their client and collector state (hourly inventory, 6-hour optics and
// health times) instead of being rebuilt and re-reading everything.
func TestSlotMoveKeepsSwitchState(t *testing.T) {
	pw := filepath.Join(t.TempDir(), "pw")
	os.WriteFile(pw, []byte("x"), 0o600)
	mk := func(name string) config.Source {
		s := config.Source{Name: name, Type: config.TypeMDS, URL: "https://127.0.0.1:1", Username: "u", PasswordFile: pw}
		s.Interval.Duration = time.Hour
		s.MDS.Fabric = "A"
		return s
	}
	cfg := &config.Config{}
	cfg.Collector.TopologyPath = filepath.Join(t.TempDir(), "topology.db")
	cfg.Collector.Reemit.Duration = time.Hour
	cfg.Sources = []config.Source{mk("mds-a01"), mk("mds-a02")}
	c, _ := New(cfg, &memSink{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.lead(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	client := func(name string) *mds.Client {
		c.od.mu.RLock()
		defer c.od.mu.RUnlock()
		return c.od.mds[name]
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for i := 0; i < 400 && !ok(); i++ {
			time.Sleep(5 * time.Millisecond)
		}
		if !ok() {
			t.Fatal(what)
		}
	}
	waitFor("switches did not start", func() bool { return client("mds-a01") != nil && client("mds-a02") != nil })
	a1, a2 := client("mds-a01"), client("mds-a02")

	// A cycle the move cancels leaves its running mark set (tracked skips
	// the clear on a cancel); the move must clear it.
	mark := `sanset_source_cycle_started_timestamp{source="mds",instance="mds-a01"}`
	metrics.Gauge(mark, 1234)

	n := *cfg
	n.Sources = []config.Source{mk("mds-a00"), mk("mds-a01"), mk("mds-a02")}
	c.Reload(&n)
	waitFor("mds-a00 did not start", func() bool { return client("mds-a00") != nil })
	if client("mds-a01") != a1 || client("mds-a02") != a2 {
		t.Fatal("a slot move rebuilt the moved switches' jobs (state lost)")
	}
	var sb strings.Builder
	metrics.WritePrometheus(&sb)
	if strings.Contains(sb.String(), mark+" 1234") {
		t.Fatal("a slot move left the cancelled cycle's running mark set")
	}
	c.srcMu.Lock()
	active := len(c.active)
	c.srcMu.Unlock()
	if active != 3 {
		t.Fatalf("%d active jobs", active)
	}
}
