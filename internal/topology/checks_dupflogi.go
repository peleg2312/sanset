package topology

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Duplicate FLOGI: one WWPN logged in on two ports of the same fabric and
// VSAN at the same sync. A WWPN must be unique in a fabric; seen twice it is
// a cloned vHBA WWPN pool (two service profiles drawing the same WWPNs), a
// vHBA moved to another blade or FI while the old one still logs in, or a
// hand-set WWPN copied from another host. The fabric's name server holds one
// of them: the other path is down or flaps.
//
// Not a duplicate (NPIV, the site's FI uplinks are F port-channels in NPV
// mode): the same WWPN on a port-channel and on one of its member ports, or
// on two members of one channel (some NX-OS versions list the member in the
// FLOGI database). Logins are folded by the stored port-channel membership
// (port_channel_members), never by metric labels.
//
// Only switches whose FLOGI database was read this sync are compared: a
// stale switch (not read for MDSMaxAge) or one whose read failed keeps its
// last FLOGI list, which names where an HBA logged in before it moved. Two
// switches read more than dupFLOGIMaxSkew apart are not compared either: an
// HBA that moved between the two reads would show on both.
//
// The same WWPN on two fabrics is its own, lower-severity check
// (wwpn_two_fabrics: a WWPN pool shared across fabrics).

const dupFLOGIMaxSkew = 15 * time.Minute

var checkDupFLOGI = Check{ID: "wwpn_dup_flogi", Area: "zoning", Severity: "crit", needs: "fabric",
	Title: "Same WWPN logged in on two ports",
	Why: "Two ports of one fabric and VSAN have a login from the same WWPN at the same time. A WWPN must be unique in a fabric: " +
		"this is a cloned vHBA WWPN pool, a vHBA moved while the old one still logs in, or a copied WWPN. " +
		"The name server keeps one of the two, so the other host's path is down or flaps, and zoning reaches whichever logged in last. " +
		"A login on a port-channel and on its member port is one login (NPIV through the FI uplinks) and is not reported.",
	Fix: "Find the two hosts or service profiles behind the ports (UCS Central: the vHBA's WWPN pool) and give one of them a new WWPN; " +
		"remove a stale vHBA left on the old blade.",
	run: dupFLOGIRows,
}

type flogiAt struct {
	sw, port, vsan string
	att            string // switch + folded port (a channel member is its channel)
	collected      time.Time
}

