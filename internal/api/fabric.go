package api

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// Port states on the fabric page, worst first.
const (
	portFlap   = "flap"   // up/down more than flapChanges times in the last hour
	portDown   = "down"   // link down while something was cabled (logins seen, or the metric says down)
	portErrors = "errors" // CRC errors in the last hour
	portDrain  = "drain"  // TxWait past api.thresholds.txwait_warn on a link under the busy threshold: frames wait for credits (slow drain)
	portBusy   = "busy"   // a congestion culprit by over-utilization: TxWait on a link past port_warn, or past port_bad
	portNoZone = "nozone" // logged in, in no active zone
	portLook   = "look"   // a detective game day: errors, slow drain or busy, without saying which (blindPortState)
	portOK     = "ok"
	portUnused = "unused"
)

// PortCell is one port on the port map.
type PortCell struct {
	Port, State string
}

// ProblemPort is a port worth a look, with what is attached to it.
type ProblemPort struct {
	Switch, Fabric, Port, State string
	WWPN, Host, Attached        string
	CRC, Util, TxWaitPct        *float64
	CreditLoss                  *float64 `json:",omitempty"` // credit-loss recoveries in the last hour
	Cause                       string
	// Array and ArrayPort name the array front-end port on the port (PowerMax
	// serial and "FA-1D:4", or NetApp cluster and "svm/lif"), for a link.
	Array     string `json:",omitempty"`
	ArrayPort string `json:",omitempty"`
	// DownPolls: of the last flapPolls polls, how many saw the link down
	// (set for flapping ports).
	DownPolls int `json:",omitempty"`
}

// Flapping: more than flapChanges up/down changes in the last hour
// (flapPolls polls of 5 minutes).
const (
	flapChanges = 2
	flapPolls   = 12
)

// flapQueries read, per "switch/port", the up/down changes and the polls
// that saw the link down in the last hour (sanset_mds_port_up is 1 or 0).
const (
	flapChangesQ = "max by (instance, port) (changes(sanset_mds_port_up%s[1h]))"
	flapDownQ    = "max by (instance, port) (count_over_time(sanset_mds_port_up%s[1h]) - sum_over_time(sanset_mds_port_up%s[1h]))"
)

// flapText is the cause note of a flapping port.
func flapText(down int) string {
	return fmt.Sprintf("Flapping: down %d of last %d polls", down, flapPolls)
}

// FabricSide is one fabric's totals.
type FabricSide struct {
	Fabric string
	// Site is set only when a letter is two different fabrics (an A at each
	// site, different switches and zones): one row each, named by site.
	Site                            string `json:",omitempty"`
	Switches                        []string
	Ports, PortsUsed, Logins, Zones int
	Problems                        int
}

// FabricHealth is the fabric page.
type FabricHealth struct {
	Sides    []FabricSide
	Symmetry *topology.FabricSymmetry
	Maps     map[string][]PortCell // per switch
	// MapCounts counts each switch's map cells per state, so the page need not
	// walk ~6,000 cells for its "to look at" counts and legend.
	MapCounts map[string]map[string]int
	Problems  []ProblemPort // worst first; at most limit of them (Truncated)
	Hygiene   map[string]int
	Examples  []topology.Issue
	Metrics   bool
	Errors    []string
	PortsSeen int
	// ProblemsTotal counts the problem ports that match the request's
	// fabric and kind, before the cut to limit; ProblemCounts counts every
	// problem port per state (down, errors, drain, busy, nozone).
	ProblemsTotal int
	ProblemCounts map[string]int
	Truncated     bool // Problems lists only the worst limit of ProblemsTotal
	// siteSides: Sides of each site's own fabrics; swSite: each switch's site.
	siteSides map[string][]FabricSide
	swSite    map[string]string
}

// Problem port list bounds: on a bad day 2% of ~6,260 ports slow-drain and
// many more are busy, so only the worst are sent.
const (
	fabricProblemsDefault = 200
	fabricProblemsMax     = 1000
)

