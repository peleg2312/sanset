package sim

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Slow Unisphere (site bug 2026-12-09: "pmax partials every cycle on a
// performance read: StorageGroup performance categories context deadline
// exceeded; no NAA until a clean cycle"): on a big array the StorageGroup
// answer takes time in proportion to the window asked, and one array's
// device list is slow.
const (
	// FaultUniSlowSG: on unisphere-1 every StorageGroup performance answer
	// waits UniSlowPerHour per hour of time_range (UniSlowPerHour/12 for
	// the newest interval only), and the volumes list of its last array (the
	// only one when it has one) waits UniSlowVolumes.
	FaultUniSlowSG = "unisphere-slow-sg"
	// FaultUniSlowArray: on unisphere-1 every performance answer of its
	// first array waits UniSlowArrayAll for the whole category (newest
	// interval, KPI or All alike: 41 s and more on the site), and in
	// proportion for an "id in (...)" batch of UniSlowArrayGroups groups
	// at most. Only batches small enough answer inside a normal call time.
	FaultUniSlowArray = "unisphere-slow-array"
)

// UniSlowArrayAll is the wait of a whole-category read of unisphere-slow-array;
// UniSlowArrayGroups is how many ids that whole read stands for.
var (
	UniSlowArrayAll    = 150 * time.Second
	UniSlowArrayGroups = 1000
)

// UniSlowPerHour and UniSlowVolumes are the waits of unisphere-slow-sg
// (tests shrink them).
var (
	UniSlowPerHour = 20 * time.Second
	UniSlowVolumes = 40 * time.Second
)

func init() {
	FaultModes = append(FaultModes, FaultUniSlowSG, FaultUniSlowArray)
}

// uniSlow waits as unisphere-slow-sg describes, or until the caller gives up.
func (e *Estate) uniSlow(r *http.Request, idx int, arrays []int) {
	if e.Fault(FaultUniSlowArray) && idx == 0 && len(arrays) > 0 &&
		strings.Contains(r.URL.Path, "/"+e.ArrayIDs[arrays[0]]+"/performance-categories/") {
		d := UniSlowArrayAll
		for _, f := range strings.Split(r.URL.Query().Get("filter"), ",") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(f), "id in ("); ok {
				n := strings.Count(v, ";") + 1
				d = UniSlowArrayAll * time.Duration(min(n, UniSlowArrayGroups)) / time.Duration(UniSlowArrayGroups)
			}
		}
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-t.C:
		case <-r.Context().Done():
		}
		return
	}
	if !e.Fault(FaultUniSlowSG) || idx != 0 || len(arrays) == 0 {
		return
	}
	var d time.Duration
	switch p := r.URL.Path; {
	case strings.HasSuffix(p, "/performance-categories/StorageGroup"):
		d = UniSlowPerHour / 12
		for _, f := range strings.Split(r.URL.Query().Get("filter"), ",") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(f), "time_range eq "); ok {
				if h, err := strconv.Atoi(v); err == nil && h > 0 {
					d = time.Duration(h) * UniSlowPerHour
				}
			}
		}
	case strings.HasSuffix(p, "/volumes") && r.PathValue("id") == e.ArrayIDs[arrays[len(arrays)-1]]:
		d = UniSlowVolumes
	default:
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-r.Context().Done():
	}
}
