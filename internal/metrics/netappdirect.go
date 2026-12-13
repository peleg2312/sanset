package metrics

import (
	"context"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// NetApp clusters read directly (source type ontap-rest) write the series
// Harvest's exporter has, with the extra label sanset_source="ontap-rest",
// into SANset's own VictoriaMetrics. Harvest may report the same cluster (its
// database, or its exporter scraped by the collector). So that nothing counts
// twice, every Harvest query is split by cluster in this one place
// (VMClient.QueryRange):
//
//   - the clusters read directly (fresh marker sanset_ontap_direct_info, and
//     not prefer: harvest while Harvest has the cluster) are read from the
//     direct series only: matchers sanset_source="ontap-rest",cluster=~"D";
//   - every other cluster from Harvest's series only: sanset_source="",
//     cluster!~"D", where Harvest's series are (its database or SANset's).
//
// The two answers are put together. A direct source that stops writing for
// 15 minutes drops out of D, so Harvest's copy (if any) takes over and the
// direct source's frozen last values are not read. Without any ontap-rest
// source nothing changes: queries pass as before. A query that aggregates
// past cluster (no cluster label in the answer) can come back as two series
// with the same labels, one per half; SANset's own reads keep cluster.

// DirectSourceLabel / DirectSourceValue mark a direct series.
const (
	DirectSourceLabel = "sanset_source"
	DirectSourceValue = "ontap-rest"
)

type naDirectState struct {
	on   bool // an ontap-rest source is configured
	read bool // refreshed at least once
	// win: cluster -> kind -> the feed whose series are read (sanset_source
	// value; "" is Harvest). A cluster not here is read from Harvest.
	win map[string]map[string]string
	// why: cluster -> kind -> the plain reason (Settings > NetApp).
	why     map[string]map[string]string
	harvest bool // Harvest has any series at all (else its half is skipped)
	at      time.Time
	// harvestHas: cluster -> kinds Harvest has now; harvestErr: Harvest
	// was unreadable (the split over time picks per step with these).
	harvestHas map[string]map[string]bool
	harvestErr bool
}

var (
	naDirect    atomic.Pointer[naDirectState]
	naDirectSem = make(chan struct{}, 1) // one refresh at a time (RefreshNetAppDirect)
	// naDirectBusy: a refresh behind a query is running.
	naDirectBusy atomic.Bool
)

// SetNetAppDirect says whether any NetApp source (ontap-rest) is configured (each config load).
func SetNetAppDirect(on bool) {
	old := naDirect.Load()
	st := &naDirectState{on: on}
	if old != nil {
		st.read, st.win, st.why, st.harvest, st.at = old.read, old.win, old.why, old.harvest, old.at
		st.harvestHas, st.harvestErr = old.harvestHas, old.harvestErr
	}
	naDirect.Store(st)
}

// NetAppDirectClusters lists the clusters with at least one kind of data
// read from a SANset NetApp reader (not Harvest), sorted (Sources page, probe).
func NetAppDirectClusters() []string {
	st := naDirect.Load()
	if st == nil {
		return nil
	}
	out := make([]string, 0, len(st.win))
	for c, kinds := range st.win {
		for _, f := range kinds {
			if f != "" {
				out = append(out, c)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// NetAppFeed is which reader feeds one kind of one cluster's data.
type NetAppFeed struct {
	Cluster string `json:"cluster"`
	Kind    string `json:"kind"`   // inventory | paths | perf | events
	Source  string `json:"source"` // ontap-rest | aiqum | console | harvest | ""
	Why     string `json:"why"`
}

// NetAppFeeds lists, per cluster and kind, the reader used and why (Settings > NetApp).
func NetAppFeeds() []NetAppFeed {
	st := naDirect.Load()
	if st == nil {
		return nil
	}
	var out []NetAppFeed
	for c, kinds := range st.win {
		for _, k := range NetAppKinds {
			f, ok := kinds[k]
			if !ok {
				continue
			}
			out = append(out, NetAppFeed{Cluster: c, Kind: k, Source: cmpOrStr(f, "harvest"), Why: st.why[c][k]})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Cluster != out[j].Cluster {
			return out[i].Cluster < out[j].Cluster
		}
		return slices.Index(NetAppKinds, out[i].Kind) < slices.Index(NetAppKinds, out[j].Kind)
	})
	return out
}

func cmpOrStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func netAppDirectOn() bool {
	st := naDirect.Load()
	return st != nil && st.on
}

// directRefreshEvery: how stale the cluster split may get before a query refreshes it.
const directRefreshEvery = 5 * time.Minute

// NetAppKinds are the kinds of NetApp data chosen one by one.
var NetAppKinds = []string{"inventory", "paths", "perf", "events"}

// netAppRank orders the readers: a cluster's own REST API, then Unified
// Manager (the same calls through its gateway), then Harvest, then Console
// (volumes only). A reader set to prefer: harvest goes after Harvest.
// Harvest first (Gilad 2026-12-13): a direct reader only fills the kinds
// Harvest has not got for a cluster, never replaces what Harvest has.
var netAppRank = map[string]int{"": 0, DirectSourceValue: 10, "aiqum": 20, "console": 30}

var netAppFeedName = map[string]string{DirectSourceValue: "ONTAP direct", "aiqum": "Unified Manager", "": "Harvest", "console": "NetApp Console"}

// NetAppKind says which kind of data a Harvest-shaped series is.
func NetAppKind(name string) string {
	switch {
	case strings.HasPrefix(name, "ems_"):
		return "events"
	case name == "lun_map_labels" || name == "fc_lif_labels" || name == "igroup_labels" || name == "lif_labels":
		return "paths"
	case strings.HasSuffix(name, "_labels"), strings.HasSuffix(name, "_info"),
		strings.Contains(name, "size"), strings.Contains(name, "space"), strings.Contains(name, "snapshot"),
		strings.Contains(name, "snapmirror"), strings.Contains(name, "autosize"), strings.Contains(name, "reserve"),
		strings.HasPrefix(name, "metadata_"), strings.HasPrefix(name, "poller_"):
		return "inventory"
	}
	return "perf"
}

// harvestKindQueries: which series tell that Harvest has a kind of a cluster.
var harvestKindQueries = map[string]string{
	"inventory": `group by (cluster) (last_over_time({__name__=~"volume_labels|lun_labels|node_labels|aggr_labels",sanset_source=""}[2h]))`,
	"paths":     `group by (cluster) (last_over_time({__name__=~"lun_map_labels|fc_lif_labels",sanset_source=""}[2h]))`,
	"perf":      `group by (cluster) (last_over_time({__name__=~"lun_total_ops|lun_read_ops|volume_total_ops|volume_read_ops",sanset_source=""}[30m]))`,
	"events":    `group by (cluster) (last_over_time(ems_events{sanset_source=""}[2h]))`,
}

type naCand struct {
	feed  string
	rank  int
	kinds map[string]bool
}

// RefreshNetAppDirect reads which reader has which kind of data for each
// cluster (the readers' markers, and a few small Harvest queries) and picks,
// per cluster and kind, the best one that has it.
func RefreshNetAppDirect(ctx context.Context, q *VMClient, now time.Time) error {
	if !netAppDirectOn() {
		return nil
	}
	// One refresh at a time, but never wait past ctx: a refresh that could
	// not get the lock leaves the last split in place.
	select {
	case naDirectSem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-naDirectSem }()
	// Its own queries never go through the split it is building: Harvest's
	// route (a separate database, Settings > Metrics) came back through
	// queryNetAppSplit, which called RefreshNetAppDirect again and waited on
	// the lock this call holds, for ever (v1.1.4 at a site: estate, sources,
	// freshness and capacity hung behind it).
	ctx = context.WithValue(ctx, naNoSplitKey{}, true)
	main := q.mainFor()
	marks, err := main.queryRangeSplit(ctx, `max by (cluster, prefer, sanset_source, kinds) (last_over_time(sanset_ontap_direct_info[15m]))`, now, now, time.Minute)
	if err != nil {
		return err
	}
	harvestHas := map[string]map[string]bool{} // cluster -> kind
	harvestAny := false
	var herr error
	for _, k := range NetAppKinds {
		hv, e := q.queryRangeRouted(ctx, harvestKindQueries[k], now, now, time.Minute)
		if e != nil {
			herr = e
			continue
		}
		for _, s := range hv {
			if c := s.Labels["cluster"]; c != "" {
				if harvestHas[c] == nil {
					harvestHas[c] = map[string]bool{}
				}
				harvestHas[c][k] = true
				harvestAny = true
			}
		}
	}
	win, why := pickNetAppFeeds(markCands(marks), harvestHas, herr != nil)
	st := &naDirectState{on: true, read: true, win: win, why: why, harvest: herr != nil || harvestAny, at: now,
		harvestHas: harvestHas, harvestErr: herr != nil}
	if old := naDirect.Load(); old != nil {
		st.on = old.on
	}
	naDirect.Store(st)
	naSegMu.Lock()
	clear(naSegCache) // stretches picked with the old kinds
	naSegMu.Unlock()
	return nil
}

// markCands reads the readers' markers (sanset_ontap_direct_info) into
// candidates per cluster.
func markCands(marks []Series) map[string][]naCand {
	cands := map[string][]naCand{}
	for _, s := range marks {
		c := s.Labels["cluster"]
		if c == "" {
			continue
		}
		feed := cmpOrStr(s.Labels[DirectSourceLabel], DirectSourceValue)
		rank, ok := netAppRank[feed]
		if !ok {
			rank = 15
		}
		if s.Labels["prefer"] == "harvest" {
			rank = netAppRank[""] + 5
		}
		kinds := map[string]bool{}
		ks := s.Labels["kinds"]
		if ks == "" {
			ks = "inventory,paths,perf,events" // a reader from before kinds: had them all
		}
		for _, k := range strings.Split(ks, ",") {
			kinds[strings.TrimSpace(k)] = true
		}
		cands[c] = append(cands[c], naCand{feed: feed, rank: rank, kinds: kinds})
	}
	return cands
}

// pickNetAppFeeds picks, per cluster with a candidate and kind, the best
// reader that has the kind (Harvest by harvestHas; harvestErr: Harvest was
// unreadable, so it counts as having everything).
func pickNetAppFeeds(cands map[string][]naCand, harvestHas map[string]map[string]bool, harvestErr bool) (win, why map[string]map[string]string) {
	win = map[string]map[string]string{}
	why = map[string]map[string]string{}
	for c, cs := range cands {
		hk := harvestHas[c]
		if harvestErr && hk == nil {
			// Harvest unreadable: a prefer-harvest reader stays off (as before).
			hk = map[string]bool{"inventory": true, "paths": true, "perf": true, "events": true}
		}
		all := append(slices.Clone(cs), naCand{feed: "", rank: netAppRank[""], kinds: hk})
		sort.SliceStable(all, func(i, j int) bool { return all[i].rank < all[j].rank })
		win[c], why[c] = map[string]string{}, map[string]string{}
		for _, k := range NetAppKinds {
			var has []string
			for _, a := range all {
				if a.kinds[k] {
					has = append(has, netAppFeedName[a.feed])
				}
			}
			for _, a := range all {
				if !a.kinds[k] {
					continue
				}
				win[c][k] = a.feed
				if len(has) > 1 {
					why[c][k] = "best of " + strings.Join(has, ", ")
				} else {
					why[c][k] = "the only reader with it"
				}
				break
			}
			if _, ok := win[c][k]; !ok {
				why[c][k] = "no reader has it"
			}
		}
	}
	return win, why
}

// mainFor is the client of SANset's own store (where direct series are).
func (c *VMClient) mainFor() *VMClient {
	if c.Routes != nil {
		if s := c.Routes.p.Load(); s != nil && s.main != nil {
			return s.main
		}
	}
	return c
}

// naNoSplitKey marks a query RefreshNetAppDirect makes: read as it is,
// never split by the state it is building.
type naNoSplitKey struct{}

// noCluster matches no cluster (a kind this half has none of).
const noCluster = `cluster="__sanset_none__"`

func quoteClusters(cs []string) string {
	sort.Strings(cs)
	q := make([]string, len(cs))
	for i, c := range cs {
		q[i] = regexp.QuoteMeta(c)
	}
	return strconv.Quote(strings.Join(q, "|"))
}

// queryNetAppSplit runs a Harvest query once per reader that wins some of
// it: each selector gets, by its series' kind, the clusters that reader wins
// for that kind (Harvest's half: every cluster no other reader wins).
func (c *VMClient) queryNetAppSplit(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error) {
	st := naDirect.Load()
	switch {
	case st == nil || !st.read: // the first query waits for the split
		rctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_ = RefreshNetAppDirect(rctx, c, time.Now())
		cancel()
		st = naDirect.Load()
	case time.Since(st.at) > directRefreshEvery && naDirectBusy.CompareAndSwap(false, true):
		// Stale: answer with the last split, refresh behind (the api and
		// collector loops refresh it every few minutes anyway).
		go func() {
			defer naDirectBusy.Store(false)
			rctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = RefreshNetAppDirect(rctx, c, time.Now())
		}()
	}
	if st == nil || !st.read || step <= 0 || !end.After(start) {
		return c.queryNetAppWin(ctx, q, start, end, step, stWin(st), st == nil || !st.read || st.harvest)
	}
	segs, ok := c.netAppSegments(ctx, st, start, end, step)
	if !ok || len(segs) == 1 && sameWin(segs[0].win, st.win) {
		return c.queryNetAppWin(ctx, q, start, end, step, st.win, st.harvest)
	}
	// Each reader for the time it fed: Harvest before a direct reader's
	// first marker (or while it was down), the direct reader after; never
	// both for one step.
	var out []Series
	var firstErr error
	for i, sg := range segs {
		harvest := st.harvest || i < len(segs)-1 // Harvest's history, if it has stopped since
		ser, err := c.queryNetAppWin(ctx, q, sg.from, sg.to, step, sg.win, harvest)
		out = append(out, ser...)
		if firstErr == nil {
			firstErr = err
		}
	}
	return mergeSeries(out), firstErr
}

func stWin(st *naDirectState) map[string]map[string]string {
	if st == nil {
		return nil
	}
	return st.win
}

// queryNetAppWin runs q with one choice of readers (win) for the whole range.
func (c *VMClient) queryNetAppWin(ctx context.Context, q string, start, end time.Time, step time.Duration, win map[string]map[string]string, harvest bool) ([]Series, error) {
	// by feed -> kind -> clusters it wins
	byFeed := map[string]map[string][]string{}
	others := map[string][]string{} // kind -> clusters some non-Harvest feed wins
	for cl, kinds := range win {
		for k, f := range kinds {
			if f == "" {
				continue
			}
			if byFeed[f] == nil {
				byFeed[f] = map[string][]string{}
			}
			byFeed[f][k] = append(byFeed[f][k], cl)
			others[k] = append(others[k], cl)
		}
	}
	feeds := make([]string, 0, len(byFeed))
	for f := range byFeed {
		feeds = append(feeds, f)
	}
	sort.Strings(feeds)
	var out []Series
	var firstErr error
	for _, f := range feeds {
		used := false
		mq := AddHarvestMatchersFunc(q, func(name string) string {
			cs := byFeed[f][NetAppKind(name)]
			if len(cs) == 0 {
				return DirectSourceLabel + `="` + f + `",` + noCluster
			}
			used = true
			return DirectSourceLabel + `="` + f + `",cluster=~` + quoteClusters(slices.Clone(cs))
		})
		if !used {
			continue
		}
		ser, err := c.mainFor().queryRangeSplit(ctx, mq, start, end, step)
		out = append(out, ser...)
		if firstErr == nil {
			firstErr = err
		}
	}
	if harvest || len(feeds) == 0 {
		mq := AddHarvestMatchersFunc(q, func(name string) string {
			m := DirectSourceLabel + `=""`
			if cs := others[NetAppKind(name)]; len(cs) > 0 {
				m += `,cluster!~` + quoteClusters(slices.Clone(cs))
			}
			return m
		})
		ser, err := c.queryRangeRouted(ctx, mq, start, end, step)
		out = append(out, ser...)
		if firstErr == nil {
			firstErr = err
		}
	}
	return out, firstErr
}

// naSeg is a stretch of a range query's steps with one choice of readers.
type naSeg struct {
	from, to time.Time
	win      map[string]map[string]string
}

// naMarkQuery: which readers were writing, per step (as the refresh reads it now).
const naMarkQuery = `max by (cluster, prefer, sanset_source, kinds) (last_over_time(sanset_ontap_direct_info[15m]))`

var (
	naSegMu    sync.Mutex
	naSegCache = map[string]naSegEntry{}
)

type naSegEntry struct {
	at   time.Time
	segs []naSeg
}

// naSegTTL: a page's charts share one marker read.
const naSegTTL = time.Minute

// netAppSegments reads the readers' markers over [start, end] at step and
// cuts the steps into stretches of one choice of readers (Harvest's kinds as
// the last refresh saw them). ok false: the markers could not be read (the
// caller uses today's choice throughout, as before).
func (c *VMClient) netAppSegments(ctx context.Context, st *naDirectState, start, end time.Time, step time.Duration) ([]naSeg, bool) {
	key := strconv.FormatInt(start.Unix(), 10) + "/" + strconv.FormatInt(end.Unix(), 10) + "/" + step.String()
	now := time.Now()
	naSegMu.Lock()
	if e, ok := naSegCache[key]; ok && now.Sub(e.at) < naSegTTL {
		naSegMu.Unlock()
		return e.segs, true
	}
	naSegMu.Unlock()
	marks, err := c.mainFor().queryRangeSplit(ctx, naMarkQuery, start, end, step)
	if err != nil {
		return nil, false
	}
	segs := netAppSegmentsOf(marks, st.harvestHas, st.harvestErr, start, end, step)
	naSegMu.Lock()
	if len(naSegCache) > 256 {
		for k, e := range naSegCache {
			if now.Sub(e.at) >= naSegTTL {
				delete(naSegCache, k)
			}
		}
		if len(naSegCache) > 256 {
			clear(naSegCache)
		}
	}
	naSegCache[key] = naSegEntry{at: now, segs: segs}
	naSegMu.Unlock()
	return segs, true
}

// netAppSegmentsOf picks the readers at every step the markers answer for
// (steps with no marker: Harvest's) and joins equal neighbours.
func netAppSegmentsOf(marks []Series, harvestHas map[string]map[string]bool, harvestErr bool, start, end time.Time, step time.Duration) []naSeg {
	at := map[int64][]Series{} // step -> markers with a point there
	ts := map[int64]bool{}
	for _, m := range marks {
		for _, p := range m.Points {
			t := int64(p[0])
			ts[t] = true
			at[t] = append(at[t], Series{Labels: m.Labels})
		}
	}
	// The steps of the answer: VictoriaMetrics' own when it answered,
	// else start, start+step, ... (no marker anywhere: Harvest throughout).
	if len(ts) == 0 {
		return []naSeg{{from: start, to: end, win: nil}}
	}
	// Fill the steps between with no marker (Harvest's) on the answer's grid.
	var first, last int64 = math.MaxInt64, math.MinInt64
	for t := range ts {
		first, last = min(first, t), max(last, t)
	}
	sec := int64(step / time.Second)
	if sec <= 0 {
		sec = 1
	}
	for t := first - sec; t >= start.Unix(); t -= sec {
		ts[t] = true
	}
	for t := last + sec; t <= end.Unix(); t += sec {
		ts[t] = true
	}
	for t := first; t <= last; t += sec {
		ts[t] = true
	}
	steps := make([]int64, 0, len(ts))
	for t := range ts {
		steps = append(steps, t)
	}
	slices.Sort(steps)
	var segs []naSeg
	for _, t := range steps {
		w, _ := pickNetAppFeeds(markCands(at[t]), harvestHas, harvestErr)
		tt := time.Unix(t, 0)
		if n := len(segs); n > 0 && sameWin(segs[n-1].win, w) {
			segs[n-1].to = tt
			continue
		}
		segs = append(segs, naSeg{from: tt, to: tt, win: w})
	}
	// The ends stretch to the asked range (the first and last steps are the
	// answer's, which VictoriaMetrics may have aligned).
	if len(segs) > 0 {
		if start.Before(segs[0].from) {
			segs[0].from = start
		}
		if end.After(segs[len(segs)-1].to) {
			segs[len(segs)-1].to = end
		}
	}
	return segs
}

// sameWin: the same non-Harvest readers win the same clusters and kinds.
func sameWin(a, b map[string]map[string]string) bool {
	return winKey(a) == winKey(b)
}

func winKey(w map[string]map[string]string) string {
	var ks []string
	for c, kinds := range w {
		for k, f := range kinds {
			if f != "" {
				ks = append(ks, c+"/"+k+"="+f)
			}
		}
	}
	sort.Strings(ks)
	return strings.Join(ks, ";")
}

// mergeSeries joins the stretches' answers: series of one label set become
// one, points in time order (a step answered twice keeps the first).
func mergeSeries(ser []Series) []Series {
	idx := map[string]int{}
	var out []Series
	for _, s := range ser {
		k := labelsKey(s.Labels)
		i, ok := idx[k]
		if !ok {
			idx[k] = len(out)
			out = append(out, Series{Labels: s.Labels, Points: slices.Clone(s.Points)})
			continue
		}
		out[i].Points = append(out[i].Points, s.Points...)
	}
	for i := range out {
		p := out[i].Points
		sort.SliceStable(p, func(a, b int) bool { return p[a][0] < p[b][0] })
		out[i].Points = slices.CompactFunc(p, func(a, b [2]float64) bool { return a[0] == b[0] })
	}
	return out
}

func labelsKey(l map[string]string) string {
	ks := make([]string, 0, len(l))
	for k, v := range l {
		ks = append(ks, k+"\x00"+v)
	}
	sort.Strings(ks)
	return strings.Join(ks, "\x01")
}

// AddHarvestMatchers adds matchers (`a="x",b=~"y"`) to every selector of a
// Harvest metric in q: lun_total_ops[5m] becomes lun_total_ops{m}[5m],
// volume_size{cluster="c"} becomes volume_size{m,cluster="c"}, and a
// {__name__=~"lun_.*"} selector gets them too. Label lists, strings,
// function names and other metrics are left alone.
func AddHarvestMatchers(q, m string) string {
	return AddHarvestMatchersFunc(q, func(string) string { return m })
}

// AddHarvestMatchersFunc is AddHarvestMatchers with the matchers chosen per
// selector by its metric name (the first Harvest name a {__name__...}
// selector names).
func AddHarvestMatchersFunc(q string, mf func(name string) string) string {
	var b strings.Builder
	b.Grow(len(q) + 64)
	last := 0
	insertAt := func(pos int, text string) {
		b.WriteString(q[last:pos])
		b.WriteString(text)
		last = pos
	}
	for i := 0; i < len(q); i++ {
		ch := q[i]
		switch {
		case ch == '"' || ch == '\'' || ch == '`':
			i = skipQuoted(q, i)
			continue
		case ch == '{':
			end := skipGroup(q, i, '{', '}')
			harvest := ""
			for _, w := range nameMatcher(q[i+1 : end]) {
				if hasHarvestPrefix(w) && harvest == "" {
					harvest = w
				}
			}
			if harvest != "" {
				insertAt(i+1, mf(harvest)+",")
			}
			i = end
			continue
		case ch == '[':
			i = skipGroup(q, i, '[', ']')
			continue
		case ch == '#':
			for i < len(q) && q[i] != '\n' {
				i++
			}
			continue
		}
		if !isIdent(ch) || (i > 0 && isIdent(q[i-1])) {
			continue
		}
		j := i
		for j < len(q) && isIdent(q[j]) {
			j++
		}
		w := q[i:j]
		k := j
		for k < len(q) && (q[k] == ' ' || q[k] == '\t' || q[k] == '\n' || q[k] == '\r') {
			k++
		}
		nextParen := k < len(q) && q[k] == '('
		switch {
		case ch >= '0' && ch <= '9':
		case labelListKeywords[strings.ToLower(w)]:
			if nextParen {
				j = skipGroup(q, k, '(', ')') + 1
			}
		case nextParen:
		case hasHarvestPrefix(w):
			if k < len(q) && q[k] == '{' {
				end := skipGroup(q, k, '{', '}')
				body := strings.TrimSpace(q[k+1 : end])
				sep := ","
				if body == "" {
					sep = ""
				}
				insertAt(k+1, mf(w)+sep)
				j = end + 1
			} else {
				insertAt(j, "{"+mf(w)+"}")
			}
		}
		i = j - 1
	}
	b.WriteString(q[last:])
	return b.String()
}

// HarvestHas says whether Harvest delivers this kind of data for a cluster
// now (as the last refresh read it). A direct reader skips what Harvest has
// (Gilad 2026-12-13: take from NetApp directly only what Harvest lacks). Not
// known yet, or Harvest unreadable: false, so the direct reader pulls it.
func HarvestHas(cluster, kind string) bool {
	st := naDirect.Load()
	if st == nil || !st.read || st.harvestErr || cluster == "" {
		return false
	}
	for c, ks := range st.harvestHas {
		if ks[kind] && strings.EqualFold(c, cluster) {
			return true
		}
	}
	return false
}

// SetNetAppHarvestHas sets what Harvest has per cluster and kind, as a
// refresh would (tests of the direct readers; nil clears it).
func SetNetAppHarvestHas(has map[string]map[string]bool) {
	if has == nil {
		naDirect.Store(nil)
		return
	}
	naDirect.Store(&naDirectState{on: true, read: true, harvest: true, harvestHas: has, at: time.Now()})
}

// QueryNetAppDirect runs a Harvest-shaped query on the direct readers'
// series only (sanset_source not empty), in SANset's own store, never split
// or routed to Harvest's database: the cross-fill of what Harvest lacks
// (serials, LUN maps, LIFs) reads it (ontap.FromHarvest).
func (c *VMClient) QueryNetAppDirect(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error) {
	if !netAppDirectOn() {
		return nil, nil
	}
	mq := AddHarvestMatchersFunc(q, func(string) string { return DirectSourceLabel + `!=""` })
	ctx = context.WithValue(ctx, naNoSplitKey{}, true)
	ser, err := c.mainFor().queryRangeSplit(ctx, mq, start, end, step)
	qualifyNetAppSeries(ser)
	if naEx.Load() != nil {
		ser = dropNetAppExcluded(ctx, ser)
	}
	return ser, err
}
