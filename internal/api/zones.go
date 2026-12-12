package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/topology"
)

// Zones browser and end devices (docs/fabric-pages.md): NDFC SAN's Zoning and
// End devices screens, read-only. The index is read once per snapshot; each
// request filters, sorts and pages it in memory.

// zoneIdx is the snapshot's zone index plus a lowercase search text per zone
// and per device.
type zoneIdx struct {
	*topology.ZoneIndex
	zoneText []string
	devText  []string
}

func (s *Server) zoneIndex(t *topology.Snapshot) (*zoneIdx, error) {
	v, err := s.pageCache.get(t, "zoneindex", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		x, err := t.ZoneIndex(ctx)
		if err != nil {
			return nil, err
		}
		out := &zoneIdx{ZoneIndex: x, zoneText: make([]string, len(x.Zones)), devText: make([]string, len(x.Devices))}
		for i, z := range x.Zones {
			var b strings.Builder
			b.WriteString(z.Name + "\n" + z.Zoneset)
			for _, w := range x.MembersOf(z) {
				who := x.WhoIs(w)
				b.WriteString("\n" + w + "\n" + x.AliasOf(z.Dom(), w) + "\n" + who.Text)
			}
			for _, a := range z.FCAliases { // fcalias names (smart zoning sites zone by fcalias, not device-alias)
				b.WriteString("\n" + a)
			}
			out.zoneText[i] = strings.ToLower(b.String())
		}
		for i, d := range x.Devices {
			out.devText[i] = strings.ToLower(strings.Join([]string{d.WWPN, d.Alias, d.Text, d.Switch, d.Port, d.FCID, d.FCAlias}, "\n"))
		}
		return out, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*zoneIdx), nil
}

// fabricIs: the zone or login's fabric matches "A" or "site/A".
func fabricIs(want, site, letter string) bool {
	return want == "" || want == letter || want == site+"/"+letter
}

// pageParams reads offset/limit, or page/size (page counts from 1).
func pageParams(r *http.Request) (offset, limit int) {
	q := r.URL.Query()
	if q.Get("size") != "" || q.Get("page") != "" {
		size := intParam(r, "size", 50, 500)
		pg := max(intParam(r, "page", 1, 1<<20), 1)
		return (pg - 1) * size, size
	}
	return intParam(r, "offset", 0, 1<<30), intParam(r, "limit", 50, 500)
}

func zcut[T any](rows []T, offset, limit int) []T {
	if offset >= len(rows) {
		return []T{}
	}
	return rows[offset:min(len(rows), offset+limit)]
}

// ZonesSummary counts zones per flag, fabric and VSAN (each over the rows
// every other filter keeps), and names the active zonesets.
type ZonesSummary struct {
	Zones     int // every zone at the site
	Flags     map[string]int
	Fabrics   map[string]int
	VSANs     map[string]int
	Zonesets  []topology.Zoneset
	RefsKnown bool
}

type zonesResp struct {
	Rows    []topology.ZoneRow
	Total   int
	Summary ZonesSummary
}

func (s *Server) zonesList(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	site, err := siteParam(w, r, t)
	if err != nil {
		return nil, err
	}
	x, err := s.zoneIndex(t)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	fabric, sw, text := q.Get("fabric"), q.Get("switch"), strings.ToLower(strings.TrimSpace(q.Get("q")))
	vsan := -1
	if v, err := strconv.Atoi(q.Get("vsan")); err == nil {
		vsan = v
	}
	var flags []string
	for _, f := range strings.Split(q.Get("flag"), ",") {
		if f = strings.TrimSpace(f); f != "" {
			flags = append(flags, f)
		}
	}
	onSwitch := func(z topology.ZoneRow) bool {
		if sw == "" {
			return true
		}
		for _, m := range x.MembersOf(z) {
			for _, l := range x.LoginsOf(m) {
				if l.Switch == sw {
					return true
				}
			}
		}
		return false
	}
	sum := ZonesSummary{Flags: map[string]int{}, Fabrics: map[string]int{}, VSANs: map[string]int{}, Zonesets: []topology.Zoneset{}, RefsKnown: x.RefsKnown}
	for _, f := range topology.ZoneFlags {
		sum.Flags[f] = 0
	}
	for _, zs := range x.Zonesets {
		if site == "" || zs.Site == site {
			sum.Zonesets = append(sum.Zonesets, zs)
		}
	}
	rows := []topology.ZoneRow{}
	for i, z := range x.Zones {
		if site != "" && z.Site != site {
			continue
		}
		sum.Zones++
		okText := text == "" || strings.Contains(x.zoneText[i], text)
		if !okText || !onSwitch(z) {
			continue
		}
		okFab, okVSAN := fabricIs(fabric, z.Site, z.Fabric), vsan < 0 || z.VSAN == vsan
		okFlag := true
		for _, f := range flags {
			if !hasStr(z.Flags, f) {
				okFlag = false
			}
		}
		if okVSAN && okFlag {
			sum.Fabrics[z.Dom()]++
		}
		if okFab && okFlag {
			sum.VSANs[strconv.Itoa(z.VSAN)]++
		}
		if okFab && okVSAN {
			for _, f := range z.Flags {
				sum.Flags[f]++
			}
		}
		if okFab && okVSAN && okFlag {
			rows = append(rows, z)
		}
	}
	sortZones(rows, q.Get("sort"))
	off, lim := pageParams(r)
	return zonesResp{Rows: zcut(rows, off, lim), Total: len(rows), Summary: sum}, nil
}

