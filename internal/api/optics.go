package api

// SFP optics (docs/optics.md): each switch port's transceiver readings from
// the hourly "show interface transceiver details", against the optic's own
// low warning and alarm levels and against its own 7-day normal. A falling
// Rx power is the usual early sign of a dirty or damaged fibre or a failing
// optic, and it comes before the CRC errors that slow the link down.

import (
	"context"
	"errors"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/topology"
)

// OpticPort is one port's optic.
type OpticPort struct {
	Switch, Fabric, Port string
	Kind, Attached       string
	Host                 string  // vc/host for a host link
	State                string  // bad | weak | dropping | ok
	Text                 string  // one line for people
	RxDBm, TxDBm         float64 // now
	RxNormal             float64 // 7-day median
	RxDrop               float64 // dB below the normal (positive = weaker)
	RxMargin             float64 // dB above the optic's low warning level (negative = below it)
	RxWarnLo, RxAlarmLo  float64 // the optic's own levels; 0 = not reported
	TxWarnLo, TxAlarmLo  float64
	TempC                float64
	CRC24h               float64 // CRC errors in the last 24 h
	// Array and ArrayPort: the array front-end port on an array link
	// (PowerMax serial or NetApp cluster, and its port), for a link.
	Array     string `json:",omitempty"`
	ArrayPort string `json:",omitempty"`
}

// OpticSwitch sums one switch's optics, so the Optics page shows every switch
// (healthy ones included) without sending thousands of "ok" rows.
type OpticSwitch struct {
	Name, Fabric               string
	Total, Bad, Weak, Dropping int
	MinMargin                  float64 // lowest Rx margin to the warning level, dB
	HasMargin                  bool    // false: no optic reports a warning level
	CRC24h                     float64 // CRC errors on its optic ports, last 24 h
}

type opticsResp struct {
	Ports                      []OpticPort   // problems first; "ok" ports only with all=1
	Switches                   []OpticSwitch // by name; only on the estate view (no switch=)
	Bad, Weak, Dropping, Total int
	DropDB                     float64
	Errors                     []string
	At                         time.Time
}

func (s *Server) optics(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	t, err := s.Snaps.Get()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	sha, _ := s.Snaps.Info()
	v, err := s.opticsCache.get(sha, func() (*opticsResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return s.loadOptics(ctx, t)
	})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	q := r.URL.Query()
	site, err := siteParam(w, r, t)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	out := opticsView(v, q.Get("all") == "1", q.Get("switch"))
	if site != "" {
		out = opticsAtSite(out, t.SiteMap(r.Context(), topology.SiteSwitch), site)
	}
	writeJSON(w, out)
}

// opticsAtSite keeps the switches at site and counts only theirs (Home with a
// site picked said "36 weak optics" for every site). Ports holds only those
// that need a look unless all=1, so the counts come from Switches when the
// estate view has them, else from the ports listed.
func opticsAtSite(v *opticsResp, swSite map[string]string, site string) *opticsResp {
	c := *v
	c.Ports, c.Switches = []OpticPort{}, nil
	for _, p := range v.Ports {
		if swSite[p.Switch] == site {
			c.Ports = append(c.Ports, p)
		}
	}
	if v.Switches == nil {
		return &c
	}
	c.Bad, c.Weak, c.Dropping, c.Total = 0, 0, 0, 0
	for _, x := range v.Switches {
		if swSite[x.Name] != site {
			continue
		}
		c.Switches = append(c.Switches, x)
		c.Bad += x.Bad
		c.Weak += x.Weak
		c.Dropping += x.Dropping
		c.Total += x.Total
	}
	return &c
}

// opticsView filters the cached answer: without all only the optics that need
// a look; with switch only that switch's optics, and the counts are then that
// switch's (the switch page's Optics tab). The cache is shared, never changed.
func opticsView(v *opticsResp, all bool, sw string) *opticsResp {
	if all && sw == "" {
		return v
	}
	c := *v
	c.Ports = []OpticPort{}
	if sw != "" {
		c.Bad, c.Weak, c.Dropping, c.Total = 0, 0, 0, 0
		c.Switches = nil
	}
	for _, p := range v.Ports {
		if sw != "" {
			if p.Switch != sw {
				continue
			}
			c.Total++
			switch p.State {
			case "bad":
				c.Bad++
			case "weak":
				c.Weak++
			case "dropping":
				c.Dropping++
			}
		}
		if all || p.State != "ok" {
			c.Ports = append(c.Ports, p)
		}
	}
	return &c
}

