package api

// Fabric object pages: one MDS zone, with each member as a link to what it is
// (ESXi host, array port, FI) and the switch port it logs in on.

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

func init() { regObj("mds-zone", objZone) }

func portHref(sw, port string) string {
	return "/fabric/" + url.PathEscape(sw) + "?port=" + url.QueryEscape(port)
}

func objZone(ctx context.Context, s *Server, t *topology.Snapshot, q url.Values, _ time.Duration) (*ObjPage, error) {
	fabric, name := q.Get("fabric"), q.Get("name")
	vsan, err := strconv.Atoi(q.Get("vsan"))
	if fabric == "" || name == "" || err != nil {
		return nil, objBad("fabric, vsan and name are required")
	}
	x, err := s.zoneIndex(t)
	if err != nil {
		return nil, err
	}
	site := q.Get("fsite") // not "site": the UI's site picker reads ?site=
	z, ok := x.FindZone(fabric, vsan, name)
	if !ok && site != "" {
		z, ok = x.FindZone(site+"/"+fabric, vsan, name)
	}
	if !ok {
		n := 0
		for _, c := range x.Zones {
			if c.Fabric == fabric && c.VSAN == vsan && c.Name == name && (site == "" || c.Site == site) {
				z, n = c, n+1
			}
		}
		ok = n == 1
	}
	if !ok {
		return nil, errObjNotFound
	}
	d, err := t.ZoneDetail(ctx, x.ZoneIndex, z)
	if err != nil {
		return nil, err
	}
	p := &ObjPage{Kind: "mds-zone", KindLabel: "Zone", Name: z.Name,
		Sub: fmt.Sprintf("Fabric %s, VSAN %d, zoneset %s: %d members, %d logged in", z.Fabric, z.VSAN, z.Zoneset, z.Members, z.LoggedIn)}
	fl := "Fabric " + z.Fabric
	if z.Site != "" {
		fl = z.Site + " fabric " + z.Fabric
	}
	zl := "/zones?zone=" + url.QueryEscape(z.Name) + "&zf=" + url.QueryEscape(z.Fabric) + "&zv=" + strconv.Itoa(z.VSAN)
	p.Up = []ObjLink{{Kind: "Fabric", Name: fl, Href: "/zones?fabric=" + url.QueryEscape(z.Fabric)}}
	p.Facts = []ObjFact{{Label: "Fabric", Value: z.Fabric}, {Label: "VSAN", Value: strconv.Itoa(z.VSAN)}, {Label: "Zoneset", Value: z.Zoneset},
		{Label: "Initiators", Value: strconv.Itoa(z.Initiators)}, {Label: "Targets", Value: strconv.Itoa(z.Targets)}}
	if len(z.Flags) > 0 {
		p.Facts = append(p.Facts, ObjFact{Label: "Flags", Value: strings.Join(z.Flags, ", "), Tone: "warn"})
	}
	p.Actions = []ObjLink{{Name: "On the Zones page", Href: zl}}
	tb := ObjTable{Key: "members", Title: "Members", Total: len(d.List), Open: true,
		Cols: []ObjCol{{Key: "who", Label: "What it is"}, {Key: "alias", Label: "Alias"}, {Key: "given", Label: "Zoned as"}, {Key: "wwpn", Label: "pWWN"}, {Key: "at", Label: "Logged in at"}, {Key: "zones", Label: "Zones it is in", Unit: "count"}}}
	switches := map[string]bool{}
	for _, m := range d.List {
		who := cText(m.Text)
		switch {
		case m.Host != "" && m.VC != "":
			who = cLink(m.Host+" (ESXi host)", hostHref(m.VC, m.Host))
			who.Hint = m.HBA
		case m.Kind == topology.DevStorage && m.Array != "":
			who = cLink(m.Array+" "+m.ArrayPort, arrayHrefOf(m.Array))
			if svm, lif, ok := strings.Cut(m.ArrayPort, "/"); ok && m.Platform == "ontap" {
				who = cLink(m.Array+" "+lif, naLIFHref(m.Array, svm, lif))
				who.Hint = "NetApp FC LIF of SVM " + svm
			} else if m.Platform == "powermax" && m.ArrayPort != "" {
				who.Href = objHref("pmax-port", "array", m.Array, "port", m.ArrayPort)
			}
		case m.Kind == topology.DevFI && m.FI != "":
			dom, side, _ := strings.Cut(m.FI, "/")
			who = cLink(m.Text, "/fabric/fi/"+url.PathEscape(dom)+"/"+url.PathEscape(side))
		}
		at := ObjCell{Text: "not logged in", Tone: "warn"}
		if len(m.Logins) > 0 {
			l := m.Logins[0]
			at = cLink(l.Switch+" "+l.Port, portHref(l.Switch, l.Port))
			switches[l.Switch] = true
		} else if m.WWPN != "" {
			p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("Member %s (%s) is not logged in to any polled switch.", orBlank(m.Alias, m.WWPN), m.Text)})
		}
		row := ObjRow{Cells: []ObjCell{who, cText(m.Alias), cText(m.Given + " " + m.GivenAs), cText(m.WWPN), at, cNum(float64(m.Zones))}}
		if at.Tone == "warn" {
			row.Tone = "warn"
		}
		tb.Rows = append(tb.Rows, row)
	}
	p.Tables = append(p.Tables, tb)
	for sw := range switches {
		p.Up = append(p.Up, ObjLink{Kind: "Switch", Name: sw, Href: "/fabric/" + url.PathEscape(sw)})
		break
	}
	if len(d.Shared) > 0 {
		st := ObjTable{Key: "shared", Title: "Other zones with the same members", Total: d.SharedTotal,
			Cols: []ObjCol{{Key: "zone", Label: "Zone"}, {Key: "shared", Label: "Members shared", Unit: "count"}, {Key: "members", Label: "Its members", Unit: "count"}}}
		for _, o := range d.Shared {
			st.Rows = append(st.Rows, ObjRow{Cells: []ObjCell{cLink(o.Name, objHref("mds-zone", "fabric", o.Fabric, "fsite", o.Site, "vsan", strconv.Itoa(o.VSAN), "name", o.Name)), cNum(float64(o.Shared)), cNum(float64(o.Members))}})
		}
		p.Tables = append(p.Tables, st)
	}
	if z.Unresolved > 0 {
		p.Problems = append(p.Problems, ObjLine{Tone: "warn", Text: fmt.Sprintf("%d members resolve to no pWWN (an alias or FCID nothing answers to).", z.Unresolved)})
	}
	switch {
	case z.Members > 0 && z.LoggedIn == z.Members && len(z.Flags) == 0:
		p.Verdict = ObjVerdict{Tone: "ok", Title: fmt.Sprintf("Normal: all %d members are logged in and the zone follows best practice.", z.Members)}
	case z.LoggedIn < z.Members:
		p.Verdict = ObjVerdict{Tone: "warn", Title: fmt.Sprintf("Not normal: %d of %d members are not logged in.", z.Members-z.LoggedIn, z.Members), Lines: p.Problems}
	default:
		p.Verdict = ObjVerdict{Tone: "warn", Title: "Worth a look: " + strings.Join(z.Flags, ", ") + ".", Lines: p.Problems}
	}
	p.Notes = []string{"Port numbers (load, errors, credits) are on each port's page: open \"Logged in at\"."}
	return p, nil
}
