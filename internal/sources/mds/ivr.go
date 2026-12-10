package mds

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"
)

// cmdIVR is the read-only active IVR (Inter-VSAN Routing) zoneset. IVR zones
// join members of DIFFERENT VSANs, so each member carries its own VSAN (and
// the autonomous fabric ID); an HBA zoned only through IVR is in no regular
// zone. Printed layout (Cisco TechNote 200087, "IVR Scenarios and VSAN
// topologies",
// https://www.cisco.com/c/en/us/support/docs/storage-networking/ivr/200087-IVR-Scenarios-and-vsan-topologies.html):
//
//	Zoneset name IVR_ZONESET1
//	     Zone name ivr_zone1
//	     *pwwn  21:00:00:e0:8b:1f:fe:d9 vsan 10 autonomous-fabric-id 1
//	     *pwwn  21:00:00:04:cf:8c:53:13 vsan 20 autonomous-fabric-id 1
//
// ("*" marks an online member.) A switch without "feature ivr" does not know
// the command and refuses it: the collector then asks again a day later.
// The JSON keys are not documented in the sources reached (GUESS: the same
// TABLE_zoneset/ROW_zone shape as "show zoneset active", member rows with a
// pWWN or device-alias and a vsan); JSON that yields nothing is read as text.
const cmdIVR = "show ivr zoneset active"

// IVRMember is one member of an IVR zone: a pWWN (or a device-alias, then
// resolved by the topology) in its own VSAN.
type IVRMember struct {
	WWPN  string `json:"wwpn,omitempty"`
	Alias string `json:"alias,omitempty"`
	VSAN  int    `json:"vsan"`
	AFID  int    `json:"afid,omitempty"`
}

// IVRZone is one zone of the active IVR zoneset.
type IVRZone struct {
	Zoneset string      `json:"zoneset"`
	Name    string      `json:"name"`
	Members []IVRMember `json:"members"`
}

// ParseIVRZones reads "show ivr zoneset active", text or JSON.
func ParseIVRZones(body any) []IVRZone {
	if txt, ok := body.(string); ok {
		return ParseIVRZonesText(txt)
	}
	byName := map[string]*IVRZone{}
	var order []string
	walk(body, nil, func(o, ctx map[string]any) {
		zn := str(first(nil, ctx, "zone_name", "zonename"))
		if zn == "" {
			return
		}
		m := IVRMember{VSAN: intOf(first(o, nil, "vsan", "vsan_id", "member_vsan", "mem_vsan"))}
		m.AFID = intOf(first(o, nil, "afid", "autonomous_fabric_id", "autonomous-fabric-id"))
		if w, ok := looseWWN(first(o, nil, "pwwn", "wwn", "port_name", "mem_pwwn")); ok {
			m.WWPN = w
		} else if a := str(first(o, nil, "dev_alias", "device_alias", "devalias", "mem_dev_alias")); a != "" {
			m.Alias = a
		} else {
			return
		}
		z := byName[zn]
		if z == nil {
			z = &IVRZone{Name: zn, Zoneset: str(first(nil, ctx, "zoneset_name", "zonesetname"))}
			byName[zn] = z
			order = append(order, zn)
		}
		z.Members = append(z.Members, m)
	})
	out := make([]IVRZone, 0, len(order))
	for _, n := range order {
		out = append(out, *byName[n])
	}
	return sortIVR(out)
}

// ParseIVRZonesText reads the printed IVR zoneset (layout above).
func ParseIVRZonesText(text string) []IVRZone {
	var out []IVRZone
	zs := ""
	for _, line := range textLines(text) {
		f := strings.Fields(strings.ReplaceAll(line, "*", " "))
		if len(f) == 0 {
			continue
		}
		k := strings.ToLower(f[0])
		switch {
		case k == "zoneset" && len(f) >= 3 && strings.EqualFold(f[1], "name"):
			zs = f[2]
		case k == "zone" && len(f) >= 3 && strings.EqualFold(f[1], "name"):
			out = append(out, IVRZone{Zoneset: zs, Name: f[2]})
		case (k == "pwwn" || k == "device-alias") && len(f) >= 2 && len(out) > 0:
			m := IVRMember{}
			if k == "pwwn" {
				w, ok := looseWWN(f[1])
				if !ok {
					continue
				}
				m.WWPN = w
			} else {
				m.Alias = f[1]
			}
			for i := 2; i+1 < len(f); i++ {
				switch strings.ToLower(f[i]) {
				case "vsan":
					m.VSAN, _ = strconv.Atoi(f[i+1])
				case "autonomous-fabric-id":
					m.AFID, _ = strconv.Atoi(f[i+1])
				}
			}
			z := &out[len(out)-1]
			z.Members = append(z.Members, m)
		}
	}
	return sortIVR(out)
}

func sortIVR(out []IVRZone) []IVRZone {
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// readIVR fills inv.IVRZones from the hourly call. Refused (no IVR on this
// switch, the usual case): asked again a day later, not an error. Failed
// otherwise, or JSON the parser cannot read: the printed form is asked once;
// still nothing: the last IVR zones are kept and the reason logged.
func (col *Collector) readIVR(ctx context.Context, inv *Inventory, byCmd map[string]Output, now time.Time) {
	o, asked := byCmd[cmdIVR]
	keep := func() {
		if col.inv != nil {
			inv.IVRZones = col.inv.IVRZones
		}
	}
	if !asked {
		keep()
		return
	}
	if o.Err != nil && refusedCmd(ctx, o.Err) {
		col.ivrOff = now
		slog.Info("IVR zoneset not read (IVR not enabled?), asked again in a day", "switch", col.c.src.Name, "err", o.Err)
		keep()
		return
	}
	var zs []IVRZone
	if o.Err == nil {
		zs = ParseIVRZones(o.Body)
	}
	if _, isText := o.Body.(string); o.Err == nil && (len(zs) > 0 || o.Body == nil || isText) {
		inv.IVRZones = zs // text already, or JSON read (none: IVR on, no active IVR zoneset)
		return
	}
	if !errors.Is(o.Err, errNoAnswer) {
		// JSON in a layout the parser does not know, or no JSON: the printed form.
		if t, err := col.c.ShowText(ctx, cmdIVR); err == nil && len(t) == 1 && t[0].Err == nil {
			txt, _ := t[0].Body.(string)
			inv.IVRZones = ParseIVRZonesText(txt)
			return
		}
	}
	slog.Warn("IVR zoneset not read, last IVR zones kept", "switch", col.c.src.Name, "err", o.Err)
	keep()
}
