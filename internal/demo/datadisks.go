package demo

import "sort"

// dataDisks gives some plain VMs of one vCenter a data disk on a second
// datastore, listed in their export (roadmap #19). The other vCenters name
// one datastore per VM, so their VM counts per datastore are a floor.
// Returns the vCenter, or "" when none has plain VMs.
func dataDisks(e *Estate) string {
	for _, x := range e.Exports {
		homes := map[string][]string{} // host -> home datastores of its plain VMs
		var names []string
		for n, v := range x.VMs {
			if genVM.MatchString(n) && v.Hostname != "" && v.Datastore != "" {
				names = append(names, n)
			}
		}
		sort.Strings(names)
		for _, n := range names {
			v := x.VMs[n]
			if l := homes[v.Hostname]; len(l) == 0 || l[len(l)-1] != v.Datastore {
				homes[v.Hostname] = append(homes[v.Hostname], v.Datastore)
			}
		}
		done := 0
		for i, n := range names {
			v := x.VMs[n]
			if i%6 != 3 {
				continue
			}
			for _, d := range homes[v.Hostname] { // its host sees it: another VM there is homed on it
				if d != v.Datastore {
					v.Datastores = []string{v.Datastore, d}
					x.VMs[n] = v
					done++
					break
				}
			}
		}
		if done > 0 {
			return x.VC
		}
	}
	return ""
}
