package sim

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Fault modes for sansim -fault (docs/simulation.md: partial outages). Each
// hits one object of one source, so the collector's last-good guards can be
// watched: the rest of the source must keep flowing and the topology must
// not lose the object.
const (
	FaultKupPartial  = "kup-partial"  // one vCenter's kuparashit file half-written
	FaultEmptyList   = "empty-list"   // pflex-01 volumes and one PowerMax array's volumes answer []
	FaultArrayBroken = "array-broken" // one PowerMax array answers 500 on /volumes
	FaultUCSEmpty    = "ucs-empty"    // UCS domain ucs-01 has 0 vHBAs
	FaultHarvestGap  = "harvest-gap"  // Harvest of the first ONTAP cluster is not pushed
	FaultNXAPIReject = "nxapi-reject" // the first switch rejects "show zoneset active"
	FaultThrottle    = "throttle"     // every fake source allows 2 calls a second and answers 429 (Retry-After 1) above it
	// FaultFieldDrift: from FieldDriftAfter on, unisphere-1's FEPort answers
	// call PercentBusy "PercentBusyPct" (an upgrade renamed it; docs/drift.md).
	FaultFieldDrift = "field-drift"
)

// FieldDriftAfter is when field-drift starts after sansim starts, so the
// collector first learns the old shape.
var FieldDriftAfter = 5 * time.Minute

// FaultModes lists every mode.
var FaultModes = []string{FaultKupPartial, FaultEmptyList, FaultArrayBroken, FaultUCSEmpty, FaultHarvestGap, FaultNXAPIReject, FaultThrottle, FaultFieldDrift}

// SetFaults turns on the given modes (comma list). Unknown names are an error.
func (e *Estate) SetFaults(list string) error {
	e.faults = map[string]bool{}
	e.started = time.Now()
	for _, f := range strings.Split(list, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		ok := false
		for _, m := range FaultModes {
			ok = ok || m == f
		}
		if !ok {
			return fmt.Errorf("unknown fault %q (modes: %s)", f, strings.Join(FaultModes, ", "))
		}
		e.faults[f] = true
	}
	return nil
}

// fieldDrifted: field-drift is on and has started.
func (e *Estate) fieldDrifted(idx int) bool {
	return idx == 0 && e.Fault(FaultFieldDrift) && time.Since(e.started) >= FieldDriftAfter
}

// Fault reports whether a mode is on.
func (e *Estate) Fault(mode string) bool { return e.faults[mode] }

// faultArray is the array id a PowerMax fault hits on Unisphere idx, or "".
// empty-list takes the first array of unisphere-1; array-broken the last
// array of unisphere-2 (unisphere-1 when there is one server), so both
// modes can run together on different arrays.
func (e *Estate) faultArray(idx int, arrays []int, mode string) string {
	if !e.Fault(mode) || len(arrays) == 0 {
		return ""
	}
	switch mode {
	case FaultEmptyList:
		if idx == 0 {
			return e.ArrayIDs[arrays[0]]
		}
	case FaultArrayBroken:
		if idx == 1%e.Scale.Unispheres && (idx != 0 || len(arrays) > 1 || !e.Fault(FaultEmptyList)) {
			return e.ArrayIDs[arrays[len(arrays)-1]]
		}
	}
	return ""
}

// TruncateExport cuts the first vCenter export in dir in half, as a copy
// caught mid-write would be. It returns the file it cut.
func TruncateExport(dir string) (string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) == 0 {
		return "", fmt.Errorf("no exports in %s", dir)
	}
	sort.Strings(files)
	b, err := os.ReadFile(files[0])
	if err != nil {
		return "", err
	}
	return files[0], os.WriteFile(files[0], b[:len(b)/2], 0o644)
}
