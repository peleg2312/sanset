package api

import (
	"strings"
	"testing"
)

// The ONTAP "where the time goes" line: the share is of the volume's
// latency, not the LUN's. Seen live: "11 ms of the LUN's 15 ms (normal not
// known yet) goes to Disks of the aggregate (99%)", where 11 of 15 is not 99%.
func TestNAWhereText(t *testing.T) {
	lun, vol := 15.0, 11.0
	got := naWhereText(&Check{Now: &lun}, &Check{Now: &vol}, "Disks of the aggregate", "99% of the volume's latency", "Most of the time is on disk.")
	for _, want := range []string{"The LUN answers in 15 ms", "Its volume spends 11 ms per I/O in disks of the aggregate (99% of the volume's latency).", "Most of the time is on disk."} {
		if !strings.Contains(got, want) {
			t.Errorf("%q\nmissing %q", got, want)
		}
	}
	if strings.Contains(got, "(99%)") || strings.Contains(got, "of the LUN's") {
		t.Errorf("share put next to the LUN's latency: %q", got)
	}
	if got := naWhereText(&Check{Now: &lun}, &Check{Now: &vol}, "Disks of the aggregate", "", "x"); strings.Contains(got, "()") {
		t.Errorf("empty share: %q", got)
	}
}
