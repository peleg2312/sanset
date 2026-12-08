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
	type up struct{ port, pc, sw, swPort string }
	need := map[fiKey]bool{}
	mdsPC := map[[2]string]bool{}
	for _, r := range rows {
		if r.UCSDomain != "" {
			need[fiKey{r.UCSDomain, r.FISide}] = true
		}
		if r.Switch != "" && strings.HasPrefix(strings.ToLower(r.SwitchPort), "port-channel") {
			mdsPC[[2]string{r.Switch, r.SwitchPort}] = true
		}
	}
	ups := map[fiKey][]up{}
	for k := range need {
		err := s.each(ctx, `SELECT u.port, u.pc, COALESCE(l.switch,''), COALESCE(l.port,'') FROM ucs_uplinks u
LEFT JOIN fabric_logins l ON l.wwpn = u.wwpn WHERE u.domain = ? AND u.fi = ? ORDER BY u.port`, func(rs *sql.Rows) error {
			var u up
			if err := rs.Scan(&u.port, &u.pc, &u.sw, &u.swPort); err != nil {
				return err
			}
			ups[k] = append(ups[k], u)
			return nil
		}, k.dom, k.fi)
		if err != nil {
			return err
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
		for _, u := range list {
			if u.sw != "" && u.sw == r.Switch && u.swPort == r.SwitchPort {
				hit = append(hit, u)
			}
		}
		if len(hit) == 0 {
			pcs := map[string]bool{}
			for _, u := range list {
				pcs[u.pc] = true
			}
			if len(pcs) != 1 || list[0].pc == "" {
				continue // several port-channels or single uplinks: not known which
			}
			hit = list
		}
		for _, u := range hit {
			r.FIUplinks = append(r.FIUplinks, u.port)
			if u.pc != "" {
				r.FIPortChannel = u.pc
			}
		}
	}
	return nil
}
