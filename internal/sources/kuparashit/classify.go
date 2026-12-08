package kuparashit

import "sort"

// LUN kinds, following the kuparashit server's own logic.
const (
	KindDatastore = "datastore" // NAA backs a datastore
	KindRDM       = "rdm"       // NAA is in some VM's naas
	KindUnused    = "unused"    // only seen by hosts: orphan, reclaim candidate
	KindConflict  = "conflict"  // both a datastore and an RDM
)

// Ref names an object in one vCenter.
type Ref struct{ VC, Name string }

// LUN is everything the exports say about one NAA, across vCenters.
type LUN struct {
	NAA        string
	Kind       string
	Datastores []Ref
	RDMVMs     []Ref
	Hosts      []Ref
	RDMNoHosts bool // a VM maps it as RDM but no host sees it: stale RDM
}

// Classify joins all exports on NAA (NAAs are global and cross vCenters).
func Classify(exports []*Export) map[string]*LUN {
	luns := map[string]*LUN{}
	get := func(naa string) *LUN {
		l := luns[naa]
		if l == nil {
			l = &LUN{NAA: naa}
			luns[naa] = l
		}
		return l
	}
	for _, e := range exports {
		for name, h := range e.ESX {
			for _, n := range h.LUNs {
				get(n).Hosts = append(get(n).Hosts, Ref{e.VC, name})
			}
		}
		for name, d := range e.DS {
			for _, n := range d.Devices() { // every extent backs it
				get(n).Datastores = append(get(n).Datastores, Ref{e.VC, name})
			}
		}
		for name, v := range e.VMs {
			for _, n := range v.NAAs {
				get(n).RDMVMs = append(get(n).RDMVMs, Ref{e.VC, name})
			}
		}
	}
	for _, l := range luns {
		ds, rdm := len(l.Datastores) > 0, len(l.RDMVMs) > 0
		switch {
		case ds && rdm:
			l.Kind = KindConflict
		case ds:
			l.Kind = KindDatastore
		case rdm:
			l.Kind = KindRDM
		default:
			l.Kind = KindUnused
		}
		l.RDMNoHosts = rdm && len(l.Hosts) == 0
		for _, rs := range [][]Ref{l.Datastores, l.RDMVMs, l.Hosts} {
			sort.Slice(rs, func(i, j int) bool {
				if rs[i].VC != rs[j].VC {
					return rs[i].VC < rs[j].VC
				}
				return rs[i].Name < rs[j].Name
			})
		}
	}
	return luns
}