func (s *Server) fabricHealth(w http.ResponseWriter, r *http.Request) {
	ref, err := s.Snaps.Acquire()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	defer ref.Release()
	t := ref.Snap
	sha := ref.SHA
	h, err := s.fabCache.get(sha, held(s.Snaps, t, func() (*FabricHealth, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadFabric(ctx, t)
	}))
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	site, err := siteParam(w, r, t)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	q := r.URL.Query()
	out := h.atSite(site).cut(q.Get("fabric"), q.Get("kind"), intParam(r, "limit", fabricProblemsDefault, fabricProblemsMax))
	if q.Get("maps") == "0" {
		// Counts only (Home's Fabric card): the per-port maps are ~200 KB of
		// the ~240 KB answer at full scale, and Home asks every minute.
		out.Maps = map[string][]PortCell{}
	}
	writeJSON(w, out)
}

// cut returns a copy of h (which is cached and shared) with only the worst
// limit problem ports of the fabric and kind asked for ("" for any).
func (h *FabricHealth) cut(fabric, kind string, limit int) *FabricHealth {
	out := *h
	out.ProblemCounts = map[string]int{}
	out.Problems = make([]ProblemPort, 0, min(limit, len(h.Problems)))
	n := 0
	for _, p := range h.Problems { // already worst first
		out.ProblemCounts[p.State]++
		if (fabric != "" && p.Fabric != fabric) || (kind != "" && p.State != kind) {
			continue
		}
		n++
		if len(out.Problems) < limit {
			out.Problems = append(out.Problems, p)
		}
	}
	out.ProblemsTotal, out.Truncated = n, n > len(out.Problems)
	return &out
}

// attached says what a WWPN is: a host HBA, an array front-end port ("PowerMax 000197900597 FA-1D:4",
// "PowerMax front-end port" by its EMC OUI 00:09:7x when Unisphere did not list it), or unknown.
func attached(p topology.FabricPort) string {
	switch k := portKind(p); {
	case k == topology.KindISL:
		return "ISL"
	case k == topology.KindCore:
		return "core switch (NPV uplink)"
	case k == topology.KindFI && !p.LastSeen:
		return fmt.Sprintf("UCS FI uplink (%d logins)", p.Logins)
	case p.LastSeen:
		p.LastSeen = false
		if a := attached(p); a != "" {
			return a + " (last seen)"
		}
	case p.Host != "":
		_, h, _ := strings.Cut(p.Host, "/")
		return h
	case p.Array != "":
		return strings.TrimSpace(arrayName(p.Array) + " " + p.ArrayPort)
	case strings.HasPrefix(p.WWPN, "50:00:09:7"):
		return "PowerMax front-end port"
	case topology.ArrayWWPN(p.WWPN):
		return "array front-end port " + p.WWPN
	case p.WWPN != "":
		return "unknown device " + p.WWPN
	}
	return ""
}

