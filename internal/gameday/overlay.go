package gameday

import (
	"context"
	"fmt"
	"hash/fnv"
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
// is the counter scale for the point (counterScale); j is the series' own
// jitter (jitterOf: 0 for a rule without Jitter).
func laid(r Rule, base, scale, j float64) float64 {
	switch {
	case r.Factor != 0:
		return base * (1 + (r.Factor-1)*(1+j))
	case r.Plus:
		return base + r.Value*scale
	}
	v := r.Value * scale * (1 + j)
	if r.AtLeast && base > v {
		return base
	}
	return v
}

// jitterOf is a rule's per-object spread for a series with labels l: a
// number in [-r.Jitter, r.Jitter] fixed by the labels, so the same object
// reads the same on every page and every refresh.
func jitterOf(r Rule, l map[string]string) float64 {
	if r.Jitter == 0 {
		return 0
	}
	keys := slices.Sorted(maps.Keys(l))
	h := fnv.New32a()
	for _, k := range keys {
		if k == "instance" {
			continue
		}
		_, _ = h.Write([]byte(k + "=" + l[k] + ";"))
	}
	return r.Jitter * (2*float64(h.Sum32()%10000)/9999 - 1)
}

// hasMetric says whether q reads metric: by name, or by a __name__ matcher
// ({__name__=~"sanset_powerflex_volume_(read|write)_iops"}, the LUN page's
// "Load now").
func hasMetric(q, metric string) bool {
	if strings.Contains(q, metric) {
		return true
	}
	for _, m := range matchersOf(q, "__name__") {
		if m.match(metric) {
			return true
		}
	}
	return false
}

// metricAt is where q names metric (its __name__ matcher when it names it so).
func metricAt(q, metric string) int {
	if i := strings.Index(q, metric); i >= 0 {
		return i
	}
	return strings.Index(q, "__name__")
}

// aggOp is how q folds its members into one series: "max", "sum", "avg",
// "wavg" (sum(latency x IOPS) / sum(IOPS), a latency weighted by I/O),
// or "" (something else).
func aggOp(q string) string {
	t := strings.TrimLeft(q, "( ")
	if strings.Contains(q, ") / sum(") || strings.Contains(q, ")/sum(") || strings.Contains(q, ") / (sum(") {
		return "wavg"
	}
	for _, op := range []string{"max", "sum", "avg"} {
		if strings.HasPrefix(t, op+"(") || strings.HasPrefix(t, op+" (") || strings.HasPrefix(t, op+" by") || strings.HasPrefix(t, op+" without") {
			return op
		}
	}
	return ""
}

// aggCovers says whether q's series of members (folded with max, sum or
// avg, so the series carries none of the rule's labels) hold the rule's
// object: every label matcher of q is on a label the rule has and passes
// (the pool's volumes {system="x",pool="p"}, a group's devices
// {array="a",device=~"d1|d2"}), and at most one of the rule's labels, the
// member's own name, has no matcher. A query that also selects on a label
// the rule does not carry (a host's VMs by host) says nothing about it.
func aggCovers(q string, labels map[string]string) (covers, single bool) {
	if len(labels) == 0 {
		return false, false
	}
	seen := map[string]bool{}
	eq := true
	for _, m := range reMatcher.FindAllStringSubmatch(q, -1) {
		k := m[1]
		if _, svm := labels["svm"]; k == "vserver" && svm {
			k = "svm" // Harvest's older name for the SVM label
		}
		v, ok := labels[k]
		// instance and job say where a series came from; the SVM is implied
		// by the cluster and volume a rule without one names
		if k == "__name__" || !ok && (k == "instance" || k == "job" || k == "svm" || k == "vserver") {
			continue
		}
		val := unquoteProm(m[3])
		if !ok || !(matcher{op: m[2], val: val}).match(v) {
			return false, false
		}
		seen[k] = true
		// one value asked with =~ (id=~"SG_CL-003") is the same as =
		eq = eq && (m[2] == "=" || m[2] == "=~" && literalRE(val))
	}
	if len(seen) == 0 || len(labels)-len(seen) > 1 {
		return false, false
	}
	// one member named exactly ({system="x",volume="v"}, only its pool
	// left out): the series is that member's own
	for k := range labels {
		if !seen[k] && memberKeys[k] {
			return true, false
		}
	}
	return true, eq
}

// literalRE: a regex matcher's value that matches one string only (no
// metacharacters other than escaped ones: "SG_CL-003", "v1\.0").
func literalRE(v string) bool {
	return regexp.QuoteMeta(strings.ReplaceAll(v, `\`, "")) == v || regexp.QuoteMeta(v) == v
}

// memberKeys are the labels that name one member of a parent (a pool's
// volume, a host's HBA): a read that leaves one out folds the members.
var memberKeys = map[string]bool{"volume": true, "lun": true, "device": true, "vm": true, "disk": true, "wwpn": true, "hba": true, "sds": true, "lif": true, "port": true, "naa": true}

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
		if hasMetric(q, r.Metric) {
			hit = append(hit, r)
		}
	}
	rules = hit
	slices.SortStableFunc(rules, func(a, b Rule) int { return metricAt(q, b.Metric) - metricAt(q, a.Metric) })
	// "a or (b + c)": the answer is a's series when a has any, so only a's
	// rules lay over it; b's and c's Plus rules on top of a's would count
	// the same load twice (a LUN's 2.4k extra writes read as 4.8k).
	if len(rules) > 1 && strings.Contains(q, " or ") {
		first := strings.Index(q, rules[len(rules)-1].Metric)
		if alt := slices.DeleteFunc(slices.Clone(rules), func(r Rule) bool { return strings.Index(q, r.Metric) != first }); len(alt) > 0 {
			rules = alt
		}
	}
	op := aggOp(q)
	avgOf := map[int][]Rule{} // a series of members averaged: the set values of the members it holds
	for _, r := range rules {
		qOK := queryHas(q, r.Query)
		if !qOK && len(r.Labels) == 0 {
			continue
		}
		if op == "wavg" && r.Plus && !latencyMetric(r.Metric) {
			continue // a latency weighted by I/O: load laid on top is the weight, never added to the latency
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
			direct, agg := ruleHits(q, qOK, r, ser[i].Labels)
			if !direct && !agg {
				continue
			}
			hit = true
			if agg {
				// a series of members: max takes the member's value when it
				// is the highest, sum adds a member's load, an average
				// (plain or by I/O) takes the mean of the members' values
				switch {
				case r.Drop || r.Factor != 0:
				case !r.Plus && (op == "avg" || op == "wavg"):
					avgOf[i] = append(avgOf[i], r)
				case op == "max" || op == "sum" && r.Plus:
					pts := slices.Clone(ser[i].Points)
					for j, p := range pts {
						if !o.on(r, p[0]) && !inPeak(p[0]) {
							continue
						}
						v := laid(r, p[1], scale(p[0]), 0)
						if op == "max" {
							v = max(p[1], r.Value*scale(p[0]))
						}
						pts[j][1] = v
					}
					ser[i].Points = pts
				}
				continue
			}
			if r.Drop {
				ser[i].Points = slices.DeleteFunc(slices.Clone(ser[i].Points), func(p [2]float64) bool { return o.on(r, p[0]) })
				continue
			}
			jit := jitterOf(r, ser[i].Labels)
			pts := make([][2]float64, len(ser[i].Points))
			copy(pts, ser[i].Points)
			for j, p := range pts {
				if !o.on(r, p[0]) && !inPeak(p[0]) {
					continue
				}
				v := laid(r, p[1], scale(p[0]), jit)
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
			jit := jitterOf(r, r.Labels)
			for t := start; !t.After(end); t = t.Add(step) {
				if ts := float64(t.Unix()); o.on(r, ts) || inPeak(ts) {
					pts = append(pts, [2]float64{ts, laid(r, 0, scale(ts), jit)})
				}
			}
			if len(pts) > 0 {
				ser = append(ser, metrics.Series{Labels: maps.Clone(r.Labels), Points: pts})
			}
		}
	}
	for i, rs := range avgOf {
		if i >= len(ser) {
			continue
		}
		pts := slices.Clone(ser[i].Points)
		for j, p := range pts {
			n, sum := 0, 0.0
			for _, r := range rs {
				if o.on(r, p[0]) || w == "peak" && o.begins(r).Before(time.Unix(int64(p[0]), 0)) {
					n++
					sum += r.Value * counterScale(q, r.Metric, time.Unix(int64(p[0]), 0).Sub(o.begins(r)))
				}
			}
			if n > 0 {
				pts[j][1] = max(p[1], sum/float64(n))
			}
		}
		ser[i].Points = pts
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
	var s float64
	switch {
	case strings.HasSuffix(head, "irate("), strings.HasSuffix(head, "rate("):
		s = in.Seconds() / d.Seconds() / 900
	case strings.HasSuffix(head, "increase("):
		s = in.Seconds() / 900
	default:
		return 1
	}
	// A sum of steps over a longer window, sum_over_time((increase(m[15m])
	// ...)[W:15m]) (the top ports over 1h or 24h): it holds one step per
	// 15 minutes the rule has run in W, like increase(m[W]) does.
	if sub := sumSubquery(head, rest[c+1:]); sub > 0 {
		s *= min(sub, max(since, 15*time.Minute)).Seconds() / 900
	}
	return s
}

// sumSubquery: the window W when the counter's read sits inside
// sum_over_time(...[W:step]) (head is the query before the metric, tail
// after its own range), or 0.
func sumSubquery(head, tail string) time.Duration {
	f := strings.LastIndex(head, "_over_time(")
	if f < 3 || head[f-3:f] != "sum" {
		return 0
	}
	// The first subquery range after it: a plain range in between ([1h])
	// belongs to a guard read beside the step (api counterStep).
	var win string
	for {
		o, c := strings.Index(tail, "["), strings.Index(tail, "]")
		if o < 0 || c < o {
			return 0
		}
		w, _, ok := strings.Cut(tail[o+1:c], ":")
		if ok {
			win = w
			break
		}
		tail = tail[c+1:]
	}
	d, err := parseWindow(win)
	if err != nil {
		return 0
	}
	return d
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

// ruleHits says whether rule r rewrites a series with labels l (direct),
// or holds a member of it (agg: a max, sum or average over members, which
// carries none of the rule's labels; aggCovers). A series that carries
// any of the rule's labels must carry all of them with the rule's values
// (a list of VMs, vm=~"a|b|c": only the game's VM changes). A series that
// carries none of them (an aggregate such as max(...) of one VM) changes
// when the query itself names the rule's object (r.Query).
func ruleHits(q string, qOK bool, r Rule, l map[string]string) (direct, agg bool) {
	for k := range r.Labels {
		if _, ok := l[k]; ok {
			return labelsMatch(l, r.Labels), false
		}
	}
	if len(r.Labels) == 0 {
		return qOK, false
	}
	if qOK && len(r.Query) > 0 {
		return true, false
	}
	covers, single := aggCovers(q, r.Labels)
	return single, covers && !single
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
		if metric == "sanset_powerflex_sds_state" && k == "state" {
			continue // the SDS state reads list every state: the state label is what they look up
		}
		if (metric == "sanset_powermax_srdf_state" || metric == "sanset_powermax_rdfs_response_time") && (k == "rdf_group" || k == "mode") {
			continue // replication reads select by array and group: the RDF group and its mode are what they look up
		}
		if metric == "sanset_powermax_srdf_state" && k == "state" {
			continue // the group's replication state is what the read looks up too
		}
		if metric == "ems_events" && k != "message" {
			continue // the EMS read selects by event name only and lists every object's events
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

// latencyMetric: a series of times (response time, latency), not of load.
func latencyMetric(m string) bool {
	return strings.Contains(m, "response_time") || strings.Contains(m, "latency") || strings.HasSuffix(m, "_ms")
}
