package sim

import (
	"encoding/json"
	"strings"
)

// SAN Analytics fault modes (docs/simulation.md): analytics answers as real
// switches print them when something is off.
const (
	// FaultMDSAnalyticsText: every analytics switch of fabric A answers the
	// flow queries with a line of text, not JSON ("% Query timed out").
	FaultMDSAnalyticsText = "mds-analytics-text"
	// FaultMDSAnalyticsNoLat: fabric A's analytics switches print flow rows
	// without the time totals (a release or view that names them otherwise).
	FaultMDSAnalyticsNoLat = "mds-analytics-nolat"
	// FaultMDSAnalyticsHalf: the target-side view is refused on every
	// analytics switch; the initiator-side rows still answer.
	FaultMDSAnalyticsHalf = "mds-analytics-half"
)

func init() {
	FaultModes = append(FaultModes, FaultMDSAnalyticsText, FaultMDSAnalyticsNoLat, FaultMDSAnalyticsHalf)
}

// mdsAnalyticsFault rewrites the analytics answer text of switch i. ok false
// means the command is refused with a CLI error.
func (e *Estate) mdsAnalyticsFault(i int, cmd, text string) (string, bool) {
	if !strings.Contains(cmd, "_it_flow") && !strings.Contains(cmd, "_itl_flow") {
		return text, true
	}
	_, fabric := e.SwitchName(i)
	switch {
	case e.Fault(FaultMDSAnalyticsHalf) && strings.Contains(cmd, "scsi_target_"):
		return "", false
	case e.Fault(FaultMDSAnalyticsText) && fabric == "A" && strings.Contains(text, "values"):
		return "% Query timed out, retry later\n", true
	case e.Fault(FaultMDSAnalyticsNoLat) && fabric == "A" && strings.Contains(text, "values"):
		var doc struct {
			Values map[string]map[string]any `json:"values"`
		}
		if json.Unmarshal([]byte(text), &doc) != nil {
			return text, true
		}
		for _, row := range doc.Values {
			for k := range row {
				if strings.Contains(k, "_time") && k != "read_io_completion_time_max" && k != "write_io_completion_time_max" {
					delete(row, k)
				}
			}
		}
		b, _ := json.Marshal(doc)
		return string(b), true
	}
	return text, true
}
