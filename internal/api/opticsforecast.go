package api

// Optics forecast (docs/optics.md, Forecast): which optics are getting worse
// and when they will cross their own levels, and which ports' errors grow
// week over week. Everything comes from series SANset already stores (the
// hourly transceiver readings and the 5-minute port counters): no switch call.
//
// Per port a Theil-Sen line (the median of the slopes between every pair of
// points) goes through 12-hour medians of the last 30 days, so one bad
// reading, a gap or a port that was down for a day does not bend it. A port
// is flagged only when the fall is real: the Mann-Kendall test says the trend
// is not noise, the line falls at least min_drop_db over the history, and it
// crosses the optic's warning or alarm level within horizon_days.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/topology"
)

var forecastCfg atomic.Pointer[config.OpticsForecast]

func init() {
	c := config.DefaultOpticsForecast
	forecastCfg.Store(&c)
}

// SetOpticsForecast replaces the forecast settings (api.optics_forecast) for
// every Server in this process. The cache key holds them, so a change shows
// on the next request.
func SetOpticsForecast(c config.OpticsForecast) {
	c = c.WithDefaults()
	forecastCfg.Store(&c)
}

func fcCfg() config.OpticsForecast { return *forecastCfg.Load() }

// opticFcStep is the spacing of the fitted points: 12-hour medians. The
// readings are hourly; a slow fall over weeks needs no finer grain, and 6.3k
// ports x 60 points per family stays one small answer.
const opticFcStep = 12 * time.Hour

// tempMinRise is the least rise, in °C over the history, that counts as a
// warming optic (a clean optic moves a few degrees with the room).
const tempMinRise = 3.0

// OpticTrend is one port's optic that is getting worse.
type OpticTrend struct {
	Switch, Fabric, Port string
	Kind, Attached       string
	Host                 string  `json:",omitempty"`
	Array                string  `json:",omitempty"`
	ArrayPort            string  `json:",omitempty"`
	Metric               string  // rx | tx | temp
	Now                  float64 // the line's value now (dBm or °C)
	SlopePerDay          float64 // dB or °C a day (negative: falling)
	Change               float64 // the line's change over the history
	Days                 float64 // days of history fitted
	WarnAt, AlarmAt      float64 // the optic's own levels (0 = not reported)
	// DaysToWarn, DaysToAlarm: days until the line crosses the level; nil
	// when it does not within the horizon (or the optic reports no level).
	// 0: already past it.
	DaysToWarn  *float64
	DaysToAlarm *float64
	Points      []float64 // one per day, oldest first (sparkline)
	CRC24h      float64
	Text        string
}

// PortErrTrend is one port whose error count grows week over week.
type PortErrTrend struct {
	Switch, Fabric, Port string
	Kind, Attached       string
	Host                 string    `json:",omitempty"`
	Array                string    `json:",omitempty"`
	ArrayPort            string    `json:",omitempty"`
	Counter              string    // crc | link_reset | timeout_discard
	ThisWeek, LastWeek   float64   // errors in the last 7 days, the 7 before
	Growth               float64   // ThisWeek / LastWeek; 0 when last week had none
	Daily                []float64 // errors per day, oldest first
	Text                 string
}

type opticsForecastResp struct {
	Optics   []OpticTrend   // soonest crossing first
	Errors   []PortErrTrend // fastest growth first
	Fitted   int            // ports with enough history to fit
	Settings config.OpticsForecast
	Notes    []string // readings that could not be read
	// Note: why there are no rows when SANset has too little history to
	// fit (a new install: the forecast needs MinDays of readings).
	Note        string  `json:",omitempty"`
	ErrorsNote  string  `json:",omitempty"` // the same for Errors growing (two weeks of counters)
	HistoryDays float64 // the longest optic history found, in days
	At          time.Time
}