func dupFLOGIRows(w *writer, at string) [][3]string {
	if w.err != nil {
		return nil
	}
	now, err := time.Parse(time.RFC3339, at)
	if err != nil {
		now = time.Now()
	}
	each := func(q string, f func(r []string)) {
		if w.err != nil {
			return
		}
		rs, err := w.tx.QueryContext(w.ctx, q)
		if err != nil {
			w.err = err
			return
		}
		defer rs.Close()
		cols, _ := rs.Columns()
		for rs.Next() {
			vals := make([]sql.NullString, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if w.err = rs.Scan(ptrs...); w.err != nil {
				return
			}
			row := make([]string, len(cols))
			for i, v := range vals {
				row[i] = v.String
			}
			f(row)
		}
		w.err = rs.Err()
	}
	type swT struct {
		dom       string
		collected time.Time
	}
	sws := map[string]swT{}
	each(`SELECT name, CASE site WHEN '' THEN '' ELSE site || '/' END || fabric, collected FROM switches
WHERE flogi_state IN ('', 'read')`, func(r []string) {
		t, err := time.Parse(time.RFC3339, r[2])
		if err != nil || !t.IsZero() && now.Sub(t) > MDSMaxAge { // zero: not given (as mdsStale)
			return // stale or not known: its FLOGI list is the last known one
		}
		sws[r[0]] = swT{r[1], t}
	})
	chOf := map[string]string{} // switch \x00 member key -> channel key
	var nPC int
	each(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='port_channel_members'`, func(r []string) { nPC = int(atoi64(r[0])) })
	if nPC > 0 {
		each(`SELECT switch, channel, member FROM port_channel_members`, func(r []string) {
			chOf[r[0]+"\x00"+portNameKey(r[2])] = portNameKey(r[1])
		})
	}
	hostOf := map[string]string{}
	each(`SELECT b.wwpn, c.name || '/' || h.name FROM hbas b JOIN hosts h ON h.id = b.host_id JOIN vcenters c ON c.id = h.vc_id`, func(r []string) { hostOf[r[0]] = r[1] })
	by := map[[2]string][]flogiAt{} // (fabric, wwpn) -> logins
	each(`SELECT wwpn, switch, port, COALESCE(vsan, 0) FROM fabric_logins ORDER BY wwpn, switch, port`, func(r []string) {
		s, ok := sws[r[1]]
		if !ok {
			return
		}
		pk := portNameKey(r[2])
		if ch := chOf[r[1]+"\x00"+pk]; ch != "" {
			pk = ch
		}
		k := [2]string{s.dom, r[0]}
		by[k] = append(by[k], flogiAt{sw: r[1], port: r[2], vsan: r[3], att: r[1] + "\x00" + pk, collected: s.collected})
	})
	if w.err != nil {
		return nil
	}
	keys := make([][2]string, 0, len(by))
	for k, ls := range by {
		if len(ls) > 1 {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i][0]+keys[i][1] < keys[j][0]+keys[j][1] })
	var out [][3]string
	for _, k := range keys {
		if dup := dupFLOGISet(by[k]); len(dup) > 1 {
			out = append(out, dupFLOGIRow(k[0], k[1], dup, hostOf[k[1]]))
		}
	}
	return out
}

// dupFLOGISet returns one login per attachment point when the WWPN is on at
// least two in one VSAN (a login whose VSAN is not known joins any VSAN),
// read within dupFLOGIMaxSkew of each other; else nil.
func dupFLOGISet(ls []flogiAt) []flogiAt {
	vsans := map[string]bool{}
	for _, l := range ls {
		if l.vsan != "0" && l.vsan != "" {
			vsans[l.vsan] = true
		}
	}
	if len(vsans) == 0 {
		vsans["0"] = true
	}
	vs := make([]string, 0, len(vsans))
	for v := range vsans {
		vs = append(vs, v)
	}
	sort.Strings(vs)
	for _, v := range vs {
		seen := map[string]bool{}
		var set []flogiAt
		var lo, hi time.Time
		for _, l := range ls {
			if l.vsan != v && l.vsan != "0" && l.vsan != "" {
				continue
			}
			if seen[l.att] {
				continue
			}
			seen[l.att] = true
			set = append(set, l)
			if lo.IsZero() || l.collected.Before(lo) {
				lo = l.collected
			}
			if l.collected.After(hi) {
				hi = l.collected
			}
		}
		if len(set) > 1 && hi.Sub(lo) <= dupFLOGIMaxSkew {
			return set
		}
	}
	return nil
}

func dupFLOGIRow(dom, wwpn string, set []flogiAt, host string) [3]string {
	var where []string
	refs := []string{"wwpn:" + wwpn}
	vsan := ""
	for _, l := range set {
		where = append(where, l.sw+" "+l.port)
		refs = append(refs, "switch:"+l.sw, "port:"+l.sw+"/"+l.port)
		if l.vsan != "0" && l.vsan != "" {
			vsan = l.vsan
		}
	}
	d := fmt.Sprintf("logged in on %s at the same time (fabric %s", strings.Join(where, " and "), dom)
	if vsan != "" {
		d += ", VSAN " + vsan
	}
	d += ")"
	if host != "" {
		d += "; vCenter lists it on " + host
		refs = append(refs, "host:"+host)
	}
	return [3]string{wwpn + " " + dom, d, strings.Join(refs, " ")}
}
