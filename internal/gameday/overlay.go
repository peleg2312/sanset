package gameday

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/peleg2312/sanset/internal/events"
	"github.com/peleg2312/sanset/internal/metrics"
)

// SimLead: a simulated problem began this long before the game started, so
// every chart shows the numbers rise (before and after) instead of one point
// at the right edge, and the player can see what changed and when.
const SimLead = time.Hour

// Overlay answers queries from Base with a simulated game's numbers laid
// over them from Start on. It is only ever used by the player's own
// practice view: nothing it answers is stored or shown to anyone else.
type Overlay struct {
	Rules []Rule
	Start time.Time
	End   time.Time // zero: still running
}

// Apply is metrics.VMClient's After.
func (o *Overlay) Apply(q string, ser []metrics.Series, start, end time.Time, step time.Duration) []metrics.Series {
	if len(o.Rules) == 0 {
		return ser
	}
	return o.apply(q, ser, start, end, step)
}

// window says how a query reads its metric: "norm" (a 4-week normal: left
// alone, so the game shows as off normal), "peak" (a 24-hour worst) or "now".
func window(q string) string {
	switch {
	case strings.Contains(q, "[28d]") || strings.Contains(q, " offset ") || strings.Contains(q, "quantile_over_time"):
		return "norm"
	case strings.Contains(q, "max_over_time") && strings.Contains(q, "[24h"):
		return "peak"
	}
	return "now"
}

// reUsualOffset: the "usual at this hour" reads (internal/api/usual.go)
// ask the same hours on earlier days with an offset in whole seconds.
var reUsualOffset = regexp.MustCompile(` offset \d+s\b`)

func (o *Overlay) active(ts float64) bool {
	t := time.Unix(int64(ts), 0)
	return !t.Before(o.Start) && (o.End.IsZero() || t.Before(o.End))
}

func (o *Overlay) apply(q string, ser []metrics.Series, start, end time.Time, step time.Duration) []metrics.Series {
	w := window(q)
	rules := o.Rules
	if w == "norm" {
		// The same hours on an earlier day: only the game's daily routines
		// were there too (the problem itself is new).
		if !reUsualOffset.MatchString(q) {
			return ser
		}
		rules = nil
		for _, r := range o.Rules {
			if r.Daily {
				rules = append(rules, r)
			}
		}
		if len(rules) == 0 {
			return ser
		}
		w = "now"
	}
	ser = slices.Clone(ser) // the answer may be shared: never write into it
	// A query naming several metrics (lun_total_ops or (lun_read_ops +
	// lun_write_ops)) answers with the first one it names: its rules go
	// last so they win; rules of one metric keep their order.
	var hit []Rule
	for _, r := range rules {
		if strings.Contains(q, r.Metric) {
			hit = append(hit, r)
		}
	}
	rules = hit
	slices.SortStableFunc(rules, func(a, b Rule) int { return strings.Index(q, b.Metric) - strings.Index(q, a.Metric) })
	for _, r := range rules {
		r.Value *= counterScale(q, r.Metric)
		sub := sumSubquery(q, r.Metric)
		// val: the rule's value at ts. A sum of 15-minute steps over a
		// window (sum_over_time(...[1h:15m])) holds as many steps as the
		// problem has run in that window.
		val := func(ts float64) float64 {
			if sub <= 0 {
				return r.Value
			}
			ran := min(sub, time.Unix(int64(ts), 0).Sub(o.Start))
			return r.Value * max(ran, 0).Seconds() / 900
		}
		qOK := queryHas(q, r.Query)
		if !qOK && len(r.Labels) == 0 {
			continue
		}
		hit := false
		for i := range ser {
			if !ruleHits(q, qOK, r, ser[i].Labels) {
				continue
			}
			hit = true
			pts := make([][2]float64, len(ser[i].Points))
			copy(pts, ser[i].Points)
			for j, p := range pts {
				if o.active(p[0]) || w == "peak" && o.Start.Before(time.Unix(int64(p[0]), 0)) {
					v := val(p[0])
					if w == "peak" && p[1] > v {
						continue
					}
					pts[j][1] = v
				}
			}
			ser[i].Points = pts
		}
		if !hit && r.Add && qOK && len(r.Labels) > 0 && labelsAsked(q, r.Labels, r.Metric) {
			var pts [][2]float64
			if step <= 0 {
				step = time.Minute
			}
			for t := start; !t.After(end); t = t.Add(step) {
				if ts := float64(t.Unix()); o.active(ts) || w == "peak" && o.Start.Before(t) {
					pts = append(pts, [2]float64{ts, val(ts)})
				}
			}
			if len(pts) > 0 {
				ser = append(ser, metrics.Series{Labels: maps.Clone(r.Labels), Points: pts})
			}
		}
	}
	return ser
}