func (s *Server) opticsForecast(w http.ResponseWriter, r *http.Request) {
	if s.Metrics == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("metrics store not configured"))
		return
	}
	t, err := s.Snaps.Get()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	site, err := siteParam(w, r, t)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	v, err := s.loadOpticsForecast(t)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	sw := r.URL.Query().Get("switch")
	if sw == "" && site == "" {
		writeJSON(w, v)
		return
	}
	var swSite map[string]string
	if site != "" {
		swSite = t.SiteMap(r.Context(), topology.SiteSwitch)
	}
	keep := func(name string) bool { return (sw == "" || name == sw) && (site == "" || swSite[name] == site) }
	c := *v
	c.Optics, c.Errors = []OpticTrend{}, []PortErrTrend{}
	for _, o := range v.Optics {
		if keep(o.Switch) {
			c.Optics = append(c.Optics, o)
		}
	}
	for _, e := range v.Errors {
		if keep(e.Switch) {
			c.Errors = append(c.Errors, e)
		}
	}
	writeJSON(w, &c)
}

// loadOpticsForecast is the cached forecast: 30 days of history change
// slowly, so it is kept an hour (the readings are hourly).
func (s *Server) loadOpticsForecast(t *topology.Snapshot) (*opticsForecastResp, error) {
	cfg := fcCfg()
	sha, _ := s.Snaps.Info()
	key := fmt.Sprintf("%s|%+v", sha, cfg)
	return s.forecastCache.getTTL(key, time.Hour, func() (*opticsForecastResp, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		op, err := s.opticsCache.get(sha, func() (*opticsResp, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return s.loadOptics(ctx, t)
		})
		if err != nil {
			return nil, err
		}
		ports, err := t.FabricPorts(ctx)
		if err != nil {
			return nil, err
		}
		return s.buildOpticsForecast(ctx, op, ports, cfg, time.Now())
	})
}

// errCounters are the port error counters whose growth is watched, with the
// word for people.
var errCounters = []struct{ metric, name, what string }{
	{"sanset_mds_port_crc_errors_total", "crc", "CRC errors"},
	{"sanset_mds_port_credit_loss_total", "link_reset", "Link resets (credit loss)"},
	{"sanset_mds_port_timeout_discards_total", "timeout_discard", "Frames dropped after a timeout"},
}

func (s *Server) buildOpticsForecast(ctx context.Context, op *opticsResp, ports []topology.FabricPort, cfg config.OpticsForecast, now time.Time) (*opticsForecastResp, error) {
	key := func(l map[string]string) string { return l["instance"] + "/" + l["port"] }
	start := now.Add(-time.Duration(cfg.Days * 24 * float64(time.Hour)))
	fam := []struct{ metric, win string }{
		{"sanset_mds_sfp_rx_power_dbm", "12h"},
		{"sanset_mds_sfp_tx_power_dbm", "12h"},
		{"sanset_mds_sfp_temperature_celsius", "1d"}, // a whole day: the room's day and night cancel out
	}
	hist := make([]map[string][][2]float64, len(fam))
	errs := make([]error, len(fam)+len(errCounters)+1)
	daily := make([]map[string][][2]float64, len(errCounters))
	var tempHi map[string]float64
	var loads []func()
	for i, f := range fam {
		loads = append(loads, func() {
			q := "max by (instance, port) (median_over_time(" + f.metric + "[" + f.win + "]))"
			var ser []metrics.Series
			ser, errs[i] = s.Metrics.QueryRange(ctx, q, start, now, opticFcStep)
			hist[i] = byPortKey(ser, key)
		})
	}
	for i, c := range errCounters {
		loads = append(loads, func() {
			q := "max by (instance, port) (" + counterInc(c.metric, "", "1d") + ")"
			var ser []metrics.Series
			ser, errs[len(fam)+i] = s.Metrics.QueryRange(ctx, q, now.Add(-14*24*time.Hour), now, 24*time.Hour)
			daily[i] = byPortKey(ser, key)
		})
	}
	loads = append(loads, func() {
		tempHi, errs[len(errs)-1] = s.instant(ctx, "max by (instance, port) (last_over_time(sanset_mds_sfp_temperature_warn_high_celsius[2h]))", key)
	})
	parallel(loads...)
	out := forecastOptics(op.Ports, hist[0], hist[1], hist[2], tempHi, cfg, float64(now.Unix()))
	out.Errors = errorGrowth(ports, errCounters, daily, cfg)
	errDays := 0
	for _, m := range daily {
		for _, pts := range m {
			errDays = max(errDays, len(pts))
		}
	}
	if errDays < 10 {
		out.ErrorsNote = fmt.Sprintf("Not enough history yet for errors growing: it compares two weeks and needs 10 days of port counters, SANset has %d so far.", errDays)
	}
	names := []string{"Rx power history", "Tx power history", "temperature history", "CRC errors per day", "link resets per day",
		"timeout discards per day", "temperature warning level"}
	for i, err := range errs {
		if err != nil {
			out.Notes = append(out.Notes, names[i]+": "+err.Error())
		}
	}
	return out, nil
}

