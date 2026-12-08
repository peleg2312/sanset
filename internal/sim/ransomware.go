package sim

import (
	"strings"
	"sync"
	"time"
)

var (
	simStartOnce sync.Once
	simStart     time.Time
)

// PlantedRansomSG is the storage group whose data stops reducing an hour
// after sansim starts (encrypted writes), for the ransomware signal: the
// first cluster group of the first array.
func (e *Estate) PlantedRansomSG() (array int, sg string) {
	if len(e.SGs) == 0 {
		return 0, ""
	}
	for _, g := range sortedKeys(e.SGs[0]) {
		if !strings.HasSuffix(g, "_RDM") {
			return 0, g
		}
	}
	return 0, ""
}

// SGUnreducible is a group's unreducible share of its data and its data
// reduction ratio at t: steady per group (10% to 35%), except the planted one.
func (e *Estate) SGUnreducible(a int, sg string, t time.Time) (share, drr float64) {
	simStartOnce.Do(func() { simStart = time.Now() })
	share = 0.10 + 0.25*float64(fnvIdx("unred"+sg, 1000))/1000
	if pa, psg := e.PlantedRansomSG(); pa == a && psg == sg && t.Sub(simStart) > time.Hour {
		share = 0.82
	}
	// Reducible data reduces about 4:1; unreducible not at all.
	drr = 1 / (share + (1-share)/4)
	return share, drr
}
