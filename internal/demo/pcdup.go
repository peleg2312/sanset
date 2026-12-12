package demo

import (
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// Port-channel membership history and a duplicate FLOGI for the demo
// (docs/checks.md "Same WWPN logged in on two ports", docs/changes.md
// "Port-channel members").
//
// On the FI F port-channels (fi.go): a member left the first FI's MDS
// port-channel three hours ago, a member joined the third one a day ago,
// and a member of the second one was down between nine and eight hours ago.
// One host HBA WWPN of fabric A also logs in
// on another domain's port-channel of the same fabric (a WWPN pool cloned
// across two UCS domains): the duplicate FLOGI check finds it.

const pcLeftMember = "fc9/48" // a member that is gone now

func init() {
	history = append(history,
		pastChange{3 * time.Hour, func(e *Estate) { // before: still a member
			if ch := e.fiChannel(0); ch != nil {
				ch.Members = append(ch.Members, mds.PCMember{Port: pcLeftMember, State: "up"})
			}
		}},
		pastChange{24 * time.Hour, func(e *Estate) { // before: not yet a member
			if ch := e.fiChannel(2); ch != nil && len(ch.Members) > 1 {
				ch.Members = ch.Members[:len(ch.Members)-1]
			}
		}},
	)
	blips = append(blips, blip{Ago: 8 * time.Hour, Until: 9 * time.Hour, Undo: func(e *Estate) {
		if ch := e.fiChannel(1); ch != nil && len(ch.Members) > 0 {
			ch.Members[0].State = "down"
		}
	}})
}

// fiChannel is the MDS port-channel the i-th FI's uplinks land on.
func (e *Estate) fiChannel(i int) *mds.PortChannel {
	if i >= len(e.FIs) {
		return nil
	}
	fi := e.FIs[i]
	for _, inv := range e.Inputs.Fabric {
		if inv.Switch != fi.Switch {
			continue
		}
		for k := range inv.PortChannels {
			if inv.PortChannels[k].Name == fi.MDSPC {
				return &inv.PortChannels[k]
			}
		}
	}
	return nil
}

// DupFLOGI is the planted duplicate login: WWPN and the two switch ports.
var DupFLOGI [3]string

// dupFLOGICase logs one vHBA WWPN in a second time, on another FI
// domain's port-channel of the same fabric (the same switch when two
// domains share one).
func (e *Estate) dupFLOGICase() {
	inv := map[string]*mds.Inventory{}
	for _, f := range e.Inputs.Fabric {
		inv[f.Switch] = f
	}
	hba := map[string]bool{} // host HBAs (UCS vHBAs log in on their own ports here)
	for _, x := range e.Exports {
		for _, h := range x.ESX {
			for _, w := range h.PWWNs {
				hba[strings.ToLower(w)] = true
			}
		}
	}
	// Two domains on one switch first: the site has no ISLs (NPV), so a
	// login on a second switch would read as a zone across switches too.
	for pass := 0; pass < 2; pass++ {
		if e.dupFLOGIOn(inv, hba, pass == 0) {
			return
		}
	}
}

// dupFLOGIOn plants the duplicate on the first pair of FIs that fits (on
// one switch when same).
func (e *Estate) dupFLOGIOn(inv map[string]*mds.Inventory, hba map[string]bool, same bool) bool {
	for i, a := range e.FIs {
		for _, b := range e.FIs[i+1:] {
			ia, ib := inv[a.Switch], inv[b.Switch]
			if a.Side != b.Side || a.Domain == b.Domain || ia == nil || ib == nil || ia.Fabric != ib.Fabric || same && a.Switch != b.Switch {
				continue
			}
			for _, l := range ia.Logins {
				// NPV: a vHBA's FDISC comes in on its FI's F port-channel
				// (fi.go); a host HBA on a switch port of its own counts too.
				if !hba[strings.ToLower(l.WWPN)] || (l.Port != a.MDSPC && strings.Contains(l.Port, "channel")) {
					continue
				}
				ib.Logins = append(ib.Logins, mds.Login{Port: b.MDSPC, VSAN: l.VSAN, WWPN: l.WWPN})
				DupFLOGI = [3]string{l.WWPN, ia.Switch + " " + l.Port, ib.Switch + " " + b.MDSPC}
				return true
			}
		}
	}
	return false
}