func hasStr(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// sortZones: problems first by default (most flags, then fabric, VSAN, name).
func sortZones(rows []topology.ZoneRow, by string) {
	desc := strings.HasPrefix(by, "-")
	key := strings.TrimPrefix(by, "-")
	name := func(a, b topology.ZoneRow) bool {
		if a.Dom() != b.Dom() {
			return a.Dom() < b.Dom()
		}
		if a.VSAN != b.VSAN {
			return a.VSAN < b.VSAN
		}
		return a.Name < b.Name
	}
	num := func(f func(topology.ZoneRow) int) func(a, b topology.ZoneRow) int {
		return func(a, b topology.ZoneRow) int { return f(a) - f(b) }
	}
	var cmp func(a, b topology.ZoneRow) int
	switch key {
	case "name":
		cmp = func(a, b topology.ZoneRow) int { return strings.Compare(a.Name, b.Name) }
	case "fabric":
		cmp = func(a, b topology.ZoneRow) int { return strings.Compare(a.Dom(), b.Dom()) }
	case "vsan":
		cmp = num(func(z topology.ZoneRow) int { return z.VSAN })
	case "zoneset":
		cmp = func(a, b topology.ZoneRow) int { return strings.Compare(a.Zoneset, b.Zoneset) }
	case "members":
		cmp = num(func(z topology.ZoneRow) int { return z.Members + z.Unresolved })
	case "initiators":
		cmp = num(func(z topology.ZoneRow) int { return z.Initiators })
	case "targets":
		cmp = num(func(z topology.ZoneRow) int { return z.Targets })
	case "loggedin":
		cmp = num(func(z topology.ZoneRow) int { return z.LoggedIn })
	default: // flags: most problems first
		cmp = num(func(z topology.ZoneRow) int { return len(z.Flags) })
		if key != "flags" {
			desc = true
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		c := cmp(rows[i], rows[j])
		if desc {
			c = -c
		}
		if c != 0 {
			return c < 0
		}
		return name(rows[i], rows[j])
	})
}

func (s *Server) zoneDetail(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	site, err := siteParam(w, r, t)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	name, fabric := q.Get("zone"), q.Get("fabric")
	vsan, err := strconv.Atoi(q.Get("vsan"))
	if name == "" || fabric == "" || err != nil {
		return nil, httpErr{http.StatusBadRequest, errors.New("fabric, vsan and zone are required")}
	}
	x, err := s.zoneIndex(t)
	if err != nil {
		return nil, err
	}
	z, ok := x.FindZone(fabric, vsan, name)
	if !ok && site != "" {
		z, ok = x.FindZone(site+"/"+fabric, vsan, name)
	}
	if !ok { // a letter with sites set: the one zone of that name, if only one
		n := 0
		for _, c := range x.Zones {
			if c.Fabric == fabric && c.VSAN == vsan && c.Name == name && (site == "" || c.Site == site) {
				z, n = c, n+1
			}
		}
		ok = n == 1
	}
	if !ok {
		return nil, httpErr{http.StatusNotFound, errors.New("no active zone " + name + " in VSAN " + strconv.Itoa(vsan) + " on fabric " + fabric)}
	}
	return t.ZoneDetail(r.Context(), x.ZoneIndex, z)
}

// DevicesSummary counts logins per kind and fabric (each over the rows every
// other filter keeps), the ones in no zone, and lists the switches.
type DevicesSummary struct {
	Devices  int // every login at the site
	Kinds    map[string]int
	Fabrics  map[string]int
	NotZoned int // hosts, array ports and unknown devices in no zone (FI uplinks are never zoned: NotZonedFI)
	// NotZonedFI: FI uplinks in no zone, which is normal (the servers behind
	// them are zoned): counted apart so the chip matches the banner (WP8 F140).
	NotZonedFI int `json:",omitempty"`
	Switches   []string
}

type devicesResp struct {
	Rows    []topology.EndDevice
	Total   int
	Summary DevicesSummary
}

func (s *Server) endDevices(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	site, err := siteParam(w, r, t)
	if err != nil {
		return nil, err
	}
	x, err := s.zoneIndex(t)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	fabric, sw, kind, text := q.Get("fabric"), q.Get("switch"), q.Get("kind"), strings.ToLower(strings.TrimSpace(q.Get("q")))
	notZoned := q.Get("notzoned") == "1"
	sum := DevicesSummary{Kinds: map[string]int{topology.DevHost: 0, topology.DevStorage: 0, topology.DevFI: 0, topology.DevUnknown: 0}, Fabrics: map[string]int{}, Switches: []string{}}
	seenSw := map[string]bool{}
	rows := []topology.EndDevice{}
	for i, d := range x.Devices {
		if site != "" && d.Site != site {
			continue
		}
		sum.Devices++
		if !seenSw[d.Switch] {
			seenSw[d.Switch] = true
			sum.Switches = append(sum.Switches, d.Switch)
		}
		if (sw != "" && d.Switch != sw) || (text != "" && !strings.Contains(x.devText[i], text)) {
			continue
		}
		// "In no zone" leaves FI uplinks out unless they are asked for by kind.
		okFab, okKind, okZ := fabricIs(fabric, d.Site, d.Fabric), kind == "" || d.Kind == kind, !notZoned || d.Zones == 0 && (d.Kind != topology.DevFI || kind == topology.DevFI)
		if okKind && okZ {
			sum.Fabrics[topologyDom(d.Site, d.Fabric)]++
		}
		if okFab && okZ {
			sum.Kinds[d.Kind]++
		}
		if okFab && okKind && d.Zones == 0 {
			if d.Kind == topology.DevFI {
				sum.NotZonedFI++
			} else {
				sum.NotZoned++
			}
		}
		if okFab && okKind && okZ {
			rows = append(rows, d)
		}
	}
	sort.Strings(sum.Switches)
	sortDevices(rows, q.Get("sort"))
	off, lim := pageParams(r)
	return devicesResp{Rows: zcut(rows, off, lim), Total: len(rows), Summary: sum}, nil
}

func topologyDom(site, letter string) string {
	if site == "" {
		return letter
	}
	return site + "/" + letter
}

// sortDevices: by switch and port by default (the index order).
func sortDevices(rows []topology.EndDevice, by string) {
	desc := strings.HasPrefix(by, "-")
	var key func(d topology.EndDevice) string
	numeric := false
	switch strings.TrimPrefix(by, "-") {
	case "wwpn":
		key = func(d topology.EndDevice) string { return d.WWPN }
	case "alias":
		key = func(d topology.EndDevice) string { return strings.ToLower(d.Alias + d.FCAlias) }
	case "what":
		key = func(d topology.EndDevice) string { return strings.ToLower(d.Kind + "\x00" + d.Text) }
	case "vsan":
		key, numeric = func(d topology.EndDevice) string { return strconv.Itoa(d.VSAN) }, true
	case "fcid":
		key = func(d topology.EndDevice) string { return d.FCID }
	case "speed":
		key = func(d topology.EndDevice) string { return d.Speed }
	case "zones":
		key, numeric = func(d topology.EndDevice) string { return strconv.Itoa(d.Zones) }, true
	default: // switch and port, the index order
		if desc {
			slices.Reverse(rows)
		}
		return
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := key(rows[i]), key(rows[j])
		if numeric {
			x, _ := strconv.Atoi(a)
			y, _ := strconv.Atoi(b)
			if desc {
				return x > y
			}
			return x < y
		}
		if desc {
			return a > b
		}
		return a < b
	})
}
