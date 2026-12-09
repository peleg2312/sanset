package powerflex

// Round 3: shapes and answers taken from Dell's own clients
// (docs/vendor/powerflex.md): goscaleio types/v1, csi-vxflexos, PyPowerFlex.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
)

// lbool is a bool field that never fails to decode: true, "true", "yes",
// 1 and "1" are true; anything else (false, null, "N/A") is false.
type lbool struct{ V bool }

func (b *lbool) UnmarshalJSON(raw []byte) error {
	s := strings.ToLower(strings.Trim(string(bytes.TrimSpace(raw)), `"`))
	b.V = s == "true" || s == "yes" || s == "1"
	return nil
}

// expandMapAll gives each volume mapped to all SDCs (mappingToAllSdcsEnabled)
// every SDC of the system (NVMe/TCP hosts aside: map-to-all is an SDC
// feature). Without it such a volume, whose mappedSdcInfo the gateway may
// leave empty, showed as mapped to nothing: "safe to unmask" in Reclaim.
func (inv *Inventory) expandMapAll() {
	var all []string
	for i, v := range inv.Volumes {
		if !v.AllSDCs {
			continue
		}
		if all == nil {
			for _, s := range inv.SDCs {
				if s.ID != "" && !strings.EqualFold(s.HostType, "NVMeHost") {
					all = append(all, s.ID)
				}
			}
		}
		sdcs := append(append([]string{}, v.SDCs...), all...)
		sort.Strings(sdcs)
		inv.Volumes[i].SDCs = slices.Compact(sdcs)
	}
}

// mapAllCount is how many volumes are mapped to all SDCs (probe note).
func (inv *Inventory) mapAllCount() int {
	n := 0
	for _, v := range inv.Volumes {
		if v.AllSDCs {
			n++
		}
	}
	return n
}

// poolMetrics reads the 5.x pool numbers. It asks for the names SANset uses;
// when the gateway refuses them (400: one name unknown on this release, such
// as raw_used, which no Dell client asks of a pool), it asks once more in the
// form Dell's own clients use (goscaleio GetMetrics, csi-vxflexos): no metric
// list, so every pool metric comes back. That form is kept from then on.
// Without it one unknown name lost every pool's capacity, each cycle.
func (c *Client) poolMetrics(ctx context.Context, ids []string) (gen2Values, time.Time, error) {
	c.mu.Lock()
	all := c.poolAllMetrics
	c.mu.Unlock()
	if !all {
		v, t, err := c.queryMetrics(ctx, "storage_pool", ids, gen2PoolMetrics)
		if !namesRefused(err) {
			return v, t, err
		}
		slog.Warn("powerflex: 5.x refused the pool metric names SANset asks; reading all pool metrics instead",
			"instance", c.src.Name, "err", err)
		c.mu.Lock()
		c.poolAllMetrics, c.poolNamesErr = true, err.Error()
		c.mu.Unlock()
	}
	return c.queryMetrics(ctx, "storage_pool", ids, nil)
}

// namesRefused says whether err is a 400 that is not about a deleted object:
// a metric name the gateway does not know.
func namesRefused(err error) bool {
	var se *httpx.StatusError
	return errors.As(err, &se) && se.Code == http.StatusBadRequest && !IsGone(err)
}

// metricsBody is a /dtapi query body; no names: the "metrics" key is left
// out and the gateway answers every metric of the type.
func metricsBody(resType string, ids, names []string) map[string]any {
	body := map[string]any{"resource_type": resType, "ids": ids}
	if names != nil {
		body["metrics"] = names
	}
	return body
}
