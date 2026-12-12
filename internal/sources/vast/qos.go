package vast

import (
	"context"
	"fmt"
	"strings"

	"github.com/peleg2312/sanset/internal/metrics"
)

// QoSPolicy is a VMS QoS policy (qospolicies/). Field names differ between
// VMS releases and are unverified on site: limits come flat or nested under
// static_limits / capacity_limits, per TB in capacity mode.
type QoSPolicy struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Mode as VMS sends it, lower case (static, used_capacity,
	// provisioned_capacity ...). When the limits are per TB it holds
	// "capacity", so the numbers are never read as absolute.
	Mode string `json:"mode,omitempty"`
	// PerTB: the limits are per TB of capacity (capacity_limits, *_per_tb).
	PerTB bool `json:"per_tb,omitempty"`
	// Max limits; 0 = none. Total is a combined read+write limit.
	ReadIOPS  float64 `json:"read_iops,omitempty"`
	WriteIOPS float64 `json:"write_iops,omitempty"`
	TotalIOPS float64 `json:"total_iops,omitempty"`
	ReadMBs   float64 `json:"read_mbs,omitempty"`
	WriteMBs  float64 `json:"write_mbs,omitempty"`
	TotalMBs  float64 `json:"total_mbs,omitempty"`
}

// Label is the policy's name for metrics (its id when it has none).
func (p QoSPolicy) Label() string { return firstNonEmpty(p.Name, p.ID) }

// qosPolicyOf reads one policy leniently.
func qosPolicyOf(o obj) QoSPolicy {
	p := QoSPolicy{ID: o.str("id"), Name: o.str("name"), Mode: strings.ToLower(o.str("mode", "policy_type", "limit_type"))}
	type lim struct {
		dst  *float64
		keys []string
	}
	lims := []lim{
		{&p.ReadIOPS, []string{"max_reads_iops", "max_read_iops"}},
		{&p.WriteIOPS, []string{"max_writes_iops", "max_write_iops"}},
		{&p.TotalIOPS, []string{"max_iops", "max_total_iops"}},
		{&p.ReadMBs, []string{"max_reads_bw_mbps", "max_read_bw_mbps"}},
		{&p.WriteMBs, []string{"max_writes_bw_mbps", "max_write_bw_mbps"}},
		{&p.TotalMBs, []string{"max_bw_mbps", "max_total_bw_mbps"}},
	}
	// Absolute limits first (flat, then static_limits), then per TB.
	for _, l := range lims {
		for _, prefix := range []string{"", "static_limits."} {
			if *l.dst > 0 {
				break
			}
			for _, k := range l.keys {
				if v, ok := o.num(prefix + k); ok && v > 0 {
					*l.dst = v
					break
				}
			}
		}
	}
	if p.ReadIOPS+p.WriteIOPS+p.TotalIOPS+p.ReadMBs+p.WriteMBs+p.TotalMBs == 0 {
		for _, l := range lims {
			for _, prefix := range []string{"capacity_limits.", ""} {
				if *l.dst > 0 {
					break
				}
				for _, k := range l.keys {
					if v, ok := o.num(prefix + k + "_per_tb"); ok && v > 0 {
						*l.dst, p.PerTB = v, true
						break
					}
				}
			}
		}
	}
	if p.PerTB && !strings.Contains(p.Mode, "capacity") {
		p.Mode = "capacity"
	}
	if p.Mode == "" {
		p.Mode = "static"
	}
	return p
}

// readQoS reads the QoS policies (one call per inventory). A version without
// them (404/405/501, or 400) is named in Absent; the next hourly inventory
// asks again. Asked without fields=: a 400 there would turn fields= off for
// every other list of this client.
func (c *Client) readQoS(ctx context.Context, inv *Inventory) {
	items, err := c.List(ctx, "qospolicies", nil, nil)
	switch {
	case err != nil && (missing(err) || refused(err)):
		inv.Absent = append(inv.Absent, "qospolicies")
		return
	case err != nil:
		inv.Problems = append(inv.Problems, fmt.Sprintf("qospolicies not read: %v", err))
		return
	}
	inv.QoSRead = true
	for _, m := range items {
		if p := qosPolicyOf(obj(m)); p.ID != "" || p.Name != "" {
			inv.QoSPolicies = append(inv.QoSPolicies, p)
		}
	}
}

// qosSamples: each view with a QoS policy, its max limits and an info
// series. view is the label the view's volumes carry (path, else name).
func qosSamples(inv *Inventory, add func(string, float64, ...metrics.Label)) {
	if !inv.QoSRead {
		return
	}
	pol := map[string]QoSPolicy{}
	for _, p := range inv.QoSPolicies {
		if p.Name != "" {
			pol[p.Name] = p
		}
		if p.ID != "" {
			pol[p.ID] = p
		}
	}
	add("sanset_vast_qos_policies", float64(len(inv.QoSPolicies)))
	for _, v := range inv.Views {
		p, ok := pol[v.QoSPolicy]
		if v.QoSPolicy == "" || !ok {
			continue
		}
		view := firstNonEmpty(v.Path, v.Name)
		l := []metrics.Label{metrics.L("view", view), metrics.L("policy", p.Label())}
		add("sanset_vast_view_qos_info", 1, append(l, metrics.L("mode", p.Mode))...)
		for _, x := range []struct {
			name, dir string
			v         float64
		}{
			{"sanset_vast_view_qos_max_iops", "read", p.ReadIOPS}, {"sanset_vast_view_qos_max_iops", "write", p.WriteIOPS}, {"sanset_vast_view_qos_max_iops", "total", p.TotalIOPS},
			{"sanset_vast_view_qos_max_mbs", "read", p.ReadMBs}, {"sanset_vast_view_qos_max_mbs", "write", p.WriteMBs}, {"sanset_vast_view_qos_max_mbs", "total", p.TotalMBs},
		} {
			if x.v > 0 {
				add(x.name, x.v, append(l, metrics.L("dir", x.dir))...)
			}
		}
	}
}