func byPortKey(ser []metrics.Series, key func(map[string]string) string) map[string][][2]float64 {
	out := make(map[string][][2]float64, len(ser))
	for _, x := range ser {
		k := key(x.Labels)
		if len(x.Points) > len(out[k]) {
			out[k] = x.Points
		}
	}
	return out
}

// forecastOptics fits every port's history. Pure, for tests: rx, tx and temp
// are "switch/port" -> [unix seconds, value] points; now in unix seconds.
func forecastOptics(ports []OpticPort, rx, tx, temp map[string][][2]float64, tempHi map[string]float64, cfg config.OpticsForecast, now float64) *opticsForecastResp {
	out := &opticsForecastResp{Optics: []OpticTrend{}, Errors: []PortErrTrend{}, Settings: cfg, At: time.Unix(int64(now), 0).UTC()}
	for _, p := range ports {
		k := p.Switch + "/" + p.Port
		if p.Text == opticUnusedText {
			continue
		}
		fitted := false
		try := func(metric string, pts [][2]float64, warn, alarm float64, rising bool, minChange float64) {
			if warn == 0 && alarm == 0 {
				return
			}
			tr, ok := fitTrend(pts, now, cfg, rising, minChange)
			if tr.days > 0 {
				fitted = true
			}
			if !ok {
				return
			}
			o := OpticTrend{Switch: p.Switch, Fabric: p.Fabric, Port: p.Port, Kind: p.Kind, Attached: p.Attached, Host: p.Host,
				Array: p.Array, ArrayPort: p.ArrayPort, Metric: metric, Now: round2(tr.now), SlopePerDay: round3(tr.slope),
				Change: round2(tr.slope * tr.days), Days: math.Round(tr.days), WarnAt: warn, AlarmAt: alarm, Points: tr.daily, CRC24h: p.CRC24h}
			o.DaysToWarn = daysTo(tr, warn, rising, cfg.HorizonDays)
			o.DaysToAlarm = daysTo(tr, alarm, rising, cfg.HorizonDays)
			// Only a crossing ahead counts: a level already passed is the
			// Optics page's weak or failing state, not a forecast.
			ahead := func(d *float64) bool { return d != nil && *d > 0 }
			if !ahead(o.DaysToWarn) && !ahead(o.DaysToAlarm) {
				return
			}
			o.Text = trendText(o)
			out.Optics = append(out.Optics, o)
		}
		if p.State != "bad" { // a failing optic needs replacing now, not a date
			try("rx", rx[k], p.RxWarnLo, p.RxAlarmLo, false, cfg.MinDropDB)
			try("tx", tx[k], p.TxWarnLo, p.TxAlarmLo, false, cfg.MinDropDB)
		}
		try("temp", temp[k], tempHi[k], 0, true, tempMinRise)
		if fitted {
			out.Fitted++
		}
	}
	for _, m := range []map[string][][2]float64{rx, tx, temp} {
		for _, pts := range m {
			if n := len(pts); n > 1 {
				out.HistoryDays = max(out.HistoryDays, (pts[n-1][0]-pts[0][0])/86400)
			}
		}
	}
	out.HistoryDays = math.Round(out.HistoryDays*10) / 10
	if out.Fitted == 0 && out.HistoryDays < cfg.MinDays {
		out.Note = fmt.Sprintf("Not enough history yet: a forecast needs %g days of optic readings, SANset has %g so far.", cfg.MinDays, out.HistoryDays)
	}
	soonest := func(o OpticTrend) float64 {
		d := math.Inf(1)
		for _, x := range []*float64{o.DaysToWarn, o.DaysToAlarm} {
			if x != nil && *x > 0 && *x < d {
				d = *x
			}
		}
		return d
	}
	sort.SliceStable(out.Optics, func(i, j int) bool {
		a, b := soonest(out.Optics[i]), soonest(out.Optics[j])
		if a != b {
			return a < b
		}
		return out.Optics[i].Switch+"/"+out.Optics[i].Port < out.Optics[j].Switch+"/"+out.Optics[j].Port
	})
	return out
}

