package sim

import (
	"strings"
	"testing"
)

// One host is planted as a peer outlier: all its VMs slow in Aria, its
// cluster's storage group cool, the other hosts of the cluster fine.
func TestPeerOutlierHost(t *testing.T) {
	for _, bad := range []bool{false, true} {
		e := New(Small, 1)
		if bad {
			e.MakeBadDay()
		}
		po := e.PeerOutlierHost()
		if po == "" {
			t.Fatal("no peer-outlier host")
		}
		hot := e.hotVMs()
		cluster := ""
		for _, h := range e.Hosts {
			if h.Name == po {
				cluster = h.Cluster
			}
		}
		onIt, others := 0, 0
		clusterOf := map[string]string{}
		for _, h := range e.Hosts {
			clusterOf[h.Name] = h.Cluster
		}
		for _, v := range e.VMs {
			switch {
			case v.Host == po:
				if _, clash := e.Clash[v.VC+"/"+v.Name]; clash {
					continue // a name clash keeps its own side
				}
				onIt++
				if !hot[AriaID(v)] {
					t.Errorf("%s on %s not slow", v.Name, po)
				}
			case clusterOf[v.Host] == cluster && hot[AriaID(v)] && e.Clash[v.VC+"/"+v.Name] == false && len(v.RDMs) == 0 &&
				!strings.HasPrefix(v.Name, "vast-app-"): // a slow VAST volume is its own planted cause
				others++
			}
		}
		if onIt < 2 || others > 0 {
			t.Errorf("bad day %v: %d VMs on %s, %d slow VMs elsewhere in %s", bad, onIt, po, others, cluster)
		}
	}
}