func (s *Server) loadFabric(ctx context.Context, t *topology.Snapshot) (*FabricHealth, error) {
	ports, err := t.FabricPorts(ctx)
	if err != nil {
		return nil, err
	}
	sym, err := t.Symmetry(ctx)
	if err != nil {
		return nil, err
	}
	ex, counts, err := t.IssuesOf(ctx, 20, "zone_member_offline", "hba_not_zoned", "zone_member_unresolved", "hba_not_logged_in", "hba_login_unknown")
	if err != nil {
		return nil, err
	}
	h := &FabricHealth{Symmetry: sym, Maps: map[string][]PortCell{}, Hygiene: counts, Examples: ex, PortsSeen: len(ports) - portChannels(ports), Metrics: s.Metrics != nil}

	var util, crc, up, upNow, wasUp, txw, flaps, downs, credit map[string]float64
	if s.Metrics != nil {
		key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
		try := func(q string) map[string]float64 {
			v, err := s.instant(ctx, q, key)
			if err != nil {
				h.Errors = append(h.Errors, err.Error())
			}
			return v
		}
		util = try("max by (instance, port) (avg_over_time(sanset_mds_port_utilization_ratio[15m]))")
		crc = try("max by (instance, port) (" + counterInc("sanset_mds_port_crc_errors_total", "", "1h") + ")")
		up = try("min by (instance, port) (min_over_time(sanset_mds_port_up[15m]))")
		upNow = try("min by (instance, port) (last_over_time(sanset_mds_port_up[15m]))")
		// An empty port reports "down" too: only a link that was up in the last day went down.
		wasUp = try("max by (instance, port) (max_over_time(sanset_mds_port_up[1d]))")
		// The same 15-minute window as the congestion page, so the two agree.
		txw = try("max by (instance, port) (" + counterInc("sanset_mds_port_txwait_total", "", "15m") + ")")
		credit = try("max by (instance, port) (" + counterInc("sanset_mds_port_credit_loss_total", "", "1h") + ")")
		flaps = try(fmt.Sprintf(flapChangesQ, ""))
		downs = try(fmt.Sprintf(flapDownQ, "", ""))
	}
	th := lim()
	sides := map[string]*FabricSide{} // letter, or letter + "\x00" + fabric id when a letter is several fabrics
	h.swSite = t.SiteMap(ctx, topology.SiteSwitch)
	grp := sym.Groups
	perLetter := map[string]int{}
	if grp != nil {
		for id := range grp.Zones {
			perLetter[grp.Letter[id]]++
		}
	}
	// sideKey is the row a port counts in: its letter, or its own fabric when
	// the letter is more than one (grp.ID of the switch's site).
	sideKey := func(sw, letter string) string {
		if grp != nil && perLetter[letter] > 1 {
			if id, ok := grp.ID[letter]; ok && h.swSite[sw] == "" {
				return letter + "\x00" + id
			}
			if id, ok := grp.ID[h.swSite[sw]+"/"+letter]; ok {
				return letter + "\x00" + id
			}
		}
		return letter
	}
	siteSides := map[string]*FabricSide{} // site + "\x00" + fabric
	for _, p := range ports {
		pchan := topology.IsPortChannel(p.Port)
		sk := sideKey(p.Switch, p.Fabric)
		sd := sides[sk]
		if sd == nil {
			sd = &FabricSide{Fabric: p.Fabric}
			if id, ok := strings.CutPrefix(sk, p.Fabric+"\x00"); ok && grp != nil {
				sd.Site = strings.Join(grp.Sites[id], " + ")
				sd.Zones = grp.Zones[id]
			}
			sides[sk] = sd
		}
		var ss *FabricSide
		if site := h.swSite[p.Switch]; site != "" {
			if ss = siteSides[site+"\x00"+p.Fabric]; ss == nil {
				ss = &FabricSide{Fabric: p.Fabric}
				siteSides[site+"\x00"+p.Fabric] = ss
			}
		}
		for _, x := range []*FabricSide{sd, ss} {
			if x == nil {
				continue
			}
			if len(x.Switches) == 0 || x.Switches[len(x.Switches)-1] != p.Switch {
				x.Switches = append(x.Switches, p.Switch)
			}
			if !pchan {
				x.Ports++ // a port-channel bundles ports, it is not one more
			}
			x.Logins += p.Logins
		}
		k := p.Switch + "/" + p.Port
		used := portUsed(p)
		pp := ProblemPort{Switch: p.Switch, Fabric: p.Fabric, Port: p.Port, WWPN: p.WWPN, Host: p.Host, Attached: attached(p),
			Array: p.Array, ArrayPort: p.ArrayPort, Util: ptr(util, k), CRC: ptr(crc, k), CreditLoss: ptr(credit, k)}
		if v, ok := txw[k]; ok {
			pct := ticksPct(v) // TxWait ticks are 2.5 µs, over 15 minutes
			pp.TxWaitPct = &pct
		}
		// Down: the switch metric says a link that was up today is down, or the
		// port is down with logins on record. Empty ports are down all the time.
		mdown, bounced := linkDown(up, upNow, wasUp, k, used)
		if mdown {
			// Busy and waiting are 15-minute averages: on a link down now
			// they are from before it went down.
			pp.Util, pp.TxWaitPct = nil, nil
		}
		classifyPort(&pp, p, mdown, th)
		switch {
		case flaps[k] > flapChanges:
			pp.State, pp.DownPolls = portFlap, int(downs[k])
			pp.Cause = flapText(pp.DownPolls)
		case bounced:
			pp.State, pp.DownPolls = portFlap, int(downs[k])
			pp.Cause = fmt.Sprintf("Bounced: down %d of last %d polls, up now", pp.DownPolls, flapPolls)
		}
		if s.gameBlind && pp.Cause != "" { // a practice server: its own cache
			pp.State, pp.Cause = blindPortState(pp.State, pp.Cause)
		}
		for _, x := range []*FabricSide{sd, ss} {
			if x == nil {
				continue
			}
			if used && !pchan {
				x.PortsUsed++
			}
			if pp.Cause != "" {
				x.Problems++
			}
		}
		st := pp.State
		h.Maps[p.Switch] = append(h.Maps[p.Switch], PortCell{Port: p.Port, State: st})
		if pp.Cause != "" {
			h.Problems = append(h.Problems, pp)
		}
	}
	rank := map[string]int{portFlap: 0, portDown: 1, portErrors: 2, portLook: 2, portDrain: 3, portBusy: 4, portNoZone: 5}
	val := func(p *float64) float64 {
		if p == nil {
			return 0
		}
		return *p
	}
	sort.SliceStable(h.Problems, func(i, j int) bool {
		a, b := h.Problems[i], h.Problems[j]
		if rank[a.State] != rank[b.State] {
			return rank[a.State] < rank[b.State]
		}
		// Same state: more errors, then more time waiting on credits, then busier.
		if val(a.CRC) != val(b.CRC) {
			return val(a.CRC) > val(b.CRC)
		}
		if val(a.TxWaitPct) != val(b.TxWaitPct) {
			return val(a.TxWaitPct) > val(b.TxWaitPct)
		}
		return val(a.Util) > val(b.Util)
	})
	h.MapCounts = make(map[string]map[string]int, len(h.Maps))
	for sw, cells := range h.Maps {
		sort.Slice(cells, func(i, j int) bool { return portLess(cells[i].Port, cells[j].Port) })
		n := map[string]int{}
		for _, c := range cells {
			n[c.State]++
		}
		h.MapCounts[sw] = n
	}
	for _, f := range []string{"A", "B"} {
		if sd := sides[f]; sd != nil {
			sd.Zones = sym.Zones[f]
			h.Sides = append(h.Sides, *sd)
		}
		var multi []string
		for k := range sides {
			if strings.HasPrefix(k, f+"\x00") {
				multi = append(multi, k)
			}
		}
		sort.Strings(multi)
		for _, k := range multi {
			h.Sides = append(h.Sides, *sides[k])
		}
	}
	h.siteSides = map[string][]FabricSide{}
	for _, site := range t.SiteNames(ctx) {
		for _, f := range []string{"A", "B"} {
			if ss := siteSides[site+"\x00"+f]; ss != nil {
				ss.Zones = sym.SiteZones[site+"/"+f]
				h.siteSides[site] = append(h.siteSides[site], *ss)
			}
		}
	}
	h.Errors = uniq(h.Errors)
	return h, nil
}

