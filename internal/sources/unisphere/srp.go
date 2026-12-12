package unisphere

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
)

// SRPCapacity is one storage resource pool's space, in bytes.
type SRPCapacity struct {
	SRP                          string
	Total, Used, Subscribed      float64
	HaveTotal, HaveUsed, HaveSub bool
	// Eff: the Dell efficiency and snapshot numbers of the same answer
	// (srp_efficiency and the snapshot keys of srp_capacity; srpeff.go).
	Eff SRPEfficiency
}

// SRPs reads every SRP's capacity on one array (hourly, 1 + #SRP calls).
// The enhanced API has no capacity object, so this uses the classic
// sloprovisioning endpoint (GET, read-only):
//
//	GET /univmax/restapi/{ver}/sloprovisioning/symmetrix/{id}/srp        -> {"srpId": [...]}
//	GET /univmax/restapi/{ver}/sloprovisioning/symmetrix/{id}/srp/{srp}  -> {"srp_capacity": {...}}
//
// srp_capacity keys differ between releases: usable_total_tb/usable_used_tb/
// subscribed_total_tb (9.2+) or total_usable_cap_gb/total_allocated_cap_gb/
// total_subscribed_cap_gb (older). Both are read; see docs/capacity.md.
func (c *Client) SRPs(ctx context.Context, apiVersion, array string) ([]SRPCapacity, error) {
	base := "/univmax/restapi/" + url.PathEscape(apiVersion) + "/sloprovisioning/symmetrix/" + url.PathEscape(array) + "/srp"
	var list struct {
		SRPID []string `json:"srpId"`
	}
	if err := c.http.GetJSON(ctx, base, &list); err != nil {
		return nil, err
	}
	// One SRP that fails is left out (the caller keeps its last hour's
	// numbers); the others are still read. A busy answer stops at once.
	var out []SRPCapacity
	var errs []error
	for _, id := range list.SRPID {
		var one map[string]json.RawMessage
		if err := c.http.GetJSON(ctx, base+"/"+url.PathEscape(id), &one); err != nil {
			errs = append(errs, fmt.Errorf("srp %s: %w", id, err))
			if httpx.IsUnavailable(err) {
				break
			}
			continue
		}
		out = append(out, parseSRP(id, one))
	}
	return out, errors.Join(errs...)
}

// mergeSRPs is the new read plus, for each SRP it lacks, last hour's
// numbers (a partial read must not drop a pool's capacity).
func mergeSRPs(now, prev []SRPCapacity) []SRPCapacity {
	out := append([]SRPCapacity{}, now...)
	for _, p := range prev {
		if !slices.ContainsFunc(now, func(s SRPCapacity) bool { return s.SRP == p.SRP }) {
			out = append(out, p)
		}
	}
	return out
}

const (
	tb = 1 << 40
	gb = 1 << 30
)

func parseSRP(id string, obj map[string]json.RawMessage) SRPCapacity {
	s := SRPCapacity{SRP: id}
	// Values may come as numbers or as text ("252.0", "1,024.5", "N/A",
	// null): a value SANset cannot read is left out, not read as 0.
	var capm map[string]any
	if raw, ok := obj["srp_capacity"]; ok {
		json.Unmarshal(raw, &capm)
	}
	if capm == nil { // older releases put the fields at the top level
		capm = map[string]any{}
		for k, v := range obj {
			var x any
			if json.Unmarshal(v, &x) == nil {
				capm[k] = x
			}
		}
	}
	// Top level too: some releases carry the _gb fields beside (or instead of)
	// srp_capacity. Keys are tried in order (TB form first), so a response
	// with both forms gives the same number every hour, not a map-order pick.
	top := map[string]any{}
	for k, v := range obj {
		var x any
		if k != "srp_capacity" && json.Unmarshal(v, &x) == nil {
			top[k] = x
		}
	}
	type key struct {
		name string
		unit float64
	}
	pick := func(dst *float64, have *bool, keys ...key) {
		for _, src := range []map[string]any{capm, top} {
			for _, k := range keys {
				if v, ok := sizeOf(src[k.name], k.unit); ok {
					*dst, *have = float64(v), true
					return
				}
			}
		}
	}
	pick(&s.Total, &s.HaveTotal, key{"usable_total_tb", tb}, key{"total_usable_cap_gb", gb})
	pick(&s.Used, &s.HaveUsed, key{"usable_used_tb", tb}, key{"total_allocated_cap_gb", gb})
	pick(&s.Subscribed, &s.HaveSub, key{"subscribed_total_tb", tb}, key{"total_subscribed_cap_gb", gb})
	s.Eff = parseSRPEfficiency(obj, capm)
	return s
}

func srpSamples(instance, array string, srps []SRPCapacity, now time.Time) []metrics.Sample {
	var out []metrics.Sample
	for _, s := range srps {
		l := []metrics.Label{metrics.L("instance", instance), metrics.L("array", array), metrics.L("srp", s.SRP)}
		if s.HaveTotal {
			out = append(out, metrics.NewSample("sanset_powermax_srp_capacity_bytes", s.Total, now, l...))
		}
		if s.HaveUsed {
			out = append(out, metrics.NewSample("sanset_powermax_srp_used_bytes", s.Used, now, l...))
		}
		if s.HaveSub {
			out = append(out, metrics.NewSample("sanset_powermax_srp_subscribed_bytes", s.Subscribed, now, l...))
		}
		out = append(out, srpEffSamples(s.Eff, now, l)...)
	}
	return out
}
