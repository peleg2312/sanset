package topology

import (
	"context"
	"database/sql"
	"sort"
	"strings"
)

// addFIUplinks fills, for each FC lane through a UCS FI, the FI's SAN
// port-channel and uplink ports the vHBA leaves through, and the member
// ports of the MDS port-channel it lands on. The uplinks are the FI's whose
// own pWWN logged in on the same MDS switch and port as the vHBA (the FI
// is in NPV mode: the vHBA's FDISC comes in on its uplink); else, when every
// uplink of the FI is in one port-channel, that one.
func (s *Snapshot) addFIUplinks(ctx context.Context, rows []PathRow) error {
	type fiKey struct{ dom, fi string }
	type up = fiUplinkRow
	uniqUp := func(l []up) []up { // the list is ordered by port: the first login of each stays
		var o []up
		for _, u := range l {
			if len(o) == 0 || o[len(o)-1].port != u.port {
				o = append(o, u)
			}
		}
		return o
	}
	need := map[fiKey]bool{}
	mdsPC := map[[2]string]bool{}
	for _, r := range rows {
		if r.UCSDomain != "" {
			need[fiKey{r.UCSDomain, r.FISide}] = true
		}
		if r.Switch != "" && strings.HasPrefix(portNameKey(r.SwitchPort), "port-channel") {
			mdsPC[[2]string{r.Switch, r.SwitchPort}] = true
		}
	}
	ups := map[fiKey][]up{}
	for k := range need {
		err := s.each(ctx, `SELECT u.port, u.pc, COALESCE(l.switch,''), COALESCE(l.port,''), COALESCE(u.state,'') FROM ucs_uplinks u
LEFT JOIN fabric_logins l ON l.wwpn = u.wwpn WHERE u.domain = ? AND u.fi = ? ORDER BY u.port, l.switch, l.port`, func(rs *sql.Rows) error {
			var u up
			if err := rs.Scan(&u.port, &u.pc, &u.sw, &u.swPort, &u.state); err != nil {
				return err
			}
			ups[k] = append(ups[k], u)
			return nil
		}, k.dom, k.fi)
		if err != nil {
			return err
		}
	}
	// The FI's own pinning (dcxVc), when the source reported it.
	pins := map[string]string{}
	if s.hasTable(ctx, "ucs_pins") {
		for k := range need {
			err := s.each(ctx, "SELECT wwpn, pinned FROM ucs_pins WHERE domain = ? AND fi = ?", func(rs *sql.Rows) error {
				var w, p string
				if err := rs.Scan(&w, &p); err != nil {
					return err
				}
				pins[w] = p
				return nil
			}, k.dom, k.fi)
			if err != nil {
				return err
			}
		}
	}
	members := map[[2]string][]string{}
	if len(mdsPC) > 0 && s.hasTable(ctx, "port_channel_members") {
		for k := range mdsPC {
			err := s.each(ctx, "SELECT member FROM port_channel_members WHERE switch = ? AND channel = ?", func(rs *sql.Rows) error {
				var m string
				if err := rs.Scan(&m); err != nil {
					return err
				}
				members[k] = append(members[k], m)
				return nil
			}, k[0], k[1])
			if err != nil {
				return err
			}
			sort.Slice(members[k], func(i, j int) bool { return portLess(members[k][i], members[k][j]) })
		}
	}
	for i := range rows {
		r := &rows[i]
		r.SwitchPCMembers = members[[2]string{r.Switch, r.SwitchPort}]
		list := ups[fiKey{r.UCSDomain, r.FISide}]
		if len(list) == 0 {
			continue
		}
		var hit []up
		by := "ucs"
		if p := pins[r.WWPN]; p != "" {
			pc := strings.TrimPrefix(p, "pc-")
			for _, u := range list {
				if (pc != p && u.pc == pc) || u.port == p {
					hit = append(hit, u)
				}
			}
			if len(hit) == 0 && pc != p {
				r.FIPortChannel, r.FIPinnedBy = pc, by // a channel whose members are not listed
				continue
			}
		}
		if len(hit) == 0 {
			by = "logins"
			for _, u := range list {
				if u.sw != "" && u.sw == r.Switch && u.swPort == r.SwitchPort {
					hit = append(hit, u)
				}
			}
		}
		if len(hit) == 0 && strings.HasPrefix(portNameKey(r.SwitchPort), "port-channel") {
			// An F-port-channel (FI SAN port-channel to an MDS port-channel,
			// trunking or not): the FLOGI on the MDS carries the port-channel's
			// WWN, not its members', so no uplink pWWN matched. The FI's
			// port-channels whose members logged in nowhere are the
			// candidates; several: the one with as many members as the MDS
			// port-channel the vHBA landed on.
			by = "portchannel"
			hit = fPortChannel(list, len(r.SwitchPCMembers))
		}
		if len(hit) == 0 {
			by = "only"
			pcs := map[string]bool{}
			for _, u := range list {
				pcs[u.pc] = true
			}
			if len(pcs) != 1 || list[0].pc == "" {
				continue // several port-channels or single uplinks: not known which
			}
			hit = uniqUp(list) // one uplink whose pWWN logged in on two switch ports is listed once
		}
		r.FIPinnedBy = by
		if by == "logins" { // the members of that port-channel that are down did not log in: add them
			pcs := map[string]bool{}
			for _, u := range hit {
				if u.pc != "" {
					pcs[u.pc] = true
				}
			}
			have := map[string]bool{}
			for _, u := range hit {
				have[u.port] = true
			}
			for _, u := range list {
				if pcs[u.pc] && !have[u.port] {
					have[u.port] = true
					hit = append(hit, u)
				}
			}
			sort.Slice(hit, func(i, j int) bool { return portLess(hit[i].port, hit[j].port) })
		}
		for _, u := range hit {
			if !isUp(u.state) {
				r.FIUplinksDown = append(r.FIUplinksDown, u.port)
			}
			r.FIUplinks = append(r.FIUplinks, u.port)
			if u.sw != "" && u.swPort != "" {
				r.FIUplinkMDS = append(r.FIUplinkMDS, u.sw+" "+u.swPort)
			}
			if u.pc != "" {
				r.FIPortChannel = u.pc
			}
		}
	}
	return nil
}

// fiUplinkRow is one FI uplink with the switch port its own pWWN logged in on.
type fiUplinkRow struct{ port, pc, sw, swPort, state string }

// fPortChannel picks the FI port-channel behind an MDS F-port-channel login:
// the FI's port-channels none of whose members logged in on a switch
// (members of an F-port-channel never log in alone); when several, the one
// whose member count is mdsMembers (0: not known). nil when not one.
func fPortChannel(list []fiUplinkRow, mdsMembers int) []fiUplinkRow {
	type agg struct {
		n      int
		logged bool
	}
	pcs := map[string]*agg{}
	for _, u := range list {
		if u.pc == "" {
			continue
		}
		a := pcs[u.pc]
		if a == nil {
			a = &agg{}
			pcs[u.pc] = a
		}
		a.n++
		a.logged = a.logged || u.sw != ""
	}
	var cand []string
	for pc, a := range pcs {
		if !a.logged {
			cand = append(cand, pc)
		}
	}
	if len(cand) > 1 && mdsMembers > 0 {
		var same []string
		for _, pc := range cand {
			if pcs[pc].n == mdsMembers {
				same = append(same, pc)
			}
		}
		cand = same
	}
	if len(cand) != 1 {
		return nil
	}
	var out []fiUplinkRow
	for _, u := range list {
		if u.pc == cand[0] {
			out = append(out, u)
		}
	}
	return out
}
