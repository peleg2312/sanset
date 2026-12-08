package api

// Fabric map, switch hardware and inventory (docs/fabric-map.md; NDFC SAN
// Topology and Inventory screens), read-only.
//   - /api/fabric/map: every switch and ISL, joined end to end from "show
//     topology", with each ISL's load over the last 15 minutes and its CRC
//     errors and TxWait over the last hour. Four VictoriaMetrics queries
//     for every port at once, cached a minute.
//   - /api/fabric/{switch}/hardware: one switch's chassis, modules, fans,
//     power, temperatures, licences and VSANs.
//   - /api/fabric/inventory: every switch's model, serial, release, port
//     usage, hardware faults and licences ending soon.

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/sources/mds"
	"github.com/peleg2312/sanset/internal/topology"
)

// txWaitTick is one TxWait count: 2.5 µs without transmit credits.
const txWaitTick = 2.5e-6

// MapLinkLive is an ISL with its load.
type MapLinkLive struct {
	topology.MapLink
	ASite, BSite, Fabric string
	RxBps, TxBps         float64 // the A end, average of the last 15 minutes
	Util                 float64 // busier end and direction, 0..1, last 15 minutes
	UtilPeak             float64 // highest 5-minute utilization in the last hour
	CRC                  float64 // CRC errors on either end, last hour
	TxWaitPct            float64 // worst end, % of the last hour without transmit credits
	Level                string  // ok | warn | bad | down
	Why                  string  // one line when not ok
}

// FabricMapResp is the map answer.
type FabricMapResp struct {
	Known     bool
	Switches  []topology.MapSwitch
	Links     []MapLinkLive
	Unmatched []topology.MapISL
	Metrics   bool // load numbers present
	UtilWarn  float64
	UtilBad   float64
	Errors    []string `json:",omitempty"`
	At        time.Time
}

type islLive struct {
	rx, tx, util, peak, crc, txwait map[string]float64
	errs                            []string
}

func (s *Server) loadISLLive(ctx context.Context) (*islLive, error) {
	key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
	by := "max by (instance, port) "
	qs := []string{
		by + "(avg_over_time(sanset_mds_port_rx_bytes_per_second[15m]))",
		by + "(avg_over_time(sanset_mds_port_tx_bytes_per_second[15m]))",
		by + "(avg_over_time(sanset_mds_port_utilization_ratio[15m]))",
		by + "(max_over_time(sanset_mds_port_utilization_ratio[1h]))",
		by + "(" + counterInc("sanset_mds_port_crc_errors_total", "", "1h") + ")",
		by + "(" + counterInc("sanset_mds_port_txwait_total", "", "1h") + ")",
	}
	names := []string{"rx", "tx", "utilization", "utilization peak", "CRC errors", "TxWait"}
	vals := make([]map[string]float64, len(qs))
	errs := make([]error, len(qs))
	fns := make([]func(), len(qs))
	for i, q := range qs {
		fns[i] = func() { vals[i], errs[i] = s.instant(ctx, q, key) }
	}
	parallel(fns...)
	out := &islLive{rx: vals[0], tx: vals[1], util: vals[2], peak: vals[3], crc: vals[4], txwait: vals[5]}
	failed := 0
	for i, err := range errs {
		if err != nil {
			failed++
			out.errs = append(out.errs, names[i]+": "+err.Error())
		}
	}
	if failed == len(qs) {
		return nil, errs[0]
	}
	return out, nil
}

func (s *Server) fabricMap(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	site, err := siteParam(w, r, t)
	if err != nil {
		return nil, err
	}
	m, err := t.FabricMap(r.Context())
	if err != nil {
		return nil, err
	}
	uw, ub := lim().PortWarn/100, lim().PortBad/100
	out := &FabricMapResp{Known: m.Known, Switches: []topology.MapSwitch{}, Links: []MapLinkLive{}, Unmatched: []topology.MapISL{},
		UtilWarn: uw, UtilBad: ub, At: time.Now().UTC()}
	siteOf := map[string]string{}
	fabOf := map[string]string{}
	for _, x := range m.Switches {
		siteOf[x.Name], fabOf[x.Name] = x.Site, x.Fabric
		if site == "" || x.Site == site {
			out.Switches = append(out.Switches, x)
		}
	}
	var live *islLive
	if s.Metrics != nil {
		live, err = s.islCache.get("isl", func() (*islLive, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return s.loadISLLive(ctx)
		})
		if err != nil {
			out.Errors = append(out.Errors, err.Error())
			live = nil
		} else {
			out.Errors = append(out.Errors, live.errs...)
			out.Metrics = true
		}
	}
	for _, l := range m.Links {
		if site != "" && siteOf[l.A] != site && siteOf[l.B] != site {
			continue
		}
		x := MapLinkLive{MapLink: l, ASite: siteOf[l.A], BSite: siteOf[l.B], Fabric: fabOf[l.A]}
		a, b := l.A+"/"+l.APort, l.B+"/"+l.BPort
		if live != nil {
			x.RxBps, x.TxBps = live.rx[a], live.tx[a]
			if x.RxBps == 0 && x.TxBps == 0 { // the A end not read: the B end's mirror
				x.RxBps, x.TxBps = live.tx[b], live.rx[b]
			}
			x.Util = max(live.util[a], live.util[b])
			x.UtilPeak = max(live.peak[a], live.peak[b], x.Util)
			x.CRC = live.crc[a] + live.crc[b]
			x.TxWaitPct = max(live.txwait[a], live.txwait[b]) * txWaitTick / 3600 * 100
		}
		x.Level, x.Why = linkLevel(x, uw, ub)
		out.Links = append(out.Links, x)
	}
	for _, u := range m.Unmatched {
		if site == "" || siteOf[u.Switch] == site {
			out.Unmatched = append(out.Unmatched, u)
		}
	}
	return out, nil
}

