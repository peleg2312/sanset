package sim

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"time"

	"github.com/peleg2312/sanset/internal/fingerprint"
)

// Workload fingerprints (docs/fingerprints.md). Every storage group's 5-minute
// row also carries MBRead, MBWritten and PercentRandomIO (what Unisphere's
// StorageGroup category sends with metric_type=All). Four storage groups follow
// the fingerprint workload model instead of plain noise, each with a planted
// change 36 to 60 hours before now (midnight UTC two days ago + 12 h):
// the second array a nightly backup moved 3 hours later, the third a
// ransomware-like write burst, the fourth a new application, the fifth a
// group gone quiet (with fewer arrays, several in one). `sansim backfill
// -plants <dir>/fingerprint-plants.json` writes their 4 weeks of history from
// the same model, so the collector's fingerprints find them.

// FPPlant is one planted storage group.
type FPPlant struct {
	Array              int // index in the estate
	ArrayID, SG, Plant string
	Arch               int
	At                 time.Time
}

// FPPlantAt is when the planted changes start: the same in every process
// started on the same UTC day (sansim and its backfill).
func FPPlantAt(now time.Time) time.Time {
	return now.UTC().Truncate(24 * time.Hour).Add(-36 * time.Hour)
}

// FPPlants lists the planted storage groups.
func (e *Estate) FPPlants(now time.Time) []FPPlant {
	kinds := []struct {
		plant string
		arch  int
	}{{fingerprint.PlantBackupMoved, fingerprint.ArchBackup}, {fingerprint.PlantRansomware, fingerprint.ArchOLTP},
		{fingerprint.PlantNewApp, fingerprint.ArchOLTP}, {fingerprint.PlantQuiet, fingerprint.ArchOLTP}}
	var out []FPPlant
	used := map[string]bool{}
	for i, k := range kinds {
		pref := 0
		if len(e.SGs) > 1 {
			pref = 1 + i%(len(e.SGs)-1) // arrays 1, 2, 3, 4
		}
		// The preferred array, else the next one with a quiet group left.
	search:
		for d := 0; d < len(e.SGs); d++ {
			a := (pref + d) % len(e.SGs)
			ids := sortedKeys(e.SGs[a])
			for j, id := range ids {
				if (j < 2 && len(ids) > 6) || e.HotSGs[a][id] || used[fmt.Sprint(a, id)] {
					continue
				}
				used[fmt.Sprint(a, id)] = true
				out = append(out, FPPlant{Array: a, ArrayID: e.ArrayIDs[a], SG: id, Plant: k.plant, Arch: k.arch, At: FPPlantAt(now)})
				break search
			}
		}
	}
	return out
}

// FPWorkload is the model of a planted storage group (keyed by array id).
func FPWorkload(p FPPlant) fingerprint.Workload {
	w := fingerprint.NewWorkload("sansim/"+p.ArrayID+"/"+p.SG, p.Arch, 2500)
	w.Plant, w.PlantAt = p.Plant, p.At
	return w
}

// WriteFPPlants saves the planted list for `sansim backfill -plants`.
func (e *Estate) WriteFPPlants(path string, now time.Time) error {
	b, _ := json.MarshalIndent(e.FPPlants(now), "", "  ")
	return os.WriteFile(path, b, 0o644)
}

// fpPlanted: array index -> storage group -> model (built once).
func (e *Estate) fpPlanted() map[int]map[string]fingerprint.Workload {
	e.fpInit(time.Now())
	return e.fpModels
}

// fpInit builds the planted models for plants placed relative to now (once).
func (e *Estate) fpInit(now time.Time) {
	e.fpOnce.Do(func() {
		e.fpModels = map[int]map[string]fingerprint.Workload{}
		for _, p := range e.FPPlants(now) {
			a := p.Array
			if e.fpModels[a] == nil {
				e.fpModels[a] = map[string]fingerprint.Workload{}
			}
			e.fpModels[a][p.SG] = FPWorkload(p)
		}
	})
}

// fpSGRow adds the fingerprint fields to a StorageGroup row, and for a
// planted group replaces its I/O numbers by the model's.
func (e *Estate) fpSGRow(a int, id string, t time.Time, row map[string]any) {
	if w, ok := e.fpPlanted()[a][id]; ok {
		x := w.At(t.Add(-time.Minute), time.Local) // the interval ending at t
		FPRow(x, row)
		return
	}
	ios, _ := row["HostIOs"].(float64)
	mbs, _ := row["HostMBs"].(float64)
	rd, _ := row["HostReads"].(float64)
	if ios > 0 {
		row["MBRead"] = mbs * rd / ios
		row["MBWritten"] = mbs * (ios - rd) / ios
	}
	row["PercentRandomIO"] = 40 + 50*noise(id+"rnd", t.Unix())
}

// FPRow writes a model sample as Unisphere StorageGroup fields.
func FPRow(x fingerprint.Sample, row map[string]any) {
	r, w := math.Round(x.R), math.Round(x.W)
	row["HostIOs"], row["HostReads"], row["HostWrites"] = r+w, r, w
	row["MBRead"], row["MBWritten"] = r*x.RKB/1024, w*x.WKB/1024
	row["HostMBs"] = (r*x.RKB + w*x.WKB) / 1024
	row["PercentRandomIO"] = 100 * x.Rand
}
