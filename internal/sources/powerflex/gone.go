package powerflex

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/sources"
)

// Volumes come and go all day: OpenShift deletes a PVC and csi-vxflexos
// deletes its volume within seconds. The volume list is read hourly, the
// statistics every 5 minutes, so a statistics call can ask for a volume that
// no longer exists. The gateway then leaves it out, or refuses the whole call
// ("Could not find the volume", HTTP 500 on 3.x/4.x; 400/404 elsewhere).
// Neither may mark the source bad or lose the other volumes' numbers: the
// collector reads the volume list again (1 GET), drops what is gone, and asks
// again for the rest (docs/powerflex.md, "Deleted volumes").

// goneRe matches a gateway's "this object does not exist" answer. A bare
// "404 page not found" (a gateway without the bulk statistics path) is not
// one: that refusal still falls back to the per-type query.
var goneRe = regexp.MustCompile(`(?i)(could ?not|cannot|can't|unable to) (find|locate)|(volume|object|vtree|instance|resource|id)[^"]{0,60}(not found|does not exist|doesn't exist|was not found|is invalid|not exist)|(invalid|unknown) (volume|object|vtree|instance|resource)[ _-]?(id)?|no such (volume|object)` +
	// "Error with details" answers carry only the MDM code (goscaleio
	// types/v1 Error.ErrorDetails, code.properties.go): VOL_NOT_FOUND, ...
	`|\b(vol|vtree|vtree_id|tgt_device|storage_pool|ini)_not_found\b`)

// goneBody says whether an answer body says an asked object does not exist.
func goneBody(body string) bool {
	return goneRe.MatchString(body) && !strings.Contains(strings.ToLower(body), "page not found")
}

// IsGone says whether err is the gateway refusing a call because an asked
// object (a deleted volume) does not exist.
func IsGone(err error) bool {
	var se *httpx.StatusError
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusInternalServerError, http.StatusUnprocessableEntity:
		return goneBody(se.Body)
	}
	return false
}

// finalAnswer is the httpx hook: a 500 that says the object is gone is not
// tried again (it will not come back; retries only load the gateway).
func finalAnswer(code int, body []byte) bool {
	// 501: the path is not on this version; asking again never helps.
	return code == http.StatusNotImplemented || code == http.StatusInternalServerError && goneBody(string(body))
}

func anyGone(errs []error) bool {
	for _, err := range errs {
		if IsGone(err) {
			return true
		}
	}
	return false
}

func withoutGone(errs []error) []error {
	var out []error
	for _, err := range errs {
		if !IsGone(err) {
			out = append(out, err)
		}
	}
	return out
}

// RecheckEvery spaces volume-list re-reads when volumes lack statistics but
// no deleted volume was found last time (a volume that exists and reports no
// numbers): one extra GET per quarter hour at most, not per cycle.
const RecheckEvery = 15 * time.Minute

// dropDeleted reads the volume list again and puts it in place of the
// inventory's, keeping each kept volume's allocated space. It reports
// whether the inventory changed. It does nothing when the list was read
// moments ago, when the last check found nothing (until RecheckEvery), or
// when the new list is empty or much thinner (an MDM switchover: the hourly
// read and its guard decide that case).
func (col *Collector) dropDeleted(ctx context.Context, now time.Time, refused bool) (removed int, changed bool) {
	if col.inv == nil || col.invAt.Equal(now) && !refused {
		return 0, false
	}
	if !refused && !col.recheckAt.IsZero() && now.Sub(col.recheckAt) < RecheckEvery {
		return 0, false
	}
	col.recheckAt = now
	fresh, _, err := col.c.readVolumes(ctx)
	if err != nil {
		slog.Warn("powerflex: re-read of the volume list failed", "instance", col.c.src.Name, "err", err)
		return 0, false
	}
	old := col.inv
	if sources.Shrunk(len(old.Volumes), len(fresh)) {
		return 0, false
	}
	byID := make(map[string]*int64, len(old.Volumes))
	for _, v := range old.Volumes {
		byID[v.ID] = v.AllocBytes
	}
	present := make(map[string]bool, len(fresh))
	for i, v := range fresh {
		present[v.ID] = true
		if a, ok := byID[v.ID]; ok && fresh[i].AllocBytes == nil {
			fresh[i].AllocBytes = a
		}
	}
	for _, v := range old.Volumes {
		if !present[v.ID] {
			removed++
		}
	}
	inv := *old
	inv.Volumes = fresh
	// A size the gateway sent as no number keeps the last known one, as in
	// the hourly read: else the topology shows 0 bytes and a "resized" change.
	keepSizes(&inv, old)
	inv.expandMapAll()
	if inv.Hash() == old.Hash() {
		return 0, false
	}
	col.recheckAt = time.Time{} // something changed: the next miss may check again at once
	col.inv = &inv
	if removed > 0 {
		slog.Info("powerflex: volumes deleted since the last inventory, dropped", "instance", col.c.src.Name, "deleted", removed, "volumes", len(fresh))
		metrics.Self.GetOrCreateCounter(fmt.Sprintf(`sanset_source_objects_deleted_total{source=%q,instance=%q}`, config.TypePowerFlex, col.c.src.Name)).Add(removed)
	}
	if col.Dir != "" {
		if err := inv.Save(col.Dir); err != nil {
			slog.Warn("powerflex: save inventory", "instance", col.c.src.Name, "err", err)
		}
	}
	return removed, true
}
