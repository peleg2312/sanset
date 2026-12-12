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
	// FaultRollout: a version change under way (docs/rollouts.md). Every other
	// switch reports NX-OS 9.4(2) instead of 9.4(1) (healthy); the first host
	// cluster reports ESXi 8.0.3-24280767 instead of 8.0.3-24022510, and its
	// HBA links flap now and then (bad). Start sansim without it, let the
	// collector build a snapshot, then restart sansim with it.
	FaultRollout = "rollout"
	// FaultFieldDrift: from FieldDriftAfter on, unisphere-1's FEPort answers
	// call PercentBusy "PercentBusyPct" (an upgrade renamed it; docs/drift.md).
	FaultFieldDrift = "field-drift"
	FaultNXAPILarge = "nxapi-large" // MDS answers over 1 MB get 413 (as NX-API above 10 MB); chunk mode still works
	// FaultUCSNoStats: UCS Central answers fcStats and fcErrStats with no
	// objects and dcxVc with none (as UCS Central 2.0+ most likely does on site).
	FaultUCSNoStats = "ucs-no-stats"
	// FaultUCSFI plants FI problems (docs/ucs.md): ucs-01 FI-B uplink 1/4
	// down with a major fault (port-channel 20 on 3 of 4), ucs-02 FI-A
	// uplinks at about 92% (UCS counters and the MDS end), ucs-03 FI-B
	// uplink 1/2 counting CRC errors.
	FaultUCSFI = "ucs-fi"
	// FaultDropField: unisphere-1's StorageGroup answers never carry
	// WriteResponseTime (a field the VM page needs; docs/field-checks.md).
	FaultDropField = "drop-field"
)

// FieldDriftAfter is when field-drift starts after sansim starts, so the
// collector first learns the old shape.
var FieldDriftAfter = 5 * time.Minute

// FaultModes lists every mode.
var FaultModes = []string{FaultKupPartial, FaultEmptyList, FaultArrayBroken, FaultUCSEmpty, FaultHarvestGap, FaultNXAPIReject, FaultThrottle, FaultRollout, FaultFieldDrift, FaultNXAPILarge, FaultUCSNoStats, FaultUCSFI, FaultDropField, FaultUCSServerLink}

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
	e.plantCombo() // combined causes (faults_combo.go)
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

// Versions the fake sources report (FaultRollout changes some of them).
const (
	simNXOS, simNXOSNew = "9.4(1)", "9.4(2)"
	simESXi, simESXiNew = "8.0.3-24022510", "8.0.3-24280767"
	simHBADriver        = "lpfc 14.2.0.10"
)

// switchVersion is the NX-OS release switch i reports.
func (e *Estate) switchVersion(i int) string {
	if e.Fault(FaultRollout) && i%2 == 0 {
		return simNXOSNew
	}
	if v := e.releaseVersion(i); v != "" {
		return v
	}
	return simNXOS
}

// rolloutHost: the host is in the cluster that got the new ESXi build.
func (e *Estate) rolloutHost(h *Host) bool {
	return e.Fault(FaultRollout) && len(e.Hosts) > 0 && h.Cluster == e.Hosts[0].Cluster
}

// rolloutFlap: an HBA of a rollout host is down for one 5-minute poll in 12.
func (e *Estate) rolloutFlap(wwpn string, now int64) bool {
	if !e.Fault(FaultRollout) {
		return false
	}
	e.rollOnce.Do(func() {
		e.rollHBAs = map[string]bool{}
		for _, h := range e.Hosts {
			if e.rolloutHost(h) {
				e.rollHBAs[h.HBA[0]], e.rollHBAs[h.HBA[1]] = true, true
			}
		}
	})
	return e.rollHBAs[wwpn] && (now/300+int64(fnvIdx(wwpn, 12)))%12 == 0
}
