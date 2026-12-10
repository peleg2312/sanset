package sim

import (
	"testing"
	"time"

	"github.com/peleg2312/sanset/internal/fingerprint"
)

// Four storage groups carry a planted workload change; every row has the
// fingerprint fields, and they add up to the group's totals.
func TestSimFingerprintPlants(t *testing.T) {
	e := New(Small, 1)
	now := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)
	e.fpInit(now) // the clock rule: plants placed from the test's own now
	ps := e.FPPlants(now)
	if len(ps) != 4 {
		t.Fatalf("plants %+v", ps)
	}
	seen := map[string]bool{}
	for _, p := range ps {
		seen[p.Plant] = true
		if e.HotSGs[p.Array][p.SG] || !p.At.Equal(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)) {
			t.Errorf("plant %+v", p)
		}
	}
	for _, k := range fingerprint.Plants {
		if !seen[k] {
			t.Errorf("no %s plant", k)
		}
	}
	row := map[string]any{"HostIOs": 1000.0, "HostReads": 600.0, "HostMBs": 20.0}
	e.fpSGRow(0, "SG_NOT_PLANTED", now, row)
	if r, w := row["MBRead"].(float64), row["MBWritten"].(float64); r+w < 19.99 || r+w > 20.01 || row["PercentRandomIO"] == nil {
		t.Errorf("row %+v", row)
	}
	// A planted group follows the model: its quiet plant is quiet after the plant.
	for _, p := range ps {
		if p.Plant != fingerprint.PlantQuiet {
			continue
		}
		before, after := map[string]any{}, map[string]any{}
		e.fpSGRow(p.Array, p.SG, p.At.Add(-3*24*time.Hour), before)
		e.fpSGRow(p.Array, p.SG, p.At.Add(50*time.Hour), after)
		if after["HostIOs"].(float64) > 0.2*before["HostIOs"].(float64) {
			t.Errorf("quiet plant: %v then %v IOPS", before["HostIOs"], after["HostIOs"])
		}
	}
}
