package metrics

import (
	"context"
	"regexp"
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
	on      bool            // an ontap-rest source is configured
	read    bool            // refreshed at least once
	direct  map[string]bool // clusters read from the direct series
	harvest bool            // Harvest has any series at all (else its half is skipped)
	at      time.Time
}

var (
	naDirect   atomic.Pointer[naDirectState]
	naDirectMu sync.Mutex // one refresh at a time
	// naDirectBusy: a refresh behind a query is running.
	naDirectBusy atomic.Bool
)

// SetNetAppDirect says whether any ontap-rest source is configured (each config load).
func SetNetAppDirect(on bool) {
	old := naDirect.Load()
	st := &naDirectState{on: on}
	if old != nil {
		st.read, st.direct, st.harvest, st.at = old.read, old.direct, old.harvest, old.at
	}
	naDirect.Store(st)
}

// NetAppDirectClusters lists the clusters read directly, sorted (Sources page, probe).
func NetAppDirectClusters() []string {
	st := naDirect.Load()
	if st == nil {
		return nil
	}
	out := make([]string, 0, len(st.direct))
	for c := range st.direct {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

func netAppDirectOn() bool {
	st := naDirect.Load()
	return st != nil && st.on
}

// directRefreshEvery: how stale the cluster split may get before a query refreshes it.
const directRefreshEvery = 5 * time.Minute

// RefreshNetAppDirect reads, with two small queries, which clusters are read
// directly (and with which preference) and whether Harvest has any series.
func RefreshNetAppDirect(ctx context.Context, q *VMClient, now time.Time) error {
	if !netAppDirectOn() {
		return nil
	}
	naDirectMu.Lock()
	defer naDirectMu.Unlock()
	main := q.mainFor()
	marks, err := main.queryRangeSplit(ctx, `max by (cluster, prefer) (last_over_time(sanset_ontap_direct_info[15m]))`, now, now, time.Minute)
	if err != nil {
		return err
	}
	hv, herr := q.queryRangeRouted(ctx, `group by (cluster) (last_over_time({__name__=~"volume_labels|node_labels|aggr_labels",sanset_source=""}[2h]))`, now, now, time.Minute)
	harvestHas := map[string]bool{}
	for _, s := range hv {
		if c := s.Labels["cluster"]; c != "" {
			harvestHas[c] = true
		}
	}
	direct := map[string]bool{}
	for _, s := range marks {
		c := s.Labels["cluster"]
		if c == "" {
			continue
		}
		if s.Labels["prefer"] == "harvest" && (harvestHas[c] || herr != nil) {
			continue
		}
		direct[c] = true
	}
	st := &naDirectState{on: true, read: true, direct: direct, harvest: herr != nil || len(harvestHas) > 0, at: now}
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

// queryNetAppSplit runs a Harvest query as the direct half and the Harvest half.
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
	var re string
	if st != nil && len(st.direct) > 0 {
		names := make([]string, 0, len(st.direct))
		for n := range st.direct {
			names = append(names, regexp.QuoteMeta(n))
		}
		sort.Strings(names)
		re = strconv.Quote(strings.Join(names, "|"))
	}
	var out []Series
	var firstErr error
	if re != "" {
		ser, err := c.mainFor().queryRangeSplit(ctx, AddHarvestMatchers(q, DirectSourceLabel+`="`+DirectSourceValue+`",cluster=~`+re), start, end, step)
		out = append(out, ser...)
		firstErr = err
	}
	if st == nil || !st.read || st.harvest || re == "" {
		m := DirectSourceLabel + `=""`
		if re != "" {
			m += `,cluster!~` + re
		}
		ser, err := c.queryRangeRouted(ctx, AddHarvestMatchers(q, m), start, end, step)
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
			harvest := false
			for _, w := range nameMatcher(q[i+1 : end]) {
				if hasHarvestPrefix(w) {
					harvest = true
				}
			}
			if harvest {
				insertAt(i+1, m+",")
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
				insertAt(k+1, m+sep)
				j = end + 1
			} else {
				insertAt(j, "{"+m+"}")
			}
		}
		i = j - 1
	}
	b.WriteString(q[last:])
	return b.String()
}