// linkLevel judges one ISL: down, a member down, busy, errors, waiting for credits.
func linkLevel(x MapLinkLive, warn, bad float64) (string, string) {
	up := func(s string) bool {
		s = strings.ToLower(s)
		return s == "" || strings.HasPrefix(s, "up") || s == "trunking"
	}
	switch {
	case !up(x.State) || (x.BState != "" && !up(x.BState)):
		return "down", "link down"
	case x.Members > 0 && x.MembersUp == 0:
		return "down", "every member down"
	case x.Util >= bad:
		return "bad", "busy " + pct0(x.Util)
	case x.Members > 0 && x.MembersUp < x.Members:
		return "warn", strings.TrimSpace(itoa(x.Members-x.MembersUp) + " of " + itoa(x.Members) + " members down")
	case x.TxWaitPct >= 1:
		return "warn", "waits for credits " + pct1(x.TxWaitPct/100)
	case x.CRC >= 10:
		return "warn", itoa(int(x.CRC)) + " CRC errors in the last hour"
	case x.Util >= warn:
		return "warn", "busy " + pct0(x.Util)
	case x.OneSided:
		return "warn", "only one end lists this link"
	}
	return "ok", ""
}

func itoa(n int) string { return strconv.Itoa(n) }

func pct0(v float64) string { return strconv.Itoa(int(math.Round(v*100))) + "%" }
func pct1(v float64) string { return strconv.FormatFloat(v*100, 'f', 1, 64) + "%" }

// HardwareResp is one switch's hardware page.
type HardwareResp struct {
	topology.MapSwitch
	HW       *mds.Hardware
	Licences []LicenceRow
	Ports    PortUsage
}

// LicenceRow is a licence with its days left.
type LicenceRow struct {
	mds.License
	Switch   string
	DaysLeft int  // -1 when it never ends or the date is unread
	Ends     bool // has an end date
}

// PortUsage is NDFC's port usage: how many ports are used, free and licensed.
type PortUsage struct {
	Total, Up, Free, ISL, Licensed int
	BySpeed                        map[string]int // up ports per speed
}

var licenceDate = []string{"2006-Jan-02", "2006-01-02", "02-Jan-2006", "Jan 02 2006", "2006/01/02", "01/02/2006", time.RFC3339}

func licenceRows(sw string, ls []mds.License, now time.Time) []LicenceRow {
	var out []LicenceRow
	for _, l := range ls {
		r := LicenceRow{License: l, Switch: sw, DaysLeft: -1}
		e := strings.TrimSpace(l.Expiry)
		if e != "" && e != "-" && !strings.EqualFold(e, "never") && !strings.EqualFold(e, "permanent") {
			for _, f := range licenceDate {
				if d, err := time.Parse(f, e); err == nil {
					r.Ends, r.DaysLeft = true, int(d.Sub(now).Hours()/24)
					if r.DaysLeft < 0 {
						r.DaysLeft = 0
					}
					break
				}
			}
		}
		out = append(out, r)
	}
	return out
}

