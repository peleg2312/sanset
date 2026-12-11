package api

import (
	"fmt"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
	"github.com/peleg2312/sanset/internal/topology"
)

// lagLimit is how old a source's newest data may be before the Sources page
// calls it late: two intervals. The kuparashit API's lag is the vCenter
// inventory's age (when it last changed), not a sample time: it is late
// after kuparashit.StaleAfter (a day) without one change.
func lagLimit(st *SourceStatus, interval time.Duration) time.Duration {
	if isKupAPI(st) {
		return max(2*interval, kuparashit.StaleAfter)
	}
	return 2 * interval
}

// lagWhy says why a source is late by its lag.
func lagWhy(st *SourceStatus) string {
	lag := time.Duration(*st.LagSeconds * float64(time.Second))
	if isKupAPI(st) {
		return fmt.Sprintf("the vCenter inventory has not changed for %s: is the export behind the kuparashit API running?", shortDur(lag.Round(time.Hour)))
	}
	return fmt.Sprintf("newest data is %s old", lag.Round(time.Minute))
}

// isKupAPI: a kuparashit API source (not the topology build's own row,
// "on change", which reports as kuparashit too).
func isKupAPI(st *SourceStatus) bool {
	return st.Type == config.TypeKuparashit && st.Interval != "on change"
}

// snapOrNil is the current snapshot, or nil when none is loaded (or the
// server has no snapshot holder, as in some tests).
func (s *Server) snapOrNil() (*topology.Snapshot, error) {
	if s.Snaps == nil {
		return nil, nil
	}
	return s.Snaps.Get()
}
