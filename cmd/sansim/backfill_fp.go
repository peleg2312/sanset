package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/peleg2312/sanset/internal/sim"
)

// backfillFPPlants writes 5 weeks of the planted storage groups' StorageGroup
// numbers (5-minute steps, from the fingerprint workload model) so the
// collector's workload fingerprints have a normal to compare with. The live
// sansim answers the same model for them (internal/sim/fingerprints.go).
func backfillFPPlants(c *http.Client, vm, path string) (int64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	var ps []sim.FPPlant
	if err := json.Unmarshal(b, &ps); err != nil {
		return 0, err
	}
	names := map[string]string{"HostIOs": "host_ios", "HostReads": "host_reads", "HostWrites": "host_writes", "HostMBs": "host_mbs",
		"MBRead": "mb_read", "MBWritten": "mb_written", "PercentRandomIO": "percent_random_io"}
	end := time.Now().Add(-3 * time.Hour).Truncate(5 * time.Minute)
	start := end.Add(-35 * 24 * time.Hour)
	var n int64
	for _, p := range ps {
		w := sim.FPWorkload(p)
		series := map[string]*exported{}
		for t := start; t.Before(end); t = t.Add(5 * time.Minute) {
			row := map[string]any{}
			sim.FPRow(w.At(t.Add(-time.Minute), time.Local), row)
			for f, v := range row {
				s := series[f]
				if s == nil {
					s = &exported{Metric: map[string]string{"__name__": "sanset_powermax_storage_group_" + names[f], "array": p.ArrayID, "id": p.SG, "instance": "backfill"}}
					series[f] = s
				}
				s.Timestamps = append(s.Timestamps, t.UnixMilli())
				s.Values = append(s.Values, v.(float64))
			}
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		for _, s := range series {
			enc.Encode(s)
			n += int64(len(s.Values))
		}
		r, err := c.Post(vm+"/api/v1/import", "application/json", &buf)
		if err != nil {
			return n, err
		}
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		if r.StatusCode/100 != 2 {
			return n, fmt.Errorf("import: HTTP %d", r.StatusCode)
		}
	}
	return n, nil
}
