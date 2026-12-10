package aria

import "strings"

// vCenter by VM name. Site 2026-12-10: "vc unmapped: 103 of 19,799 VMs have
// no vCenter". A VM whose VMEntityVCID matches no vCenter adapter (empty,
// an adapter of another Aria, a vCenter re-registered with a new instance
// UUID) carried vc="", and its VM page found no numbers when the name is
// used in two vCenters. Fallbacks, after the adapter mapping (MapVCenters):
//  1. A VCID none of the adapters maps: when at least 3 of its VMs are named
//     in kuparashit in only one vCenter and 90% of those agree, the whole
//     VCID is that vCenter (its VMs with shared names follow).
//  2. A single VM still unknown: its name in kuparashit in exactly one
//     vCenter.
// Names are matched case-insensitively; a name in several vCenters is never
// guessed.

// fallbackVCs rebuilds vcVote and vmVC from col.res and VMVCs.
func (col *Collector) fallbackVCs() {
	col.vcVote, col.vmVC = nil, nil
	col.byNameVMs = 0
	if col.VMVCs == nil {
		return
	}
	one := func(name string) string {
		if v := col.VMVCs(name); len(v) == 1 {
			return v[0]
		}
		return ""
	}
	votes := map[string]map[string]int{} // vcid -> vc -> VMs
	for _, x := range col.res {
		id := strings.ToLower(x.VCID)
		if id == "" || col.vcOf[id] != "" {
			continue
		}
		if vc := one(x.Name); vc != "" {
			if votes[id] == nil {
				votes[id] = map[string]int{}
			}
			votes[id][vc]++
		}
	}
	for id, by := range votes {
		total, best, bestVC := 0, 0, ""
		for vc, n := range by {
			total += n
			if n > best || (n == best && vc < bestVC) {
				best, bestVC = n, vc
			}
		}
		if best >= 3 && best*10 >= total*9 {
			if col.vcVote == nil {
				col.vcVote = map[string]string{}
			}
			col.vcVote[id] = bestVC
		}
	}
	for _, x := range col.res {
		if col.VC(x) != "" {
			continue
		}
		if vc := one(x.Name); vc != "" {
			if col.vmVC == nil {
				col.vmVC = map[string]string{}
			}
			col.vmVC[x.ID] = vc
			col.byNameVMs++
		}
	}
}