// counterScale: a counter rule's value (a _total metric) is its increase
// over 15 minutes, as the catalogue gives it. A query that reads the counter
// over another window gets it in that window's terms: increase(m[5m]) a third,
// rate(m[..]) per second. Without this the port chart's 5-minute TxWait read
// three times the switch page's 15-minute figure.
func counterScale(q, metric string) float64 {
	if !strings.HasSuffix(metric, "_total") {
		return 1
	}
	i := strings.Index(q, metric)
	if i < 0 {
		return 1
	}
	head := strings.TrimRight(q[:i], " ")
	rest := q[i:]
	o, c := strings.Index(rest, "["), strings.Index(rest, "]")
	if o < 0 || c < o {
		return 1
	}
	w := rest[o+1 : c]
	if j := strings.Index(w, ":"); j >= 0 { // a subquery [w:step]
		w = w[:j]
	}
	d, err := time.ParseDuration(w)
	if err != nil || d <= 0 || d > time.Hour {
		return 1 // a week's increase is a trend: the game's minutes are not spread over it
	}
	switch {
	case strings.HasSuffix(head, "irate("), strings.HasSuffix(head, "rate("):
		return 1 / 900.0
	case strings.HasSuffix(head, "increase("):
		return d.Seconds() / 900
	}
	return 1
}

// sumSubquery: the window W of a counter read as a sum of its 15-minute
// steps, sum_over_time((increase(m[15m]) ...)[W:15m]) (api counterInc for
// 1h, 24h, 1d), or 0. The rule's value is one step; the sum holds W of them.
func sumSubquery(q, metric string) time.Duration {
	if !strings.HasSuffix(metric, "_total") {
		return 0
	}
	i := strings.Index(q, metric)
	if i < 0 {
		return 0
	}
	f := strings.LastIndex(q[:i], "_over_time(")
	if f < 3 || q[f-3:f] != "sum" {
		return 0
	}
	rest := q[i:]
	c := strings.Index(rest, "]")
	if c < 0 {
		return 0
	}
	rest = rest[c+1:]
	o := strings.Index(rest, "[")
	e := strings.Index(rest, "]")
	if o < 0 || e < o {
		return 0
	}
	win, _, ok := strings.Cut(rest[o+1:e], ":")
	if !ok {
		return 0
	}
	d := promDuration(win)
	if d <= 0 {
		return 0
	}
	return d
}

// promDuration parses a PromQL duration (5m, 1h, 1d, 2w); 0 when it cannot.
func promDuration(s string) time.Duration {
	mul := time.Duration(1)
	switch {
	case strings.HasSuffix(s, "d"):
		s, mul = strings.TrimSuffix(s, "d")+"h", 24
	case strings.HasSuffix(s, "w"):
		s, mul = strings.TrimSuffix(s, "w")+"h", 24*7
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0
	}
	return d * mul
}

// ruleHits says whether rule r rewrites a series with labels l. A series
// that carries any of the rule's labels must carry all of them with the
// rule's values (a list of VMs, vm=~"a|b|c": only the game's VM changes).
// A series that carries none of them (an aggregate such as max(...) of one
// VM) changes when the query itself names the rule's object (r.Query).
func ruleHits(q string, qOK bool, r Rule, l map[string]string) bool {
	for k := range r.Labels {
		if _, ok := l[k]; ok {
			return labelsMatch(l, r.Labels)
		}
	}
	if len(r.Labels) == 0 {
		return qOK
	}
	return qOK && (len(r.Query) > 0 || matchersSelect(q, r.Labels))
}

// reMatcher: one label matcher in a query, name op "value".
var reMatcher = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)\s*(=~|!=|!~|=)\s*"((?:[^"\\]|\\.)*)"`)