// opticReadings is what the rules read per "switch/port".
type opticReadings struct {
	rx, tx, temp, rxNorm, rxWarn, rxAlarm, txWarn, txAlarm, crc map[string]float64
}

func (s *Server) loadOptics(ctx context.Context, t *topology.Snapshot) (*opticsResp, error) {
	ports, err := t.FabricPorts(ctx)
	if err != nil {
		return nil, err
	}
	key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
	// Readings are hourly state series: the last one in two hours is "now".
	last := func(m string) string { return "max by (instance, port) (last_over_time(" + m + "[2h]))" }
	var o opticReadings
	var e [9]error
	parallel(
		func() { o.rx, e[0] = s.instant(ctx, last("sanset_mds_sfp_rx_power_dbm"), key) },
		func() { o.tx, e[1] = s.instant(ctx, last("sanset_mds_sfp_tx_power_dbm"), key) },
		func() { o.temp, e[2] = s.instant(ctx, last("sanset_mds_sfp_temperature_celsius"), key) },
		func() {
			o.rxNorm, e[3] = s.instant(ctx, "max by (instance, port) (quantile_over_time(0.5, sanset_mds_sfp_rx_power_dbm[7d]))", key)
		},
		func() { o.rxWarn, e[4] = s.instant(ctx, last("sanset_mds_sfp_rx_power_warn_low_dbm"), key) },
		func() { o.rxAlarm, e[5] = s.instant(ctx, last("sanset_mds_sfp_rx_power_alarm_low_dbm"), key) },
		func() { o.txWarn, e[6] = s.instant(ctx, last("sanset_mds_sfp_tx_power_warn_low_dbm"), key) },
		func() { o.txAlarm, e[7] = s.instant(ctx, last("sanset_mds_sfp_tx_power_alarm_low_dbm"), key) },
		func() {
			o.crc, e[8] = s.instant(ctx, "max by (instance, port) ("+counterInc("sanset_mds_port_crc_errors_total", "", "24h")+")", key)
		},
	)
	out := classifyOptics(ports, o, config.OpticDropDB)
	for i, err := range e {
		if err != nil {
			out.Errors = append(out.Errors, []string{"Rx power", "Tx power", "temperature", "Rx 7-day normal", "Rx warning level",
				"Rx alarm level", "Tx warning level", "Tx alarm level", "CRC errors"}[i]+": "+err.Error())
		}
	}
	return out, nil
}

