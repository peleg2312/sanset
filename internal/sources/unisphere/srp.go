package unisphere

import (
	"context"
	"encoding/json"
	"net/url"
	"time"

	"github.com/peleg2312/sanset/internal/metrics"
)

// SRPCapacity is one storage resource pool's space, in bytes.
type SRPCapacity struct {
	SRP                          string
	Total, Used, Subscribed      float64
	HaveTotal, HaveUsed, HaveSub bool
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
	var out []SRPCapacity
	for _, id := range list.SRPID {
		var one map[string]json.RawMessage
		if err := c.http.GetJSON(ctx, base+"/"+url.PathEscape(id), &one); err != nil {
			return out, err
		}
		out = append(out, parseSRP(id, one))
	}
	return out, nil
}

const (
	tb = 1 << 40
	gb = 1 << 30
)

func parseSRP(id string, obj map[string]json.RawMessage) SRPCapacity {
	s := SRPCapacity{SRP: id}
	var capm map[string]float64
	if raw, ok := obj["srp_capacity"]; ok {
		json.Unmarshal(raw, &capm)
	}
	if capm == nil { // older releases put the fields at the top level
		capm = map[string]float64{}
		for k, v := range obj {
			var f float64
			if json.Unmarshal(v, &f) == nil {
				capm[k] = f
			}
		}
	}
	pick := func(dst *float64, have *bool, keys map[string]float64) {
		for k, unit := range keys {
			if v, ok := capm[k]; ok {
				*dst, *have = v*unit, true
				return
			}
		}
	}
	pick(&s.Total, &s.HaveTotal, map[string]float64{"usable_total_tb": tb, "total_usable_cap_gb": gb})
	pick(&s.Used, &s.HaveUsed, map[string]float64{"usable_used_tb": tb, "total_allocated_cap_gb": gb})
	pick(&s.Subscribed, &s.HaveSub, map[string]float64{"subscribed_total_tb": tb, "total_subscribed_cap_gb": gb})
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
	}
	return out
}
