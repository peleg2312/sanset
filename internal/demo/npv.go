package demo

import (
	"fmt"
	"strings"
)

// NPV-correct logins (docs/demo.md "NPV"): the UCS FIs run in NPV mode, so a
// server vHBA logs in (FDISC) on the FI's F port-channel on the MDS, next to
// the FI's own uplink logins, not on a physical MDS port of its own. The
// demo does this for one UCS domain at maof (e.npvDom); the others still
// give each vHBA a port of its own (the cases built on host ports need one).
// One vHBA behind that domain's FI-A port-channel is a slow drainer: the
// port-channel shows slow-drain TxWait at low load, and SAN Analytics shows
// that vHBA with a long exchange completion time, many I/Os held open and
// aborts while it moves little data; the heaviest talker is another host.

// NPVCase is the planted slow drainer.
type NPVCase struct {
	Domain, Switch, PortChannel string
	VC, Host, WWPN              string // the slow-drain vHBA
}

// npvPortChannel is the MDS F port-channel a domain's FIs land on (fi.go),
// or "" when the domain's vHBAs get a port of their own.
func (e *Estate) npvPortChannel(dom string) string {
	if dom == "" || dom != e.npvDom {
		return ""
	}
	k := 0
	fmt.Sscanf(dom, "ucs-dc%d", &k)
	return fmt.Sprintf("port-channel%d", 100+k)
}

// npvDrainCase plants the slow drainer behind the NPV domain's FI-A port-channel.
func (e *Estate) npvDrainCase() {
	if e.npvDom == "" {
		return
	}
	var fi *FIInfo
	for i := range e.FIs {
		if e.FIs[i].Domain == e.npvDom && e.FIs[i].Side == "A" {
			fi = &e.FIs[i]
		}
	}
	if fi == nil {
		return
	}
	host := map[string]string{} // wwpn -> vc/host
	for _, x := range e.Exports {
		for name, h := range x.ESX {
			for _, w := range h.PWWNs {
				host[w] = x.VC + "/" + name
			}
		}
	}
	fcidOf := map[string]string{}
	for _, l := range e.fab[fi.Switch].Logins {
		if l.Port == fi.MDSPC {
			fcidOf[l.FCID] = l.WWPN
		}
	}
	// The slow vHBA: the third host behind the port-channel with flows
	// (not the first, other demo cases look there first).
	var pick string
	seen := map[string]bool{}
	for _, f := range e.Flows {
		if f.Switch != fi.Switch || f.Port != fi.MDSPC || seen[f.Init] {
			continue
		}
		seen[f.Init] = true
		if h := host[fcidOf[f.Init]]; h != "" && len(seen) == 3 {
			pick = f.Init
			break
		}
	}
	if pick == "" {
		return
	}
	heavy := ""
	for i := range e.Flows {
		f := &e.Flows[i]
		if f.Switch != fi.Switch || f.Port != fi.MDSPC {
			continue
		}
		switch {
		case f.Init == pick:
			f.Drain, f.IOPS = true, 60
		case heavy == "" || f.Init == heavy:
			heavy, f.IOPS = f.Init, 4000 // the heaviest talker, normal ECT: not the culprit
		}
	}
	vc, h, _ := strings.Cut(host[fcidOf[pick]], "/")
	e.NPVCase = NPVCase{Domain: e.npvDom, Switch: fi.Switch, PortChannel: fi.MDSPC, VC: vc, Host: h, WWPN: fcidOf[pick]}
	// The F port-channel waits on credits at low load: slow drain, not a full link.
	p := &e.Ports[fi.mdsPC]
	p.Util, p.TxWait = 0.28, 0.14
}