// portUsageAll counts fc ports per switch: used, free, ISL, by speed. Once per snapshot.
func (s *Server) portUsageAll(t *topology.Snapshot) (map[string]PortUsage, error) {
	v, err := s.pageCache.get(t, "fabric-port-usage", func() (any, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		ports, err := t.FabricPorts(ctx)
		if err != nil {
			return nil, err
		}
		ex, err := t.PortExtras(ctx)
		if err != nil {
			return nil, err
		}
		out := map[string]PortUsage{}
		for _, p := range ports {
			if !strings.HasPrefix(strings.ToLower(p.Port), "fc") {
				continue
			}
			u := out[p.Switch]
			if u.BySpeed == nil {
				u.BySpeed = map[string]int{}
			}
			u.Total++
			st := strings.ToLower(p.State)
			if strings.HasPrefix(st, "up") || st == "trunking" {
				u.Up++
				if sp := ex[p.Switch+"/"+p.Port].Speed; sp != "" {
					u.BySpeed[sp]++
				}
				if m := strings.ToUpper(p.Mode); m == "E" || m == "TE" {
					u.ISL++
				}
			} else if p.Logins == 0 {
				u.Free++
			}
			out[p.Switch] = u
		}
		return out, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(map[string]PortUsage), nil
}

func (s *Server) portUsage(t *topology.Snapshot, sw string, hw *mds.Hardware) (PortUsage, error) {
	all, err := s.portUsageAll(t)
	if err != nil {
		return PortUsage{}, err
	}
	u := all[sw]
	by := map[string]int{}
	for k, v := range u.BySpeed {
		by[k] = v
	}
	u.BySpeed = by
	if hw != nil {
		for _, l := range hw.Licenses {
			if strings.Contains(strings.ToUpper(l.Feature), "PORT_ACTIVATION") && l.Count > 0 {
				u.Licensed = l.Count
			}
		}
	}
	return u, nil
}

func (s *Server) switchHardware(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	name := r.PathValue("switch")
	m, err := t.SwitchHardware(r.Context(), name)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, httpErr{http.StatusNotFound, errors.New("no switch " + name)}
	}
	out := &HardwareResp{MapSwitch: *m, HW: m.HW}
	if m.HW != nil {
		out.Licences = licenceRows(name, m.HW.Licenses, time.Now())
	}
	out.Ports, err = s.portUsage(t, name, m.HW)
	return out, err
}

// InventoryRow is one switch on the Inventory page.
type InventoryRow struct {
	topology.MapSwitch
	Ports      PortUsage
	Modules    int
	Faults     []string // fans, power, temperatures not ok
	LicenceEnd *LicenceRow
}

// InventoryResp is every switch with its hardware summary.
type InventoryResp struct {
	Rows     []InventoryRow
	Licences []LicenceRow // ending within 90 days, soonest first
	Models   map[string]int
	Releases map[string]int
	Ports    PortUsage // all switches
	HWRead   int       // switches with a hardware read
}

func (s *Server) fabricInventory(w http.ResponseWriter, r *http.Request, t *topology.Snapshot) (any, error) {
	site, err := siteParam(w, r, t)
	if err != nil {
		return nil, err
	}
	m, err := t.FabricMap(r.Context())
	if err != nil {
		return nil, err
	}
	out := &InventoryResp{Rows: []InventoryRow{}, Licences: []LicenceRow{}, Models: map[string]int{}, Releases: map[string]int{}, Ports: PortUsage{BySpeed: map[string]int{}}}
	now := time.Now()
	for _, x := range m.Switches {
		if site != "" && x.Site != site {
			continue
		}
		row := InventoryRow{MapSwitch: x}
		row.Ports, err = s.portUsage(t, x.Name, x.HW)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		out.Ports.Total += row.Ports.Total
		out.Ports.Up += row.Ports.Up
		out.Ports.Free += row.Ports.Free
		out.Ports.ISL += row.Ports.ISL
		out.Ports.Licensed += row.Ports.Licensed
		for k, v := range row.Ports.BySpeed {
			out.Ports.BySpeed[k] += v
		}
		if x.Model != "" {
			out.Models[x.Model]++
		}
		if x.Version != "" {
			out.Releases[x.Version]++
		}
		if h := x.HW; h != nil {
			out.HWRead++
			for _, it := range h.Items {
				if strings.HasPrefix(strings.ToLower(it.Name), "slot") {
					row.Modules++
				}
			}
			for _, f := range h.Fans {
				if !f.OK {
					row.Faults = append(row.Faults, f.Name+" "+strings.ToLower(f.Status))
				}
			}
			for _, p := range h.Power {
				if !p.OK {
					row.Faults = append(row.Faults, p.Name+" "+strings.ToLower(p.Status))
				}
			}
			for _, t := range h.Temps {
				if t.Minor > 0 && t.Celsius >= t.Minor {
					row.Faults = append(row.Faults, "module "+t.Module+" "+t.Sensor+" hot")
				}
			}
			for _, l := range licenceRows(x.Name, h.Licenses, now) {
				if l.Ends && l.Installed && l.DaysLeft <= 90 {
					l := l
					out.Licences = append(out.Licences, l)
					if row.LicenceEnd == nil || l.DaysLeft < row.LicenceEnd.DaysLeft {
						row.LicenceEnd = &l
					}
				}
			}
		}
		out.Rows = append(out.Rows, row)
	}
	sort.Slice(out.Licences, func(i, j int) bool { return out.Licences[i].DaysLeft < out.Licences[j].DaysLeft })
	return out, nil
}
