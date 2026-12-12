package api

import (
	"fmt"
	"os"
	"testing"

	"github.com/peleg2312/sanset/internal/demo"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/testclock"
)

// TestMain pins the local clock for every test here (internal/testclock):
// the demo estate's day and week shapes and the code that reads local hours
// (what-if, quiet windows, report days, investigation windows) see a
// working day at 14:00 whenever CI runs, not the evening or the backup
// window. SANSET_TEST_CLOCK moves it (23:55, 00:05, Sat 01:00) or turns it
// off; a sweep over hours runs the slow tests once per value.
func TestMain(m *testing.M) {
	line := testclock.Pin(os.Getenv(testclock.Env), "14:00")
	// The demo estate's curves read one fixed moment too (same weekday and
	// hour), so its noise and incident numbers are the same on every run.
	if ref, ok := testclock.Ref(); ok {
		demo.PinClock(ref)
		line += "; demo curves read " + ref.Format("Mon 2006-01-02 15:04 -0700")
	}
	// The fake VictoriaMetrics here keeps no answer cache and some tests
	// count queries: one query per chart, as before the two-part ask
	// (internal/metrics freshCut, tested there against a real one).
	metrics.FreshSplit.Store(false)
	if os.Getenv(testclock.Env) != "" {
		fmt.Fprintln(os.Stderr, line)
	}
	os.Exit(m.Run())
}
