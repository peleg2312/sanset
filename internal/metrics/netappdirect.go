package metrics

import (
	"context"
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
}

var (
	naDirect   atomic.Pointer[naDirectState]
	naDirectMu sync.Mutex // one refresh at a time
	// naDirectBusy: a refresh behind a query is running.
	naDirectBusy atomic.Bool
)

// SetNetAppDirect says whether any NetApp source (ontap-rest) is configured (each config load).
func SetNetAppDirect(on bool) {
	old := naDirect.Load()
	st := &naDirectState{on: on}
	if old != nil {
		st.read, st.win, st.why, st.harvest, st.at = old.read, old.win, old.why, old.harvest, old.at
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
var netAppRank = map[string]int{DirectSourceValue: 0, "aiqum": 10, "": 20, "console": 30}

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
	naDirectMu.Lock()
	defer naDirectMu.Unlock()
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
	win := map[string]map[string]string{}
	why := map[string]map[string]string{}
	for c, cs := range cands {
		hk := harvestHas[c]
		if herr != nil && hk == nil {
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
	st := &naDirectState{on: true, read: true, win: win, why: why, harvest: herr != nil || harvestAny, at: now}
	if old := naDirect.Load(); old != nil {
		st.on = old.on
	}
	naDirect.Store(st)
	return nil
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
	// by feed -> kind -> clusters it wins
	byFeed := map[string]map[string][]string{}
	others := map[string][]string{} // kind -> clusters some non-Harvest feed wins
	if st != nil {
		for cl, kinds := range st.win {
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
	if st == nil || !st.read || st.harvest || len(feeds) == 0 {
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