// linkDown reads the switch's up/down metric for port k: down is a link
// down at the last poll that was up today or has logins (an empty port is
// down all the time); bounced is a link up now that was down in the last
// 15 minutes. up is the 15-minute minimum, upNow the last poll.
func linkDown(up, upNow, wasUp map[string]float64, k string, used bool) (down, bounced bool) {
	cabled := used || wasUp[k] > 0
	if !cabled {
		return false, false
	}
	now, okNow := upNow[k]
	if !okNow { // older store or no last value: the 15-minute minimum
		v, ok := up[k]
		return ok && v == 0, false
	}
	if now == 0 {
		return true, false
	}
	v, ok := up[k]
	return false, ok && v == 0
}

// classifyPort sets pp's State and Cause from its numbers (pp.CRC, Util,
// TxWaitPct), the inventory port p and mdown (the switch metric says the link
// is down). Busy and slow-drain limits come from the Settings screen
// (api.thresholds, in percent there).
func classifyPort(pp *ProblemPort, p topology.FabricPort, mdown bool, th *config.Thresholds) {
	pp.State, pp.Cause = fabricPortState(p, *pp, mdown, th.TxWaitWarn, th.PortWarn/100, th.PortBad/100)
}

// fabricPortState is a port's state and cause on the fabric page. TxWait is
// read with the congestion page's rule (txWaitCause): waiting on a link at or
// over utilWarn is a busy link, not slow drain. Pure, for tests.
func fabricPortState(p topology.FabricPort, pp ProblemPort, mdown bool, txWarn, utilWarn, utilBad float64) (string, string) {
	used := portUsed(p)
	util := -1.0
	if pp.Util != nil {
		util = *pp.Util
	}
	switch {
	case mdown || (strings.EqualFold(p.State, "down") && used):
		return portDown, "Link down"
	case !used:
		return portUnused, ""
	case pp.CRC != nil && *pp.CRC > 0:
		if *pp.CRC <= 100 {
			return portErrors, "Rising CRC, check SFP"
		}
		return portErrors, "Bad cable or SFP"
	case pp.CreditLoss != nil && *pp.CreditLoss > 0:
		// Before TxWait: a link that loses credits (R_RDYs dropped by a bad
		// SFP or cable) waits on them too, and is not a slow device.
		return portErrors, "Credit loss: check the SFP and cable at both ends"
	case pp.TxWaitPct != nil && *pp.TxWaitPct >= txWarn:
		if txWaitCause(util, utilWarn) == "over-utilization" {
			return portBusy, "Busy link: frames wait on a link over the busy threshold"
		}
		return portDrain, "Slow drain: the device takes its frames too slowly"
	case util >= utilBad:
		return portBusy, "Port saturated"
	case p.WWPN != "" && !p.Zoned && !p.FIUplink && portKind(p) != topology.KindFI:
		return portNoZone, "Logged in, not zoned"
	}
	return portOK, ""
}

