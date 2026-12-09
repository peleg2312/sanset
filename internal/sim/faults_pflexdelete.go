package sim

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// FaultPFlexDelete: OpenShift deletes PVCs all through the run, and
// csi-vxflexos deletes their PowerFlex volumes (docs/simulation.md). About 1
// volume in 40 of every PowerFlex system disappears at its own minute, 1 to
// 55 minutes after sansim starts, so deletions land between the collector's
// hourly volume list and its 5-minute statistics. A gone volume leaves the
// volume list, and a statistics call that names it (or its VTree) gets what
// each gateway answers: 4.x "HTTP 500 Could not find the volume" for the
// whole call, 3.6 (one system in three) leaves it out, 5.x /dtapi answers 400.
// The OpenShift PVs on those volumes leave the PV list too, except one in four
// kept Released with the stale volume handle (reclaim policy Retain).
const FaultPFlexDelete = "pflex-delete"

func init() { FaultModes = append(FaultModes, FaultPFlexDelete) }

// pfDeleteAt is when volume (or VTree) id is deleted; false for the
// volumes that are never deleted (snapshots and their parents included, so
// the restore-point rules keep their objects).
func (e *Estate) pfDeleteAt(id string) (time.Time, bool) {
	if !e.Fault(FaultPFlexDelete) || len(id) != 16 {
		return time.Time{}, false
	}
	if strings.HasPrefix(id, "77") { // a VTree: "77" + the volume id without its "4a"
		id = "4a" + id[2:]
	}
	if !strings.HasPrefix(id, "4a1b") || fnvIdx(id, 40) != 7 {
		return time.Time{}, false
	}
	// Volumes 1 and 3 (ids ...01 and ...03) carry the snapshots.
	if n := id[8:]; n == "00000001" || n == "00000003" {
		return time.Time{}, false
	}
	return e.started.Add(time.Duration(1+fnvIdx(id+"@", 55)) * time.Minute), true
}

// pfDeleted says whether volume (or VTree) id is gone by now.
func (e *Estate) pfDeleted(id string) bool {
	at, ok := e.pfDeleteAt(id)
	return ok && !time.Now().Before(at)
}

// pfRefuseGone answers a statistics call that names a deleted object as the
// gateway does and reports true; a 3.6 gateway leaves the object out (false).
func (e *Estate) pfRefuseGone(w http.ResponseWriter, idx int, ids []string, gen2 bool) bool {
	if !e.Fault(FaultPFlexDelete) || (!gen2 && idx%3 == 0) {
		return false
	}
	for _, id := range ids {
		if !e.pfDeleted(id) {
			continue
		}
		w.Header().Set("Content-Type", "application/json")
		if gen2 {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]any{"message": "Resource volume with id " + id + " not found", "httpStatusCode": 400})
			return true
		}
		if e.pfDetailsGone(w) { // -fault pflex-error-details
			return true
		}
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]any{"message": "Could not find the volume", "httpStatusCode": 500, "errorCode": 79})
		return true
	}
	return false
}

// pvGone says whether an OpenShift PV's PowerFlex volume is deleted, and
// whether the PV stays (Released, stale handle) instead of leaving the list.
func (e *Estate) pvGone(handle string) (gone, released bool) {
	i := strings.LastIndexByte(handle, '-')
	if i < 0 || !e.pfDeleted(handle[i+1:]) {
		return false, false
	}
	return true, fnvIdx(handle, 4) == 0
}

// AgeFaults moves the fault clock back by d, as if sansim had run d longer
// (tests: every pflex-delete volume is gone after 55 minutes).
func (e *Estate) AgeFaults(d time.Duration) { e.started = e.started.Add(-d) }