// classifyOptics sorts the optics into bad, weak, dropping and ok. Pure, for tests.
func classifyOptics(ports []topology.FabricPort, o opticReadings, dropDB float64) *opticsResp {
	out := &opticsResp{Ports: []OpticPort{}, DropDB: dropDB, At: time.Now().UTC()}
	for _, p := range ports {
		k := p.Switch + "/" + p.Port
		rx, okRx := o.rx[k]
		tx, okTx := o.tx[k]
		if !okRx && !okTx {
			continue // no optic, or no monitoring on it
		}
		kind := portKind(p)
		op := OpticPort{Switch: p.Switch, Fabric: p.Fabric, Port: p.Port, Kind: kind, Attached: attachedName(p, kind), Host: p.Host,
			Array: arrayOf(p, kind), ArrayPort: arrayPortOf(p, kind),
			RxDBm: round2(rx), TxDBm: round2(tx), TempC: round2(o.temp[k]), CRC24h: math.Round(o.crc[k]),
			RxWarnLo: o.rxWarn[k], RxAlarmLo: o.rxAlarm[k], TxWarnLo: o.txWarn[k], TxAlarmLo: o.txAlarm[k]}
		if n, ok := o.rxNorm[k]; ok && okRx {
			op.RxNormal, op.RxDrop = round2(n), round2(n-rx)
		}
		_, hasRxW := o.rxWarn[k]
		_, hasRxA := o.rxAlarm[k]
		_, hasTxW := o.txWarn[k]
		_, hasTxA := o.txAlarm[k]
		if okRx && hasRxW {
			op.RxMargin = round2(rx - op.RxWarnLo)
		}
		crc := ""
		if op.CRC24h > 0 {
			crc = " The link already has CRC errors."
		}
		// A port that is down: a shut port turns its laser off, so its Tx
		// (and the far end's light) reads at the floor (-40 dBm) with
		// nothing wrong. A down port that never carried a login is a spare
		// with an optic in it: not judged. One that had a login keeps the Rx
		// checks (a dead fibre takes the link down) but not the Tx ones.
		down := opticPortDown(p.State)
		if down && p.Logins == 0 && !p.LastSeen && p.WWPN == "" {
			okRx, okTx = false, false
			op.Text = opticUnusedText
		} else if down {
			okTx = false
		}
		switch {
		case okRx && hasRxA && rx <= op.RxAlarmLo:
			op.State, op.Text = "bad", "Rx power is below the optic's alarm level: the link is failing or down. Clean or replace the fibre, then the optic."
		case okTx && hasTxA && tx <= op.TxAlarmLo:
			op.State, op.Text = "bad", "Tx power is below the optic's alarm level: the switch's optic is failing. Replace it."
		case okRx && hasRxW && rx <= op.RxWarnLo:
			op.State, op.Text = "weak", "Rx power is below the optic's warning level: the light arriving is too weak, so bits get lost."+crc+" Check the fibre and the far-end optic."
		case okTx && hasTxW && tx <= op.TxWarnLo:
			op.State, op.Text = "weak", "Tx power is below the optic's warning level: the switch's optic is wearing out."+crc
		case okRx && op.RxDrop >= dropDB:
			op.State, op.Text = "dropping", "Rx power fell well below its 7-day normal, still above the warning level. A fibre or optic is starting to fail."+crc
		default:
			op.State = "ok"
		}
		out.Total++
		switch op.State {
		case "bad":
			out.Bad++
		case "weak":
			out.Weak++
		case "dropping":
			out.Dropping++
		}
		out.Ports = append(out.Ports, op)
	}
	out.Switches = opticSwitches(out.Ports)
	rank := map[string]int{"bad": 0, "weak": 1, "dropping": 2, "ok": 3}
	sort.SliceStable(out.Ports, func(i, j int) bool {
		a, b := out.Ports[i], out.Ports[j]
		if rank[a.State] != rank[b.State] {
			return rank[a.State] < rank[b.State]
		}
		if a.RxDrop != b.RxDrop {
			return a.RxDrop > b.RxDrop
		}
		return a.Switch+"/"+a.Port < b.Switch+"/"+b.Port
	})
	return out
}

// opticSwitches sums the optics per switch, sorted by name.
func opticSwitches(ports []OpticPort) []OpticSwitch {
	by := map[string]*OpticSwitch{}
	for _, p := range ports {
		s := by[p.Switch]
		if s == nil {
			s = &OpticSwitch{Name: p.Switch, Fabric: p.Fabric}
			by[p.Switch] = s
		}
		s.Total++
		switch p.State {
		case "bad":
			s.Bad++
		case "weak":
			s.Weak++
		case "dropping":
			s.Dropping++
		}
		if p.RxWarnLo != 0 && (!s.HasMargin || p.RxMargin < s.MinMargin) {
			s.MinMargin, s.HasMargin = p.RxMargin, true
		}
		s.CRC24h += p.CRC24h
	}
	out := make([]OpticSwitch, 0, len(by))
	for _, s := range by {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// opticUnusedText marks a down port that never had a login (a spare with an optic in it).
const opticUnusedText = "Port down and unused: its light is not judged."

// opticPortDown: the inventory says the port does not pass traffic
// ("down", "sfpAbsent", "errDisabled", ...). Unknown (empty) is not down.
func opticPortDown(state string) bool {
	s := strings.ToLower(strings.TrimSpace(state))
	return s != "" && s != "up" && s != "trunking"
}