// portLess orders fc1/2 before fc1/10: by module, then port number.
func portLess(a, b string) bool {
	am, ap := portNum(a)
	bm, bp := portNum(b)
	if am != bm {
		return am < bm
	}
	if ap != bp {
		return ap < bp
	}
	return a < b
}

func portNum(p string) (int, int) {
	p = strings.TrimLeft(p, "abcdefghijklmnopqrstuvwxyz")
	m, n, _ := strings.Cut(p, "/")
	mi, _ := strconv.Atoi(m)
	ni, _ := strconv.Atoi(n)
	return mi, ni
}

// portUsed: something is logged in, or the port is a link to another switch
// (an ISL or an NPV MDS's core uplink carries traffic with no login of its own).
func portUsed(p topology.FabricPort) bool {
	if p.Logins > 0 {
		return true
	}
	k := portKind(p)
	return k == topology.KindISL || k == topology.KindCore
}

// portChannels counts the port-channel rows in a port list: they are not physical ports.
func portChannels(ports []topology.FabricPort) (n int) {
	for _, p := range ports {
		if topology.IsPortChannel(p.Port) {
			n++
		}
	}
	return n
}

// blindPortState is a problem port's state in a detective game day: what is
// plainly seen stays (down, flapping, not zoned); errors, slow drain and a
// busy link become one neutral "look" with no cause, so the port map shows
// where to look and the numbers say what it is.
func blindPortState(state, cause string) (string, string) {
	switch state {
	case portDown, portFlap, portNoZone, portOK, portUnused:
		return state, cause
	}
	return portLook, "Off its normal: read its numbers"
}
