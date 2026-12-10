package topology

import (
	"slices"

	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// withoutExcluded drops, from the vCenter exports, every device of a NetApp
// cluster or SVM left out on Settings > NetApp (ontap.Inventory.Excluded):
// the hosts' LUNs (with their multipath rows), the VMs' RDMs, and the
// datastores on them (and the VMs' references to those datastores). So no
// list, count, search, path, diagnosis or capacity answer shows them; the
// VMs and hosts themselves stay. Exports are copied, never changed: the
// collector keeps them between builds.
func withoutExcluded(exports []*kuparashit.Export, in Inputs) []*kuparashit.Export {
	if in.ONTAP == nil || len(in.ONTAP.Excluded) == 0 {
		return exports
	}
	ex := make(map[string]bool, len(in.ONTAP.Excluded))
	for _, e := range in.ONTAP.Excluded {
		ex[e.NAA] = true
	}
	out := make([]*kuparashit.Export, len(exports))
	for i, e := range exports {
		out[i] = exportWithout(e, ex)
	}
	return out
}

func exportWithout(e *kuparashit.Export, ex map[string]bool) *kuparashit.Export {
	touched := false
	for _, h := range e.ESX {
		if slices.ContainsFunc(h.LUNs, func(n string) bool { return ex[n] }) {
			touched = true
			break
		}
	}
	goneDS := map[string]bool{}
	for name, d := range e.DS {
		if d.NAA == "" || !ex[d.NAA] {
			continue
		}
		// A datastore on several devices goes only when all are left out.
		all := true
		for _, x := range d.Extents {
			all = all && ex[x]
		}
		if all {
			goneDS[name] = true
		}
	}
	if !touched && len(goneDS) == 0 {
		for _, v := range e.VMs {
			if slices.ContainsFunc(v.NAAs, func(n string) bool { return ex[n] }) {
				touched = true
				break
			}
		}
		if !touched {
			return e
		}
	}
	c := *e
	c.ESX = make(map[string]kuparashit.Host, len(e.ESX))
	for k, h := range e.ESX {
		if slices.ContainsFunc(h.LUNs, func(n string) bool { return ex[n] }) {
			luns := make([]string, 0, len(h.LUNs))
			var mp []kuparashit.PathInfo
			for j, n := range h.LUNs {
				if ex[n] {
					continue
				}
				luns = append(luns, n)
				if j < len(h.MP) {
					mp = append(mp, h.MP[j])
				}
			}
			h.LUNs = luns
			if h.MP != nil {
				h.MP = mp
			}
		}
		c.ESX[k] = h
	}
	c.DS = make(map[string]kuparashit.Datastore, len(e.DS))
	for k, d := range e.DS {
		if !goneDS[k] {
			c.DS[k] = d
		}
	}
	c.VMs = make(map[string]kuparashit.VM, len(e.VMs))
	for k, v := range e.VMs {
		if slices.ContainsFunc(v.NAAs, func(n string) bool { return ex[n] }) {
			v.NAAs = slices.DeleteFunc(slices.Clone(v.NAAs), func(n string) bool { return ex[n] })
		}
		if goneDS[v.Datastore] {
			v.Datastore = ""
		}
		if slices.ContainsFunc(v.Datastores, func(n string) bool { return goneDS[n] }) {
			v.Datastores = slices.DeleteFunc(slices.Clone(v.Datastores), func(n string) bool { return goneDS[n] })
		}
		c.VMs[k] = v
	}
	return &c
}