// matchersSelect: the query's own label matchers pick exactly the rule's
// object (every rule label asked with = "value", or =~ of that one value),
// so an answer rolled into one series (max(...), sum(...) of one LUN or one
// storage group) is that object. A list (=~"a|b") or another object is not.
func matchersSelect(q string, want map[string]string) bool {
	got := map[string][]string{}
	for _, m := range reMatcher.FindAllStringSubmatch(q, -1) {
		v, err := strconv.Unquote(`"` + m[3] + `"`)
		if err != nil {
			continue
		}
		switch m[2] {
		case "=":
		case "=~":
			if v != regexp.QuoteMeta(v) {
				un := strings.ReplaceAll(v, `\`, "")
				if regexp.QuoteMeta(un) != v {
					continue // a real pattern, not one value
				}
				v = un
			}
		default:
			continue
		}
		got[m[1]] = append(got[m[1]], v)
	}
	for k, v := range want {
		names := []string{k}
		if k == "svm" {
			names = append(names, "vserver") // Harvest's older label
		}
		ok := false
		for _, n := range names {
			if len(got[n]) > 0 && !slices.ContainsFunc(got[n], func(x string) bool { return x != v }) {
				ok = true
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func queryHas(q string, parts []string) bool {
	for _, p := range parts {
		if !strings.Contains(q, p) {
			return false
		}
	}
	return true
}

// labelsMatch: every rule label the series carries has the rule's value,
// and it carries at least one of them (or the rule names none).
func labelsMatch(l, want map[string]string) bool {
	if len(want) == 0 {
		return true
	}
	n := 0
	for k, v := range want {
		if got, ok := l[k]; ok {
			if got != v {
				return false
			}
			n++
		}
	}
	return n > 0
}

// labelsAsked: an added series must be one the query selects, so a page
// asking about other volumes never gets it.
func labelsAsked(q string, want map[string]string, metric string) bool {
	for k, v := range want {
		if k == "resource" || k == "svm" { // delay centers are not in the query; the SVM label may be vserver
			continue
		}
		if strings.HasPrefix(metric, "qos_") && (k == "policy_group" || k == "lun" || k == "max_throughput") {
			continue // QoS reads select by cluster and volume (or policy group), not by what they look up
		}
		if !strings.Contains(q, v) && !strings.Contains(q, regexp.QuoteMeta(v)) && !strings.Contains(q, strings.ReplaceAll(regexp.QuoteMeta(v), `\`, `\\`)) {
			return false
		}
	}
	return true
}

// Events adds a simulated game's ESXi log lines to an event store.
type Events struct {
	Base  events.Store // may be nil
	Host  string
	Lines []LogLine
	Start time.Time
	End   time.Time
}

func (e *Events) made(start, end time.Time) []events.Line {
	var out []events.Line
	n := 0
	stop := end
	if !e.End.IsZero() && e.End.Before(stop) {
		stop = e.End
	}
	for _, l := range e.Lines {
		every := l.Every
		if every <= 0 {
			every = 5 * time.Minute
		}
		for t := e.Start.Add(-l.Before); !t.After(stop); t = t.Add(every) {
			if t.Before(start) {
				continue
			}
			n++ // "#N" in a line becomes a running number: repeated lines are not one line
			out = append(out, events.Line{Time: t, Host: e.Host, App: l.App, Src: events.SrcESXi, Msg: strings.ReplaceAll(l.Msg, "#N", fmt.Sprint(n))})
		}
	}
	// newest first, as the store answers
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// Events implements events.Store.
func (e *Events) Events(ctx context.Context, start, end time.Time, limit int) ([]events.Line, error) {
	var base []events.Line
	if e.Base != nil {
		var err error
		if base, err = e.Base.Events(ctx, start, end, limit); err != nil {
			return nil, err
		}
	}
	return append(e.made(start, end), base...), nil
}

// Templates implements events.Store.
func (e *Events) Templates(ctx context.Context, start, end time.Time, limit int) ([]events.Line, error) {
	var base []events.Line
	if e.Base != nil {
		var err error
		if base, err = e.Base.Templates(ctx, start, end, limit); err != nil {
			return nil, err
		}
	}
	for _, l := range e.made(start, end) {
		l.Hits, l.Sample = 1, l.Msg
		base = append(base, l)
	}
	return base, nil
}
