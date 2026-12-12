package api

import (
	"context"
	"net/url"
	"strings"

	"github.com/peleg2312/sanset/internal/topology"
)

// objZonesTable lists the zones a WWPN is in, each opening its zone page
// (an array port's page: which zones reach it, not only which hosts).
func objZonesTable(ctx context.Context, t *topology.Snapshot, wwpn, title string) ObjTable {
	zr := zonesWith(ctx, t, wwpn)
	zt := ObjTable{Key: "zones", Title: title, Total: len(zr), Cols: []ObjCol{{Key: "zone", Label: "Zone"}, {Key: "fab", Label: "Fabric"}, {Key: "vsan", Label: "VSAN", Unit: "count"}, {Key: "n", Label: "Members", Unit: "count"}}}
	// The same zone can be read at two sites (each its own copy): a Site
	// column tells the rows apart when any zone has one.
	sites := false
	for _, r := range zr {
		sites = sites || rowStr(r, "site") != ""
	}
	if sites {
		zt.Cols = append(zt.Cols, ObjCol{Key: "site", Label: "Site"})
	}
	for _, r := range zr {
		cells := []ObjCell{cLink(rowStr(r, "name"), zoneHref(rowStr(r, "fabric"), rowInt(r, "vsan"), rowStr(r, "site"), rowStr(r, "name"))),
			cText(rowStr(r, "fabric")), cNum(rowFloat(r, "vsan")), cNum(rowFloat(r, "members"))}
		if sites {
			cells = append(cells, cText(rowStr(r, "site")))
		}
		zt.Rows = append(zt.Rows, ObjRow{Cells: cells})
	}
	if len(zt.Rows) > 300 {
		zt.Rows = zt.Rows[:300]
	}
	return zt
}

// elemHref is the page of an incident, walk or failure element ("sg:<array>/<sg>",
// "aggr:<cluster>/<aggr>", "fi:<domain>/<side>"): its object page, "" when it
// has none. The same map as web/src/links.ts elemHref.
func elemHref(el string) string {
	k, v, ok := strings.Cut(el, ":")
	if !ok || v == "" {
		return ""
	}
	a, r, _ := strings.Cut(v, "/")
	both := a != "" && r != ""
	switch k {
	case "vm":
		if both {
			return vmHref(a, r)
		}
	case "host":
		if both {
			return hostHref(a, r)
		}
	case "cluster":
		if r != "" {
			return objHref("vm-cluster", "vc", a, "cluster", r)
		}
	case "vcenter":
		return objHref("vcenter", "name", v)
	case "ds":
		if both {
			return dsHref(a, r)
		}
		return objHref("datastore", "name", v)
	case "lun":
		return lunHref(v)
	case "sg":
		if both {
			return objHref("pmax-sg", "array", a, "sg", r)
		}
	case "srp":
		return objHref("pmax-srp", "array", a, "srp", r)
	case "director":
		if both {
			return objHref("pmax-director", "array", a, "director", r)
		}
	case "feport":
		if both {
			return objHref("pmax-port", "array", a, "port", r)
		}
	case "array":
		return arrHref(pmaxPlat, a)
	case "ontap":
		return arrHref("ontap", a)
	case "pfsystem":
		return objHref("pflex-system", "system", a)
	case "pfvol":
		if both {
			return objHref("pflex-volume", "system", a, "volume", r)
		}
	case "pfpool":
		if both {
			return objHref("pflex-pool", "system", a, "pool", r)
		}
	case "aggr":
		if both {
			return naAggrHref(a, r)
		}
	case "navol":
		parts := strings.Split(v, "/")
		if len(parts) >= 3 {
			return naVolHref(parts[0], parts[1], strings.Join(parts[2:], "/"))
		}
		if both {
			return objHref("netapp-volume", "cluster", a, "volume", r)
		}
	case "port":
		if both {
			return portHref(a, r)
		}
		return "/fabric/" + url.PathEscape(v)
	case "switch":
		return "/fabric/" + url.PathEscape(v)
	case "fi":
		if both {
			return "/fabric/fi/" + url.PathEscape(a) + "/" + url.PathEscape(r)
		}
		return "/fabric/fi"
	case "fabric":
		if strings.Contains(v, "+") {
			return "/fabric"
		}
		return "/fabric?" + url.Values{"fabric": {v}}.Encode()
	}
	return ""
}

// ArrayMaskingView is one PowerMax masking view on the array page's Hosts tab.
type ArrayMaskingView struct{ Name, SG, PG, IG string }

// arrayMaskingViews lists an array's masking views (at most 2,000), nil when masking was not read.
func arrayMaskingViews(ctx context.Context, t *topology.Snapshot, a string) []ArrayMaskingView {
	if !t.HasTable(ctx, "pmax_mviews") {
		return nil
	}
	rows, err := t.Rows(ctx, `SELECT name, sg, pg, ig FROM pmax_mviews WHERE array = ? ORDER BY ig, name LIMIT 2000`, a)
	if err != nil {
		return nil
	}
	out := make([]ArrayMaskingView, 0, len(rows))
	for _, r := range rows {
		out = append(out, ArrayMaskingView{Name: rowStr(r, "name"), SG: rowStr(r, "sg"), PG: rowStr(r, "pg"), IG: rowStr(r, "ig")})
	}
	return out
}

// replHrefs sets each replication row's Href to its object page where the
// topology has the object (rows is a copy: the cached set is not changed).
func (s *Server) replHrefs(ctx context.Context, rows []ReplItem) []ReplItem {
	ref, err := s.Snaps.Acquire()
	if err != nil {
		return rows
	}
	defer ref.Release()
	out := append([]ReplItem(nil), rows...)
	for i := range out {
		it := &out[i]
		switch it.Platform {
		case "PowerMax":
			if it.System != "" && it.Object != "" {
				it.Href = objHref("pmax-sg", "array", it.System, "sg", it.Object)
			}
		case "NetApp":
			svm, vol, ok := strings.Cut(it.Object, ":")
			if !ok || vol == "" {
				continue
			}
			if r, _ := ref.Snap.Rows(ctx, `SELECT 1 FROM ontap_volumes WHERE cluster = ? AND svm = ? AND name = ? LIMIT 1`, it.System, svm, vol); len(r) > 0 {
				it.Href = naVolHref(it.System, svm, vol)
			}
		}
	}
	return out
}
