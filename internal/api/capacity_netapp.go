package api

// ONTAP and VAST capacity in vendor terms (docs/capacity.md): subscribed
// (provisioned) space and overcommit per aggregate and VAST cluster, data
// reduction, space-guaranteed (thick) volumes, and VAST quotas near their hard
// limit. Every number comes from series already stored (netapp_volfill.go's
// 15-minute read): no new call to an array. A number not read stays nil.

import (
	"context"
	"math"
	"sort"
	"strings"
)

// PoolThin is the provisioning of one pool beyond used and size. Nil fields
// were not read.
type PoolThin struct {
	Subscribed *float64 `json:",omitempty"` // bytes given out (ONTAP: every volume's size; VAST: block volumes)
	Overcommit *float64 `json:",omitempty"` // Subscribed / size, %
	Reduction  *float64 `json:",omitempty"` // data reduction ratio (x:1)
	Guaranteed *float64 `json:",omitempty"` // ONTAP: space-guaranteed (thick) volumes' size
	Thick      int      `json:",omitempty"` // ONTAP: how many volumes are thick
	Volumes    int      `json:",omitempty"`
	From       string   `json:",omitempty"` // what Subscribed sums
}

// naPoolExtras fills Subscribed and Thin of the ONTAP and VAST pools.
func (s *Server) naPoolExtras(_ context.Context, resp *capacityResp) {
	if s.Snaps == nil || resp == nil {
		return
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return
	}
	defer ref.Release()
	applyPoolThin(resp.Pools, s.naVolFillFor(ref.Snap))
}

// applyPoolThin sets the pools' provisioning from the volume read. Pure, for tests.
func applyPoolThin(pools []Pool, f *naVolFill) {
	if f == nil {
		return
	}
	for i := range pools {
		p := &pools[i]
		switch p.Platform {
		case "ontap":
			k := p.Array + "\x00" + p.Name
			th := &PoolThin{From: "every volume's size on the aggregate (volume_size)"}
			if a := f.Aggrs[k]; a != nil {
				th.Subscribed, th.Volumes = fp(a.Subscribed), a.Volumes
				if a.GuarRead {
					th.Guaranteed, th.Thick = fp(a.Guaranteed), a.Thick
				}
				p.Subscribed = a.Subscribed
			}
			if r, ok := f.Reduction[k]; ok {
				th.Reduction = fp(r)
			}
			if th.Subscribed != nil && p.Total > 0 {
				th.Overcommit = fp(*th.Subscribed / p.Total * 100)
			}
			if th.Subscribed != nil || th.Reduction != nil {
				p.Thin = th
			}
		case "vast":
			th := &PoolThin{From: "block volumes' size (sanset_vast_volume_size_bytes)"}
			if v, ok := f.VastSub[p.Array]; ok && v > 0 {
				th.Subscribed = fp(v)
				p.Subscribed = v
				if p.Total > 0 {
					th.Overcommit = fp(v / p.Total * 100)
				}
			}
			if r, ok := f.VastDRR[p.Array]; ok && r > 0 {
				th.Reduction = fp(r)
			}
			if th.Subscribed != nil || th.Reduction != nil {
				p.Thin = th
			}
		}
	}
}

// naReduction: logical / physical per aggregate, where both are read.
func naReduction(logical, physical map[string]float64) map[string]float64 {
	out := map[string]float64{}
	for k, l := range logical {
		if p, ok := physical[k]; ok && p > 0 && l > 0 {
			out[k] = math.Round(l/p*100) / 100
		}
	}
	return out
}

// vastQuota is one VAST quota with its hard limit.
type vastQuota struct {
	Cluster, Path, Tenant string
	Used, Hard            float64
}

func vastQuotaKey(l map[string]string) string {
	return l["cluster"] + "\x00" + l["path"] + "\x00" + l["tenant"]
}

// vastQuotaNear: a quota at or over this share of its hard limit is listed.
const vastQuotaNear = 0.85

// vastQuotas: the quotas at or over vastQuotaNear of their hard limit, fullest first.
func vastQuotas(used, hard map[string]float64) []vastQuota {
	var out []vastQuota
	for k, h := range hard {
		u, ok := used[k]
		if !ok || h <= 0 || u/h < vastQuotaNear {
			continue
		}
		p := strings.SplitN(k, "\x00", 3)
		out = append(out, vastQuota{Cluster: p[0], Path: p[1], Tenant: p[2], Used: u, Hard: h})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].Used/out[i].Hard, out[j].Used/out[j].Hard
		if a != b {
			return a > b
		}
		return out[i].Cluster+out[i].Path < out[j].Cluster+out[j].Path
	})
	return out
}

// vastQuotaCapRows are the Capacity search's "quota" rows.
func (s *Server) vastQuotaCapRows() []CapRow {
	if s.Snaps == nil {
		return nil
	}
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return nil
	}
	defer ref.Release()
	return quotaCapRows(s.naVolFillFor(ref.Snap))
}

func quotaCapRows(f *naVolFill) []CapRow {
	if f == nil {
		return nil
	}
	out := make([]CapRow, 0, len(f.Quotas))
	for _, q := range f.Quotas {
		tone := "warn"
		if q.Used >= 0.95*q.Hard {
			tone = "crit"
		}
		note := "hard limit " + objBytes(q.Hard)
		if q.Tenant != "" {
			note += ", tenant " + q.Tenant
		}
		out = append(out, CapRow{Kind: "quota", Platform: "vast", Name: q.Path, Array: q.Cluster, Parent: q.Tenant, Size: int64(q.Hard),
			Used: fp(q.Used), Free: fp(math.Max(q.Hard-q.Used, 0)), Pct: fp(q.Used / q.Hard), UsedBy: "quota", Note: note, Tone: tone})
	}
	return out
}