func daysTo(tr trend, level float64, rising bool, horizon float64) *float64 {
	if level == 0 || tr.slope == 0 {
		return nil
	}
	gap := tr.now - level // falling: how far above the level
	if rising {
		gap = level - tr.now
	}
	if gap <= 0 {
		z := 0.0
		return &z
	}
	d := gap / math.Abs(tr.slope)
	if d > horizon {
		return nil
	}
	d = math.Round(d)
	if d < 1 {
		d = 1
	}
	return &d
}

func trendText(o OpticTrend) string {
	what := map[string]string{"rx": "Rx power", "tx": "Tx power", "temp": "Temperature"}[o.Metric]
	unit, dir := "dB", "falling"
	if o.Metric == "temp" {
		unit, dir = "°C", "rising"
	}
	s := fmt.Sprintf("%s %s %.2f %s a day for %.0f days", what, dir, math.Abs(o.SlopePerDay), unit, o.Days)
	var parts []string
	if d := o.DaysToWarn; d != nil && *d > 0 {
		parts = append(parts, fmt.Sprintf("its warning level in about %.0f days", *d))
	}
	if d := o.DaysToAlarm; d != nil && *d > 0 {
		parts = append(parts, fmt.Sprintf("its alarm level in about %.0f days", *d))
	}
	switch len(parts) {
	case 1:
		s += ": reaches " + parts[0] + "."
	case 2:
		s += ": reaches " + parts[0] + ", " + parts[1] + "."
	}
	switch o.Metric {
	case "rx":
		s += " Clean the fibre and check the far-end optic before it drops bits."
	case "tx":
		s += " The switch's optic is wearing out: plan its replacement."
	default:
		s += " Check the airflow around the switch; replace the optic if only this one warms."
	}
	return s
}

// trend is a fitted line: value now, slope a day, days of history, and the
// daily medians for a sparkline.
type trend struct {
	now, slope, days float64
	daily            []float64
}

// fitTrend fits pts (unix seconds, value) and says whether the line is a
// real trend in the bad direction (falling, or rising when rising): enough
// history, a significant Mann-Kendall test, and a change over the history of
// at least minChange. The returned trend has days > 0 whenever there was
// enough history to judge.
func fitTrend(pts [][2]float64, now float64, cfg config.OpticsForecast, rising bool, minChange float64) (trend, bool) {
	xs, ys := make([]float64, 0, len(pts)), make([]float64, 0, len(pts))
	for _, p := range pts {
		v := p[1]
		// -40 dBm is "no light" (a port that was down), not a weak optic.
		if math.IsNaN(v) || math.IsInf(v, 0) || (!rising && v <= -39) {
			continue
		}
		xs = append(xs, (p[0]-now)/86400)
		ys = append(ys, v)
	}
	var tr trend
	n := len(xs)
	if n < 2 {
		return tr, false
	}
	span := xs[n-1] - xs[0]
	// Enough history: the span, and at least one point a day on average
	// (gaps are fine, a week of readings stretched over a month is not).
	if span < cfg.MinDays || float64(n) < span {
		return tr, false
	}
	tr.days = span
	tr.daily = dailyMedians(xs, ys)
	sign := -1.0
	if rising {
		sign = 1
	}
	// Cheap first look, so the 6k steady ports skip the pairwise work: the
	// last third against the first third must move at least half of minChange.
	third := n / 3
	if third < 1 || sign*(median(ys[n-third:])-median(ys[:third])) < minChange/2 {
		return tr, false
	}
	slope, icpt, z := theilSen(xs, ys)
	tr.slope, tr.now = slope, icpt // x = 0 is now
	if sign*z < 3 || sign*slope*span < minChange {
		return tr, false
	}
	return tr, true
}

