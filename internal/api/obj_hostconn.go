package api

// Host connection object pages (docs/ui-objects.md): a NetApp FC LIF
// (netapp-lif), a NetApp initiator group (netapp-igroup), a PowerMax initiator
// group (pmax-ig) and a PowerMax masking view (pmax-mview). They answer "which
// hosts reach which LUNs over which array ports": initiators resolved to the
// ESXi host, HBA and switch port they log in on; LUNs through the LUN maps
// (NetApp, with Selective LUN Map's reporting nodes) or the masking views
// (PowerMax).

import (
	"context"
	"sort"
	"strconv"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

func naLIFHref(cluster, svm, lif string) string {
	return objHref("netapp-lif", "cluster", cluster, "svm", svm, "lif", lif)
}
func naIgroupHref(cluster, svm, ig string) string {
	return objHref("netapp-igroup", "cluster", cluster, "svm", svm, "igroup", ig)
}
func pmaxIGHref(array, ig string) string { return objHref("pmax-ig", "array", array, "ig", ig) }
func pmaxMViewHref(array, mv string) string {
	return objHref("pmax-mview", "array", array, "name", mv)
}

// zoneHref is a zone page's address from a zones row (fabric, vsan, site, name).
func zoneHref(fabric string, vsan int64, site, name string) string {
	return objHref("mds-zone", "fabric", fabric, "fsite", site, "vsan", strconv.FormatInt(vsan, 10), "name", name)
}

// initInfo is one initiator WWPN resolved: the ESXi host, the UCS vHBA and
// the switch port it logs in on (each empty when not known).
type initInfo struct {
	WWPN, Host, VC, Cluster string
	VHBA, Profile, Server   string
	Switch, SwPort, Fabric  string
}

// objInitiators resolves WWPNs (lower case, colon form) to hosts, vHBAs and logins.
func objInitiators(ctx context.Context, t *topology.Snapshot, wwpns []string) map[string]*initInfo {
	out := map[string]*initInfo{}
	for _, w := range wwpns {
		out[strings.ToLower(w)] = &initInfo{WWPN: strings.ToLower(w)}
	}
	if len(out) == 0 {
		return out
	}
	ws := make([]string, 0, len(out))
	for w := range out {
		ws = append(ws, w)
	}
	sort.Strings(ws)
	for i := 0; i < len(ws); i += 500 {
		part := ws[i:min(i+500, len(ws))]
		ph, args := sqlIn(part)
		if rows, err := t.Rows(ctx, `SELECT b.wwpn, h.name AS host, COALESCE(h.cluster,'') AS cl, c.name AS vc FROM hbas b JOIN hosts h ON h.id = b.host_id
  JOIN vcenters c ON c.id = h.vc_id WHERE b.wwpn IN (`+ph+`)`, args...); err == nil {
			for _, r := range rows {
				if x := out[rowStr(r, "wwpn")]; x != nil {
					x.Host, x.VC, x.Cluster = rowStr(r, "host"), rowStr(r, "vc"), rowStr(r, "cl")
				}
			}
		}
		if t.HasTable(ctx, "ucs_vhbas") {
			if rows, err := t.Rows(ctx, `SELECT wwpn, COALESCE(vhba,'') AS vhba, COALESCE(profile,'') AS profile, COALESCE(server,'') AS server FROM ucs_vhbas WHERE wwpn IN (`+ph+`)`, args...); err == nil {
				for _, r := range rows {
					if x := out[rowStr(r, "wwpn")]; x != nil {
						x.VHBA, x.Profile, x.Server = rowStr(r, "vhba"), rowStr(r, "profile"), rowStr(r, "server")
					}
				}
			}
		}
		if rows, err := t.Rows(ctx, `SELECT wwpn, switch, port, fabric FROM fabric_logins WHERE wwpn IN (`+ph+`) ORDER BY switch, port`, args...); err == nil {
			for _, r := range rows {
				if x := out[rowStr(r, "wwpn")]; x != nil && x.Switch == "" {
					x.Switch, x.SwPort, x.Fabric = rowStr(r, "switch"), rowStr(r, "port"), rowStr(r, "fabric")
				}
			}
		}
	}
	return out
}

// initiatorsTable lists initiators with their host, HBA and switch port. An
// initiator that is not logged in is a problem worth a line (warn).
func initiatorsTable(key, title string, infos map[string]*initInfo) (ObjTable, int) {
	tb := ObjTable{Key: key, Title: title, Open: true, Cols: []ObjCol{{Key: "wwpn", Label: "Initiator"}, {Key: "host", Label: "ESXi host"}, {Key: "cl", Label: "Cluster"},
		{Key: "hba", Label: "HBA (UCS vHBA)"}, {Key: "at", Label: "Logged in at"}, {Key: "fab", Label: "Fabric"}}}
	out := 0
	ws := make([]string, 0, len(infos))
	for w := range infos {
		ws = append(ws, w)
	}
	sort.Slice(ws, func(i, j int) bool {
		a, b := infos[ws[i]], infos[ws[j]]
		if a.Host != b.Host {
			return a.Host < b.Host
		}
		return a.WWPN < b.WWPN
	})
	for _, w := range ws {
		x := infos[w]
		host := cText("not an ESXi host SANset knows")
		if x.Host != "" {
			host = cLink(x.Host, hostHref(x.VC, x.Host))
		}
		hba := cText(x.VHBA)
		if x.Profile != "" {
			hba.Hint = "Service profile " + x.Profile + ", server " + x.Server
		}
		at := ObjCell{Text: "not logged in", Tone: "warn"}
		row := ObjRow{}
		if x.Switch != "" {
			at = cLink(x.Switch+" "+x.SwPort, portHref(x.Switch, x.SwPort))
		} else {
			out++
			row.Tone = "warn"
		}
		row.Cells = []ObjCell{cText(x.WWPN), host, cText(x.Cluster), hba, at, cText(x.Fabric)}
		tb.Rows = append(tb.Rows, row)
	}
	tb.Total = len(tb.Rows)
	if len(tb.Rows) > 500 {
		tb.Rows = tb.Rows[:500]
	}
	return tb, out
}

// zonesWith lists the zones a WWPN is in (zones table rows).
func zonesWith(ctx context.Context, t *topology.Snapshot, wwpn string) []map[string]any {
	rows, _ := t.Rows(ctx, `SELECT z.id, z.fabric, COALESCE(z.vsan,0) AS vsan, COALESCE(z.zoneset,'') AS zoneset, z.name, z.site,
  (SELECT count(*) FROM zone_members m2 WHERE m2.zone_id = z.id) AS members
  FROM zone_members m JOIN zones z ON z.id = m.zone_id WHERE m.wwpn = ? ORDER BY z.fabric, z.name, z.site`, strings.ToLower(wwpn))
	return rows
}
