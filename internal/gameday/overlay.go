package gameday

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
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

// on says whether rule r is on at ts: the game is on (or, for a rule with a
// negative From, its earlier start has passed) and the rule's own window
// (From, Until) holds it.
func (o *Overlay) on(r Rule, ts float64) bool {
	t := time.Unix(int64(ts), 0)
	if !o.End.IsZero() && !t.Before(o.End) {
		return false
	}
	if t.Before(o.Start.Add(r.From)) {
		return false
	}
	return r.Until <= 0 || t.Before(o.Start.Add(r.Until))
}

// begins is when rule r starts.
func (o *Overlay) begins(r Rule) time.Time { return o.Start.Add(r.From) }

// laid is the value rule r gives a point whose real value is base; scale
// is the counter scale for the point (counterScale).
func laid(r Rule, base, scale float64) float64 {
	switch {
	case r.Factor != 0:
		return base * r.Factor
	case r.Plus:
		return base + r.Value*scale
	}
	return r.Value * scale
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
	// "a or (b + c)": the answer is a's series when a has any, so only a's
	// rules lay over it; b's and c's Plus rules on top of a's would count
	// the same load twice (a LUN's 2.4k extra writes read as 4.8k).
	if len(rules) > 1 && strings.Contains(q, " or ") {
		first := strings.Index(q, rules[len(rules)-1].Metric)
		if alt := slices.DeleteFunc(slices.Clone(rules), func(r Rule) bool { return strings.Index(q, r.Metric) != first }); len(alt) > 0 {
			rules = alt
		}
	}
	for _, r := range rules {
		qOK := queryHas(q, r.Query)
		if !qOK && len(r.Labels) == 0 {
			continue
		}
		scale := func(ts float64) float64 {
			return counterScale(q, r.Metric, time.Unix(int64(ts), 0).Sub(o.begins(r)))
		}
		// "peak" (a 24-hour worst): every point after the rule began
		// reads at least the rule's value.
		inPeak := func(ts float64) bool {
			return w == "peak" && o.begins(r).Before(time.Unix(int64(ts), 0)) && (o.End.IsZero() || o.End.After(time.Unix(int64(ts), 0).Add(-24*time.Hour)))
		}
		hit := false
		for i := range ser {
			if !ruleHits(q, qOK, r, ser[i].Labels) {
				continue
			}
			hit = true
			if r.Drop {
				ser[i].Points = slices.DeleteFunc(slices.Clone(ser[i].Points), func(p [2]float64) bool { return o.on(r, p[0]) })
				continue
			}
			pts := make([][2]float64, len(ser[i].Points))
			copy(pts, ser[i].Points)
			for j, p := range pts {
				if !o.on(r, p[0]) && !inPeak(p[0]) {
					continue
				}
				v := laid(r, p[1], scale(p[0]))
				if w == "peak" && v < p[1] {
					continue // a worst over 24 h is never lowered
				}
				pts[j][1] = v
			}
			ser[i].Points = pts
		}
		if r.Drop {
			ser = slices.DeleteFunc(ser, func(s metrics.Series) bool { return len(s.Points) == 0 })
			continue
		}
		if !hit && r.Add && qOK && len(r.Labels) > 0 && labelsAsked(q, r.Labels, r.Metric) {
			var pts [][2]float64
			if step <= 0 {
				step = time.Minute
			}
			for t := start; !t.After(end); t = t.Add(step) {
				if ts := float64(t.Unix()); o.on(r, ts) || inPeak(ts) {
					pts = append(pts, [2]float64{ts, laid(r, 0, scale(ts))})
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
// three times the switch page's 15-minute figure. A window longer than 15
// minutes holds only the part since the rule began (since, the time from
// the rule's start to the point): increase(m[24h]) an hour into the game is
// four 15-minute values, never less than the 1-hour read.
func counterScale(q, metric string, since time.Duration) float64 {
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
	d, err := parseWindow(w)
	if err != nil || d <= 0 {
		return 1
	}
	in := d // the part of the window the game's counts fall in
	if d > 15*time.Minute {
		in = min(d, max(since, 15*time.Minute))
	}
	switch {
	case strings.HasSuffix(head, "irate("), strings.HasSuffix(head, "rate("):
		return in.Seconds() / d.Seconds() / 900
	case strings.HasSuffix(head, "increase("):
		return in.Seconds() / 900
	}
	return 1
}

// parseWindow reads a PromQL duration: Go's units plus d, w and y.
func parseWindow(w string) (time.Duration, error) {
	if d, err := time.ParseDuration(w); err == nil {
		return d, nil
	}
	m := reWindow.FindAllStringSubmatch(w, -1)
	if len(m) == 0 || strings.Join(reWindow.FindAllString(w, -1), "") != w {
		return 0, fmt.Errorf("window %q", w)
	}
	var d time.Duration
	for _, p := range m {
		var n int64
		fmt.Sscan(p[1], &n)
		u := map[string]time.Duration{"ms": time.Millisecond, "s": time.Second, "m": time.Minute, "h": time.Hour, "d": 24 * time.Hour, "w": 7 * 24 * time.Hour, "y": 365 * 24 * time.Hour}[p[2]]
		d += time.Duration(n) * u
	}
	return d, nil
}

var reWindow = regexp.MustCompile(`(\d+)(ms|s|m|h|d|w|y)`)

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
	return qOK && len(r.Query) > 0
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
// asking about other volumes never gets it. A label the query has a
// matcher for (resource="Disk", resource=~"(?i)throttle", vm=~"a|b") must
// pass the matcher: a Disk delay center is not added to a throttle-only
// read. A label it has no matcher for is looked up as text in the query,
// except the ones pages select on another name or not at all.
func labelsAsked(q string, want map[string]string, metric string) bool {
	for k, v := range want {
		if ms := matchersOf(q, k); len(ms) > 0 {
			for _, m := range ms {
				if !m.match(v) {
					return false
				}
			}
			continue
		}
		if k == "resource" || k == "svm" { // a read with no resource matcher takes every delay center; the SVM label may be vserver
			continue
		}
		if strings.HasPrefix(metric, "qos_") && (k == "policy_group" || k == "lun" || k == "max_throughput") {
			continue // QoS reads select by cluster and volume (or policy group), not by what they look up
		}
		if metric == "fc_lif_labels" && (k == "lif" || k == "state") {
			continue // the LIF state reads select by cluster: the state label is what they look up
		}
		if strings.HasPrefix(metric, "sanset_powerflex_sds_") && k == "sds" {
			continue // per-SDS reads select by system and pool, and list every SDS
		}
		if strings.HasPrefix(metric, "disk_") && k == "disk" {
			continue // per-disk reads select by cluster and aggregate, and list every disk
		}
		if !strings.Contains(q, v) && !strings.Contains(q, regexp.QuoteMeta(v)) && !strings.Contains(q, strings.ReplaceAll(regexp.QuoteMeta(v), `\`, `\\`)) {
			return false
		}
	}
	return true
}

// matcher is one PromQL label matcher.
type matcher struct {
	op, val string
}

func (m matcher) match(v string) bool {
	switch m.op {
	case "=":
		return v == m.val
	case "!=":
		return v != m.val
	}
	re, err := regexp.Compile("^(?:" + m.val + ")$")
	if err != nil {
		return true // a matcher we cannot read does not hide the series
	}
	if m.op == "=~" {
		return re.MatchString(v)
	}
	return !re.MatchString(v)
}

// matchersOf finds the matchers on label k in q (resource="x", resource=~"re").
func matchersOf(q, k string) []matcher {
	var out []matcher
	for _, m := range reMatcher.FindAllStringSubmatch(q, -1) {
		if m[1] != k {
			continue
		}
		out = append(out, matcher{op: m[2], val: unquoteProm(m[3])})
	}
	return out
}

var reMatcher = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)\s*(=~|!~|!=|=)\s*"((?:[^"\\]|\\.)*)"`)

// unquoteProm undoes a PromQL double-quoted string's escapes (\\ and \").
func unquoteProm(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// Events adds a simulated game's ESXi log lines to an event store.
type Events struct {
	Base events.Store // may be nil
	Host string       // the game's host: a line with no Hosts of its own is logged there
	// Hosts, when set: a line with no Hosts of its own is logged on each of
	// these (QUEUE FULL from every host zoned to the port), not on Host.
	Hosts []string
	Lines []LogLine // Msg and Hosts already filled
	Start time.Time
	End   time.Time
}

func (e *Events) hostsOf(l LogLine) []string {
	var out []string
	for _, h := range strings.Split(l.Hosts, ",") {
		if h = strings.TrimSpace(h); h != "" && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	switch {
	case len(out) > 0:
		return out
	case len(e.Hosts) > 0:
		return e.Hosts
	}
	return []string{e.Host}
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
		hosts := e.hostsOf(l)
		for t := e.Start.Add(-l.Before); !t.After(stop); t = t.Add(every) {
			if !t.Before(start) {
				for i, h := range hosts {
					n++ // "#N" in a line becomes a running number: repeated lines are not one line
					// a second apart per host: the same burst seen by each host
					out = append(out, events.Line{Time: t.Add(time.Duration(i) * time.Second), Host: h, App: l.App, Src: events.SrcESXi, Msg: strings.ReplaceAll(l.Msg, "#N", fmt.Sprint(n))})
				}
			}
			if l.Once {
				break
			}
		}
	}
	// newest first, as the store answers
	slices.SortStableFunc(out, func(a, b events.Line) int { return b.Time.Compare(a.Time) })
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