// theilSen returns the median pairwise slope, the intercept (the median of
// y - slope*x) and the Mann-Kendall z score of xs, ys (xs ascending).
func theilSen(xs, ys []float64) (slope, icpt, z float64) {
	n := len(xs)
	slopes := make([]float64, 0, n*(n-1)/2)
	s := 0.0
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			dx := xs[j] - xs[i]
			if dx <= 0 {
				continue
			}
			dy := ys[j] - ys[i]
			slopes = append(slopes, dy/dx)
			switch {
			case dy > 0:
				s++
			case dy < 0:
				s--
			}
		}
	}
	slope = median(slopes)
	res := make([]float64, n)
	for i := range xs {
		res[i] = ys[i] - slope*xs[i]
	}
	icpt = median(res)
	nf := float64(n)
	v := nf * (nf - 1) * (2*nf + 5) / 18
	switch {
	case s > 0:
		z = (s - 1) / math.Sqrt(v)
	case s < 0:
		z = (s + 1) / math.Sqrt(v)
	}
	return slope, icpt, z
}

// dailyMedians is one value per day (x in days, ascending), for a sparkline.
func dailyMedians(xs, ys []float64) []float64 {
	var out, day []float64
	cur := math.Floor(xs[0])
	for i, x := range xs {
		if d := math.Floor(x); d != cur {
			out = append(out, round2(median(day)))
			day, cur = day[:0], d
		}
		day = append(day, ys[i])
	}
	return append(out, round2(median(day)))
}

// errorGrowth flags ports whose errors this week are at least ErrorGrowth
// times last week's (and at least MinErrors). daily[i] holds counters[i]'s
// errors per day: "switch/port" -> [unix seconds, errors in the day before].
func errorGrowth(ports []topology.FabricPort, counters []struct{ metric, name, what string }, daily []map[string][][2]float64, cfg config.OpticsForecast) []PortErrTrend {
	out := []PortErrTrend{}
	for _, p := range ports {
		k := p.Switch + "/" + p.Port
		for i, c := range counters {
			if i >= len(daily) {
				break
			}
			pts := daily[i][k]
			if len(pts) < 10 { // too little history to compare two weeks
				continue
			}
			vals := make([]float64, len(pts))
			for j, x := range pts {
				if !math.IsNaN(x[1]) && x[1] > 0 {
					vals[j] = math.Round(x[1])
				}
			}
			n := len(vals)
			var this, last float64
			for j := n - 1; j >= 0 && j >= n-7; j-- {
				this += vals[j]
			}
			for j := n - 8; j >= 0 && j >= n-14; j-- {
				last += vals[j]
			}
			if this < cfg.MinErrors || this < cfg.ErrorGrowth*last {
				continue
			}
			kind := portKind(p)
			e := PortErrTrend{Switch: p.Switch, Fabric: p.Fabric, Port: p.Port, Kind: kind, Attached: attachedName(p, kind), Host: p.Host,
				Array: arrayOf(p, kind), ArrayPort: arrayPortOf(p, kind), Counter: c.name, ThisWeek: this, LastWeek: last, Daily: vals}
			if last > 0 {
				e.Growth = round2(this / last)
				e.Text = fmt.Sprintf("%s: %.0f this week, %.1f times last week's %.0f.", c.what, this, e.Growth, last)
			} else {
				e.Text = fmt.Sprintf("%s: %.0f this week, none the week before.", c.what, this)
			}
			if c.name == "crc" {
				e.Text += " Rising CRC errors mean a dirty fibre or a failing optic: check its light levels and clean or replace."
			}
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		gi, gj := out[i].Growth, out[j].Growth
		if gi == 0 {
			gi = math.Inf(1)
		}
		if gj == 0 {
			gj = math.Inf(1)
		}
		if gi != gj {
			return gi > gj
		}
		return out[i].ThisWeek > out[j].ThisWeek
	})
	return out
}
