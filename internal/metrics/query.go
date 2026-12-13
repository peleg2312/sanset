package metrics

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/peleg2312/sanset/internal/config"
)

// VMClient queries VictoriaMetrics through vmauth (Prometheus query API), or
// a VictoriaMetrics the site already runs (docs/deploy.md, external metrics).
// The API uses it for latency charts, the gap checker for sample counts.
type VMClient struct {
	URL    string // e.g. http://vmauth:8427
	Client *http.Client
	// Auth, when set, adds credentials to every query (basic auth for an
	// external VictoriaMetrics behind vmauth or a proxy).
	Auth func(*http.Request)
	// Direct, when set, answers every query in process instead of over HTTP
	// (the browser demo's fake metrics: no JSON round trip on one thread).
	Direct interface {
		QueryRange(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error)
	}
	// Routes, when set, sends queries to the database chosen on the
	// Settings screen (external VictoriaMetrics, Harvest's own database).
	Routes *Routes
	// MaxConcurrent caps this process's queries in flight to URL at once
	// (every VMClient with the same URL shares the cap). 0 means
	// DefaultMaxConcurrentQueries. Set lower for a VictoriaMetrics SANset
	// does not own (the site's own, Harvest's), whose query slots its
	// Grafana needs too.
	MaxConcurrent int
	// MaxQueryLen is the longest query sent in one piece; a longer one is
	// cut into parts on its longest name list (splitQuery). 0 means
	// DefaultMaxQueryLen (VictoriaMetrics' -search.maxQueryLen); <0 never cuts.
	MaxQueryLen int
	// NoCache sends nocache=1: the answer is computed from the stored samples,
	// never from VictoriaMetrics' rollup result cache. The gap checker needs
	// it: a refill writes samples hours old, and a cached answer for that
	// range (kept for everything older than -search.cacheTimestampOffset,
	// 5 min) still shows the hole, so the gap alert stayed after the refill.
	NoCache bool
	// Replica, when set, sends reads to the freshest VictoriaMetrics replica
	// (replicas.go). Nil: reads go to URL as before.
	Replica *ReplicaPicker
	// After, when set, rewrites every answer (a game day's practice view,
	// internal/gameday): the client copy that carries it serves one player only.
	After func(q string, ser []Series, start, end time.Time, step time.Duration) []Series
}

// DefaultMaxConcurrentQueries is the per-process cap on queries to one
// VictoriaMetrics. VictoriaMetrics runs 2 x cores (at most 16) at once and
// queues the rest for 10 s; 3 api replicas at 6 each stay within that.
const DefaultMaxConcurrentQueries = 6

// ExternalMaxConcurrentQueries is the cap for a VictoriaMetrics SANset only
// reads (Settings > Metrics: the site's own, or Harvest's): 3 replicas at 3
// each leave most slots to the owner.
const ExternalMaxConcurrentQueries = 3

var (
	slotsMu sync.Mutex
	slots   = map[string]chan struct{}{}
)

