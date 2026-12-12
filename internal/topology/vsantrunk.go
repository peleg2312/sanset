package topology

import (
	"database/sql"
	"sort"
	"strconv"
	"strings"

	"github.com/peleg2312/sanset/internal/sources/mds"
)

// vsanTrunks compares each vHBA's VSAN (UCS, ucs_vhba_vsans) with the VSANs
// the MDS ports its fabric interconnect lands on carry (trunk VSANs up from
// "show interface", or an F port's VSAN; mds.Port.Carries), and stores the
// verdict in vhba_vsan_trunk. No new call: both sides come from answers
// already read. Only a vHBA that is not logged in is judged (a logged-in
// one is carried by definition), and only "not_carried" when every landing
// port is known and none carries the VSAN; anything missing is "unknown"
// with the reason in ports, never a finding.
func vsanTrunks(w *writer) {
	if w.err != nil {
		return
	}
	type fiKey struct{ dom, fi string }
	type vh struct {
		wwpn string
		vsan int
		k    fiKey
	}
	var list []vh
	w.err = w.eachTx(`SELECT v.wwpn, v.vsan, v.domain, v.fi FROM ucs_vhba_vsans v
WHERE NOT EXISTS (SELECT 1 FROM fabric_logins l WHERE l.wwpn = v.wwpn) ORDER BY v.wwpn`, func(rs *sql.Rows) error {
		var x vh
		if err := rs.Scan(&x.wwpn, &x.vsan, &x.k.dom, &x.k.fi); err != nil {
			return err
		}
		list = append(list, x)
		return nil
	})
	if w.err != nil || len(list) == 0 {
		return
	}
	// Each FI's landing ports: where its uplinks' and its vHBAs' logins come in,
	// a port-channel member counted as its channel.
	land := map[fiKey][][2]string{}
	for _, x := range list {
		if _, ok := land[x.k]; ok {
			continue
		}
		seen := map[[2]string]bool{}
		var ports [][2]string
		w.err = w.eachTx(`SELECT DISTINCT l.switch, COALESCE((SELECT m.channel FROM port_channel_members m WHERE m.switch = l.switch AND m.member = l.port LIMIT 1), l.port)
FROM fabric_logins l WHERE l.wwpn IN (SELECT wwpn FROM ucs_uplinks WHERE domain = ?1 AND fi = ?2 AND wwpn IS NOT NULL
  UNION SELECT wwpn FROM ucs_vhbas WHERE domain = ?1 AND fi = ?2)`, func(rs *sql.Rows) error {
			var p [2]string
			if err := rs.Scan(&p[0], &p[1]); err != nil {
				return err
			}
			if !seen[p] {
				seen[p] = true
				ports = append(ports, p)
			}
			return nil
		}, x.k.dom, x.k.fi)
		if w.err != nil {
			return
		}
		sort.Slice(ports, func(i, j int) bool { return ports[i][0]+" "+ports[i][1] < ports[j][0]+" "+ports[j][1] })
		land[x.k] = ports
	}
	portOf := map[[2]string]*mds.Port{}
	port := func(k [2]string) *mds.Port {
		if p, ok := portOf[k]; ok {
			return p
		}
		var p mds.Port
		var vsan sql.NullInt64
		var up sql.NullString
		err := w.tx.QueryRowContext(w.ctx, `SELECT COALESCE(s.state,''), COALESCE(s.mode,''), s.vsan, t.up FROM switch_ports s
LEFT JOIN mds_trunk_vsans t ON t.switch = s.switch AND t.port = s.port WHERE s.switch = ? AND s.port = ?`, k[0], k[1]).Scan(&p.State, &p.Mode, &vsan, &up)
		if err != nil {
			portOf[k] = nil
			return nil
		}
		p.Name, p.VSAN = k[1], int(vsan.Int64)
		if up.Valid {
			p.TrunkKnown, p.TrunkUp = true, parseIntList(up.String)
		}
		portOf[k] = &p
		return &p
	}
	for _, x := range list {
		ports := land[x.k]
		status, names, carried := "not_carried", []string{}, []string{}
		if len(ports) == 0 {
			status = "unknown"
			names = append(names, "no MDS port known for this FI")
		}
		for _, k := range ports {
			names = append(names, k[0]+" "+k[1])
			p := port(k)
			if p == nil {
				if status != "carried" {
					status = "unknown"
				}
				continue
			}
			c, known := p.Carries(x.vsan)
			switch {
			case !known:
				if status != "carried" {
					status = "unknown"
				}
			case c:
				status = "carried"
			}
			carried = append(carried, carriesText(p))
		}
		w.exec("INSERT OR IGNORE INTO vhba_vsan_trunk(wwpn,domain,fi,vsan,status,ports,carried) VALUES(?,?,?,?,?,?,?)",
			x.wwpn, x.k.dom, x.k.fi, x.vsan, status, strings.Join(names, ", "), strings.Join(carried, "; "))
	}
}

// carriesText says what a port carries, for the finding.
func carriesText(p *mds.Port) string {
	if p.TrunkKnown && (strings.HasPrefix(strings.ToUpper(p.Mode), "T") || len(p.TrunkUp) > 0) {
		if len(p.TrunkUp) == 0 {
			return "no VSAN up on the trunk"
		}
		return "trunk VSANs up " + intList(p.TrunkUp)
	}
	if p.VSAN > 0 {
		return "VSAN " + strconv.Itoa(p.VSAN)
	}
	return "not known"
}

func intList(l []int) string {
	s := make([]string, len(l))
	for i, v := range l {
		s[i] = strconv.Itoa(v)
	}
	return strings.Join(s, ",")
}

func parseIntList(s string) []int {
	var out []int
	for _, p := range strings.Split(s, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// eachTx runs q in the build transaction and calls fn per row.
func (w *writer) eachTx(q string, fn func(*sql.Rows) error, args ...any) error {
	rs, err := w.tx.QueryContext(w.ctx, q, args...)
	if err != nil {
		return err
	}
	defer rs.Close()
	for rs.Next() {
		if err := fn(rs); err != nil {
			return err
		}
	}
	return rs.Err()
}
