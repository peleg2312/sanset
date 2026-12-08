package api

import (
	"fmt"
	"os"
	"testing"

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
	if os.Getenv(testclock.Env) != "" {
		fmt.Fprintln(os.Stderr, line)
	}
	os.Exit(m.Run())
}