// querySlot waits for a free query slot to url; release it when the answer is read.
func querySlot(ctx context.Context, url string, n int) (func(), error) {
	if n <= 0 {
		n = DefaultMaxConcurrentQueries
	}
	slotsMu.Lock()
	ch := slots[url]
	if ch == nil || cap(ch) != n {
		if ch == nil || len(ch) == 0 { // resize only when idle; else keep the old cap
			ch = make(chan struct{}, n)
			slots[url] = ch
		}
	}
	slotsMu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// NewVMClient builds a client for url with the optional read credentials
// and CA of r. Reads only: it never calls a write path.
func NewVMClient(url string, r config.MetricsRead) (*VMClient, error) {
	c := &VMClient{URL: strings.TrimRight(url, "/")}
	if r.CAFile != "" || r.InsecureSkipVerify || strings.HasPrefix(url, "https://") {
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: r.InsecureSkipVerify}
		if r.CAFile != "" {
			pem, err := os.ReadFile(r.CAFile)
			if err != nil {
				return nil, fmt.Errorf("metrics: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("metrics: no certificates in %s", r.CAFile)
			}
			tlsCfg.RootCAs = pool
		}
		// No client Timeout: each query is bounded by its context (see
		// QueryRange), so a long job such as the 28-day baseline can run longer.
		c.Client = &http.Client{Transport: &http.Transport{Proxy: nil, TLSClientConfig: tlsCfg}}
	}
	if r.BearerTokenFile != "" {
		tokFile := r.BearerTokenFile
		c.Auth = func(req *http.Request) {
			tok, _ := os.ReadFile(tokFile) // read each call: a rotated Secret applies at once
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
		}
	} else if r.Username != "" || r.PasswordFile != "" {
		user, pwFile := r.Username, r.PasswordFile
		c.Auth = func(req *http.Request) {
			// Read on each call so a rotated Secret takes effect without a restart.
			pw, _ := os.ReadFile(pwFile)
			req.SetBasicAuth(user, strings.TrimRight(string(pw), "\r\n"))
		}
	}
	return c, nil
}

// defaultClient is shared by every VMClient without its own Client, so the
// process keeps one pool of keep-alive connections to vmauth. A client per
// query left a Transport (and its idle connections and file descriptors)
// behind on every call. It has no Timeout: the context of each query is
// the deadline (DefaultQueryTimeout when it has none).
var defaultClient = &http.Client{
	Transport: &http.Transport{
		Proxy:               nil, // dark site: never through a proxy
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
	},
}

// Routes picks the database for a query; set again on every config reload.
// Main (an external VictoriaMetrics) takes every query; Harvest (the
// database Harvest writes to, read only) takes queries on Harvest metrics.
type Routes struct{ p atomic.Pointer[routeSet] }

type routeSet struct{ main, harvest *VMClient }

// Set changes the targets; nil keeps the client's own URL.
func (r *Routes) Set(main, harvest *VMClient) { r.p.Store(&routeSet{main, harvest}) }

// Pick is the client a query goes to, or nil for the caller's own URL.
func (r *Routes) Pick(q string) *VMClient {
	if r == nil {
		return nil
	}
	s := r.p.Load()
	if s == nil {
		return nil
	}
	if s.harvest != nil && IsHarvestQuery(q) {
		return s.harvest
	}
	return s.main
}

// harvestPrefixes are the ONTAP object names Harvest prefixes its metrics
// with (lun_labels, volume_size, snapmirror_lag_time...). SANset's own
// metrics all start with sanset_. fc_lif_ is SANset's own Harvest template
// (fc_lif_labels, docs/sources.md): it lives where Harvest writes too.
var harvestPrefixes = []string{"lun_", "volume_", "aggr_", "namespace_", "qos_", "fcp_", "fc_lif_", "iscsi_lif_", "nvmf_lif_", "headroom_",
	"snapmirror_", "ems_", "node_", "wafl_", "lif_", "svm_", "cluster_", "nvme_lif_", "disk_", "environment_sensor_", "poller_", "metadata_"}

// IsHarvestQuery reports whether a PromQL query reads a Harvest metric: a
// metric name in selector position with a Harvest prefix. Label names are
// not metric names: the lists after by, without, on, ignoring, group_left
// and group_right, and everything inside {...} (except a __name__ matcher)
// and [...] are skipped, as are function names (an identifier before "(").
// A query that also reads any sanset_ metric stays on the main database:
// SANset's own series are never read from Harvest's.
func IsHarvestQuery(q string) bool {
	harvest, sanset := false, false
	name := func(w string) {
		switch {
		case strings.HasPrefix(w, "sanset_"):
			sanset = true
		case hasHarvestPrefix(w):
			harvest = true
		}
	}
	for i := 0; i < len(q); i++ {
		ch := q[i]
		switch {
		case ch == '"' || ch == '\'' || ch == '`':
			i = skipQuoted(q, i)
			continue
		case ch == '{':
			end := skipGroup(q, i, '{', '}')
			for _, w := range nameMatcher(q[i+1 : end]) {
				name(w)
			}
			i = end
			continue
		case ch == '[':
			i = skipGroup(q, i, '[', ']')
			continue
		case ch == '#': // comment to end of line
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
		case ch >= '0' && ch <= '9': // number or duration
		case labelListKeywords[strings.ToLower(w)]:
			if nextParen {
				j = skipGroup(q, k, '(', ')') + 1
			}
		case nextParen: // function or aggregation
		default:
			name(w)
		}
		i = j - 1
	}
	return harvest && !sanset
}

// labelListKeywords take a list of label names in parentheses.
var labelListKeywords = map[string]bool{"by": true, "without": true, "on": true, "ignoring": true, "group_left": true, "group_right": true}

func hasHarvestPrefix(w string) bool {
	for _, p := range harvestPrefixes {
		if strings.HasPrefix(w, p) {
			return true
		}
	}
	return false
}

// skipQuoted returns the index of the quote closing the string at q[i].
func skipQuoted(q string, i int) int {
	quote := q[i]
	for i++; i < len(q); i++ {
		if q[i] == '\\' && quote != '`' {
			i++
		} else if q[i] == quote {
			return i
		}
	}
	return len(q)
}

// skipGroup returns the index of the bracket closing the one at q[i],
// skipping quoted strings and nested brackets of the same kind.
func skipGroup(q string, i int, open, close byte) int {
	depth := 0
	for ; i < len(q); i++ {
		switch q[i] {
		case '"', '\'', '`':
			i = skipQuoted(q, i)
		case open:
			depth++
		case close:
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return len(q)
}

// nameMatcher returns the metric names a __name__ matcher in a {...} body
// selects: the value of __name__="x", or each alternative of
// __name__=~"a|b" (its leading name part: "lun_.*" gives "lun_"). Negative
// matchers select no names. iomix and the NetApp diagnosis read Harvest's
// series this way, so they must route to Harvest's database too.
func nameMatcher(body string) []string {
	var out []string
	for _, m := range strings.Split(body, ",") {
		k, v, ok := strings.Cut(m, "=")
		if !ok || strings.TrimSpace(k) != "__name__" {
			continue
		}
		re := strings.HasPrefix(v, "~")
		v = strings.TrimSpace(strings.TrimPrefix(v, "~"))
		if len(v) < 2 || (v[0] != '"' && v[0] != '\'' && v[0] != '`') || v[len(v)-1] != v[0] {
			continue
		}
		v = v[1 : len(v)-1]
		if !re {
			out = append(out, v)
			continue
		}
		for _, alt := range strings.Split(v, "|") {
			alt = strings.TrimLeft(alt, "^(")
			n := 0
			for n < len(alt) && isIdent(alt[n]) {
				n++
			}
			if n > 0 {
				out = append(out, alt[:n])
			}
		}
	}
	return out
}

func isIdent(c byte) bool {
	return c == '_' || c == ':' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// Series is one time series: its labels and [unix seconds, value] points.
type Series struct {
	Labels map[string]string
	Points [][2]float64
}

type noCacheKey struct{}

// WithNoCache makes every query under ctx skip VictoriaMetrics' answer cache
// (nocache=1), whichever client or route answers it: a chart asks again
// this way when its cached answer came back short.
func WithNoCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, noCacheKey{}, true)
}

// DefaultQueryTimeout bounds a query whose context has no deadline.
const DefaultQueryTimeout = 30 * time.Second

// QueryRange runs a PromQL range query. It is sent as a POST form: the API
// builds selectors of hundreds of VM names, and a GET URL of 10+ KB is
// rejected by vmauth and proxies. The query carries VictoriaMetrics'
// timeout parameter, set to what is left of ctx's deadline, so the server
// stops work whose answer nobody would read.
func (c *VMClient) QueryRange(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error) {
	if qc := queryCacheOf(ctx); qc != nil {
		inner := context.WithValue(ctx, qcKey{}, (*QueryCache)(nil)) // a routed client asks once, uncached
		return qc.get(ctx, c, q, start, end, step, func() ([]Series, error) { return c.queryRange0(inner, q, start, end, step) })
	}
	return c.queryRange0(ctx, q, start, end, step)
}

func (c *VMClient) queryRange0(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error) {
	harvest := IsHarvestQuery(q)
	if harvest {
		q = netAppSiteQuery(q) // clusters held at two sites (netappsites.go)
	}
	q = pfSiteQuery(q)  // PowerFlex systems of one name at two sites (pfsites.go)
	q = ucsSiteQuery(q) // UCS domains of one name on two Centrals (ucssites.go)
	var ser []Series
	var err error
	if harvest && c.Direct == nil && netAppDirectOn() && ctx.Value(naNoSplitKey{}) == nil { // NetApp clusters read directly (netappdirect.go)
		ser, err = c.queryNetAppSplit(ctx, q, start, end, step)
	} else {
		ser, err = c.queryRangeRouted(ctx, q, start, end, step)
	}
	qualifyPFSeries(ser)
	if strings.Contains(q, "sanset_ucs_") {
		qualifyUCSSeries(ser)
	}
	if naEx.Load() != nil && harvest { // excluded NetApp clusters and SVMs (netappexclude.go)
		ser = dropNetAppExcluded(ctx, ser)
	}
	if harvest {
		qualifyNetAppSeries(ser)
	}
	if c.After != nil && err == nil {
		ser = c.After(q, ser, start, end, step)
	}
	return ser, err
}

func (c *VMClient) queryRangeRouted(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error) {
	if c.Direct != nil {
		return c.Direct.QueryRange(ctx, q, start, end, step)
	}
	if t := c.Routes.Pick(q); t != nil && t != c {
		return t.QueryRange(ctx, q, start, end, step)
	}
	if IsHarvestQuery(q) { // Harvest's vserver label (harvestsvm.go)
		ser, err := c.queryRangeSplit(ctx, HarvestSVMQuery(q), start, end, step)
		normalizeSVM(ser)
		return ser, err
	}
	return c.queryRangeSplit(ctx, q, start, end, step)
}

// queryRangeSplit sends q, cut into shorter queries when it is too long.
func (c *VMClient) queryRangeSplit(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error) {
	limit := c.MaxQueryLen
	if limit == 0 {
		limit = DefaultMaxQueryLen
	}
	if parts := splitQuery(q, limit); len(parts) > 1 {
		if n := partsParallelOf(ctx); n > 1 {
			return c.queryParts(ctx, parts, n, start, end, step)
		}
		// One after another: the parts are a page's one query, and the
		// site's VictoriaMetrics has few query slots to spare.
		var out []Series
		for _, p := range parts {
			s, err := c.queryRange(ctx, p, start, end, step)
			if err != nil {
				return nil, err
			}
			out = append(out, s...)
		}
		return out, nil
	}
	return c.queryRange(ctx, q, start, end, step)
}

// freshWindow is how far back samples may still land after a chart asked
// for that time: SANset stores the source's own time (Aria sample time,
// Unisphere interval end), 5-15 minutes old when it arrives.
// VictoriaMetrics caches answers for times older than its
// -search.cacheTimestampOffset (5 min by default), so a chart asked before
// those samples landed kept missing them. Any VictoriaMetrics, the site's own
// included, must work with its default flags.
const freshWindow = 45 * time.Minute

// FreshSplit turns the two-part ask on (default). Tests whose fake
// VictoriaMetrics counts queries and keeps no cache turn it off.
var FreshSplit atomic.Bool

func init() { FreshSplit.Store(true) }

// queryRange sends one query. A range ending in the last freshWindow is
// asked in two parts on the same step grid: the older part from the answer
// cache (every sample in it has landed), the recent part with nocache=1
// (a few points, computed from the stored samples). Same answer as one
// query, never a stale cached end.
func (c *VMClient) queryRange(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error) {
	if b, ok := freshCut(start, end, step, time.Now()); ok && FreshSplit.Load() && !c.NoCache && ctx.Value(noCacheKey{}) == nil {
		old, err := c.queryRange1(ctx, q, start, b, step)
		if err != nil {
			return nil, err
		}
		recent, err := c.queryRange1(WithNoCache(ctx), q, b.Add(step), end, step)
		if err != nil {
			return nil, err
		}
		return joinSeries(old, recent), nil
	}
	return c.queryRange1(ctx, q, start, end, step)
}

// freshCut is the last point on the grid start + k*step at least
// freshWindow before now, when the range reaches into the fresh window and
// has a point before it. A range wholly inside the window is not cut: its
// points are all newer than freshWindow, and only the API's short-answer
// retry asks it past the cache.
func freshCut(start, end time.Time, step time.Duration, now time.Time) (time.Time, bool) {
	if step <= 0 || !end.After(now.Add(-freshWindow)) {
		return time.Time{}, false
	}
	k := now.Add(-freshWindow).Sub(start) / step
	if k < 1 {
		return time.Time{}, false
	}
	b := start.Add(k * step)
	if b.Add(step).After(end) {
		return time.Time{}, false
	}
	return b, true
}

// joinSeries appends the recent part's points to the older part's series
// of the same labels (points after the older part's last only).
func joinSeries(old, recent []Series) []Series {
	idx := make(map[string]int, len(old))
	for i, s := range old {
		idx[labelKey(s.Labels)] = i
	}
	for _, s := range recent {
		i, ok := idx[labelKey(s.Labels)]
		if !ok {
			old = append(old, s)
			idx[labelKey(s.Labels)] = len(old) - 1
			continue
		}
		last := math.Inf(-1)
		if n := len(old[i].Points); n > 0 {
			last = old[i].Points[n-1][0]
		}
		for _, p := range s.Points {
			if p[0] > last {
				old[i].Points = append(old[i].Points, p)
			}
		}
	}
	return old
}

func labelKey(l map[string]string) string {
	keys := make([]string, 0, len(l))
	for k := range l {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte(0)
		b.WriteString(l[k])
		b.WriteByte(1)
	}
	return b.String()
}

// queryRange1 sends one query as asked.
func (c *VMClient) queryRange1(ctx context.Context, q string, start, end time.Time, step time.Duration) ([]Series, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultQueryTimeout)
		defer cancel()
	}
	v := url.Values{
		"query":   {q},
		"start":   {strconv.FormatInt(start.Unix(), 10)},
		"end":     {strconv.FormatInt(end.Unix(), 10)},
		"step":    {strconv.Itoa(int(step.Seconds())) + "s"},
		"timeout": {queryTimeout(ctx, time.Now())},
		// A VictoriaMetrics cluster (the site's own) answers with the series
		// of the storage nodes it reached when one is down, marked
		// "isPartial". SANset reads a missing series as "no I/O", "idle",
		// "gap": a partial answer must be an error, never data. Single-node
		// VictoriaMetrics and Prometheus ignore the parameter.
		"deny_partial_response": {"1"},
	}
	if c.NoCache || ctx.Value(noCacheKey{}) != nil {
		v.Set("nocache", "1")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+c.Replica.Prefix()+"/api/v1/query_range", strings.NewReader(v.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c.Auth != nil {
		c.Auth(req)
	}
	hc := c.Client
	if hc == nil {
		hc = defaultClient
	}
	release, err := querySlot(ctx, c.URL, c.MaxConcurrent)
	if err != nil {
		return nil, err
	}
	defer release()
	resp, err := hc.Do(req)
	if err != nil {
		c.Replica.Fail()
		return nil, notAnswering(c.URL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 && resp.StatusCode != http.StatusServiceUnavailable {
		c.Replica.Fail()
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
		// VictoriaMetrics' query queue is full: say so instead of decoding.
		return nil, fmt.Errorf("metrics: %s is busy (HTTP %d); SANset waits and asks again later", c.URL, resp.StatusCode)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("metrics: HTTP %d from %s: check the metrics username and password", resp.StatusCode, c.URL)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, answerError(c.URL, resp.StatusCode, resp.Body)
	}
	var body struct {
		Status    string `json:"status"`
		Error     string `json:"error"`
		IsPartial bool   `json:"isPartial"`
		Data      struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Values points            `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	br := bufio.NewReader(resp.Body)
	if err := notJSON(br, resp); err != nil {
		return nil, err
	}
	if err := json.NewDecoder(br).Decode(&body); err != nil {
		return nil, fmt.Errorf("metrics: HTTP %d: %w", resp.StatusCode, err)
	}
	if body.Status != "success" {
		return nil, limitError(hostOf(c.URL), resp.StatusCode, body.Error)
	}
	if body.IsPartial {
		// An older vmselect that does not know deny_partial_response.
		return nil, fmt.Errorf("metrics: %s answered with part of the data (a storage node is down); SANset does not use partial answers", c.URL)
	}
	out := make([]Series, 0, len(body.Data.Result))
	for _, r := range body.Data.Result {
		if r.Values == nil {
			r.Values = points{}
		}
		out = append(out, Series{Labels: r.Metric, Points: r.Values})
	}
	return out, nil
}

// unreachableError is a metrics database that did not answer, in words a page can show: the pages print
// the reason, and Go's own text (Post "http://vmauth:8427/api/v1/query_range": dial tcp 10.0.0.5:8427:
// connect: connection refused), repeated once per query, filled the screen.
type unreachableError struct {
	host, why string
	err       error
}

func (e *unreachableError) Error() string {
	return "metrics database " + e.host + " is not answering (" + e.why + ")"
}

func (e *unreachableError) Unwrap() error { return e.err }

// notAnswering shortens a transport error of a query to base. A cancelled request (the reader left) is kept as is.
func notAnswering(base string, err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	host := base
	if u, perr := url.Parse(base); perr == nil && u.Host != "" {
		host = u.Host
	}
	var ne net.Error
	why := err.Error()
	var ue *url.Error
	if errors.As(err, &ue) {
		why = ue.Err.Error() // without the method and URL
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
		why = "timed out"
	case errors.Is(err, syscall.ECONNREFUSED):
		why = "connection refused"
	case errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		why = "connection closed"
	default:
		var dns *net.DNSError
		var cert *tls.CertificateVerificationError
		switch {
		case errors.As(err, &dns):
			why = "name not found: " + dns.Name
		case errors.As(err, &cert):
			why = "certificate not trusted"
		}
	}
	return &unreachableError{host: host, why: why, err: err}
}

// queryTimeout is the time left until ctx's deadline as a VictoriaMetrics
// duration: whole seconds, rounded down, at least 1s. ctx must have a deadline.
func queryTimeout(ctx context.Context, now time.Time) string {
	dl, _ := ctx.Deadline()
	return strconv.FormatInt(max(int64(dl.Sub(now)/time.Second), 1), 10) + "s"
}

// points are the [unix seconds, "value"] pairs of one query_range series.
// They decode straight into floats, by hand, one call per series: decoding
// into [][2]any allocated an interface and a string per point, and the
// estate-wide queries return hundreds of thousands of points. Points whose
// value does not parse are skipped.
type points [][2]float64

func (ps *points) UnmarshalJSON(b []byte) error {
	bad := func() error { return fmt.Errorf("metrics: values are not [time, \"value\"] pairs: %.60s", b) }
	b = bytes.TrimSpace(b)
	if string(b) == "null" {
		*ps = nil
		return nil
	}
	if len(b) < 2 || b[0] != '[' || b[len(b)-1] != ']' {
		return bad()
	}
	out := make(points, 0, bytes.Count(b, []byte("]"))-1)
	rest := bytes.TrimSpace(b[1 : len(b)-1])
	for len(rest) > 0 {
		if rest[0] != '[' {
			return bad()
		}
		end := bytes.IndexByte(rest, ']')
		if end < 0 {
			return bad()
		}
		ts, val, ok := bytes.Cut(rest[1:end], []byte(","))
		if !ok {
			return bad()
		}
		rest = bytes.TrimSpace(rest[end+1:])
		if len(rest) > 0 {
			if rest[0] != ',' {
				return bad()
			}
			rest = bytes.TrimSpace(rest[1:])
		}
		t, _ := strconv.ParseFloat(string(bytes.TrimSpace(ts)), 64)
		val = bytes.TrimSpace(val)
		if len(val) < 2 || val[0] != '"' || val[len(val)-1] != '"' {
			continue // values are strings in the Prometheus API
		}
		v, err := strconv.ParseFloat(string(val[1:len(val)-1]), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			// NaN and ±Inf (a ratio over zero I/O) are no value: JSON cannot
			// carry them, and one of them made a whole page fail to encode.
			continue
		}
		out = append(out, [2]float64{t, v})
	}
	*ps = out
	return nil
}

// notJSON is the error for an answer that is not a JSON query answer: the
// plain text vmauth and VictoriaMetrics give for some refusals ("missing
// route", "too long query"), or the HTML page of a proxy or sign-in portal
// (even with 200). Decoding those printed only "invalid character 'T'
// looking for beginning of value". The reason is shown, cut short.
func notJSON(br *bufio.Reader, resp *http.Response) error {
	for {
		b, err := br.Peek(1)
		if err != nil {
			if resp.StatusCode/100 != 2 {
				return fmt.Errorf("metrics: HTTP %d with an empty answer", resp.StatusCode)
			}
			return nil // let the decoder say it
		}
		switch b[0] {
		case ' ', '\t', '\r', '\n':
			_, _ = br.ReadByte()
			continue
		case '{':
			return nil
		}
		break
	}
	head, _ := io.ReadAll(io.LimitReader(br, 512))
	text := strings.Join(strings.Fields(string(head)), " ")
	if b := bytes.TrimSpace(head); len(b) > 0 && b[0] == '<' {
		return fmt.Errorf("metrics: HTTP %d: the answer is a web page, not a query answer (a proxy or sign-in page in front of the metrics database?): %.120s", resp.StatusCode, text)
	}
	return fmt.Errorf("metrics: HTTP %d: %.300s", resp.StatusCode, text)
}

// Own is c without Routes: queries go to c.URL itself (the built-in
// VictoriaMetrics behind vmauth) even when the Settings screen sends every
// other query to an external database.
func (c *VMClient) Own() *VMClient {
	if c == nil {
		return nil
	}
	d := *c
	d.Routes = nil
	return &d
}
