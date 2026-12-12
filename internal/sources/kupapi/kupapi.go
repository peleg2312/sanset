// Package kupapi reads the kuparashit HTTP API: three read-only GETs (esx,
// vm, ds), each covering every vCenter, signed in with a token. The answers
// become one export file per vCenter in collector.kuparashit_dir, the folder
// the topology job reads (kuparashit.Syncer). docs/kuparashit.md.
package kupapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/peleg2312/sanset/internal/config"
	"github.com/peleg2312/sanset/internal/httpx"
	"github.com/peleg2312/sanset/internal/metrics"
	"github.com/peleg2312/sanset/internal/probe"
	"github.com/peleg2312/sanset/internal/sched"
	"github.com/peleg2312/sanset/internal/sources/kuparashit"
)

// Client talks to one kuparashit API.
type Client struct {
	src  config.Source
	http *httpx.Client

	mu sync.Mutex
	// seen: kind -> validators of the download the files on disk were last
	// written from. pending: of this cycle's downloads, moved to seen only
	// when the sync wrote them (Commit), so a 304 never stands for data that
	// was fetched but not written. No items are kept: at site size the three
	// downloads are hundreds of MB.
	seen, pending map[string]*validated
	// NotModified counts downloads the server answered 304 (unchanged).
	NotModified atomic.Int64
	// Validators: whether the server sent ETag or Last-Modified (probe note).
	Validators atomic.Bool
	// answers: kind -> how the last first page came (probe notes).
	answers map[string]Answer
	// fullAt: kind -> when a whole download last came (200, not 304). A
	// fetch asks "changed since?" only for FullEvery after it, so a server
	// whose ETag does not change with its data (or that answers 304 to
	// anything) is read in full a few times a day.
	fullAt map[string]time.Time
	// auto: no header or prefix was set, so a refused token is tried in the
	// other usual forms (authForms) and the one that works is kept (form).
	auto     bool
	form     atomic.Int32
	autoFail time.Time // when every form was last refused (not tried again for an hour)
}

// authForms are the token headers tried, in order, when none was configured
// and the first form ("Authorization: Bearer <token>") is refused. A guess at
// the usual API-key styles; set kuparashit.token_header to pin one.
var authForms = []struct{ Header, Prefix string }{
	{"Authorization", "Bearer "}, {"Authorization", "Token "}, {"Authorization", ""}, {"X-Auth-Token", ""},
	{"X-API-Key", ""}, {"X-Access-Token", ""}, {"Token", ""}, {"X-Token", ""}, {"Api-Key", ""},
}

// AuthForm says which token form is in use, for the probe.
func (c *Client) AuthForm() string {
	f := authForms[c.form.Load()]
	if !c.auto {
		f.Header, f.Prefix = c.src.Kup.TokenHeader, c.src.Kup.Prefix()
	}
	return strings.TrimSpace(f.Header + ": " + strings.TrimSpace(f.Prefix) + " <token>")
}

// FullEvery is how long 304 answers are trusted before a download is asked
// for in full again.
var FullEvery = 6 * time.Hour

// Answer is how one download's first page came: the wait for its headers
// (the server building the answer) and its Content-Encoding.
type Answer struct {
	FirstByte time.Duration
	Encoding  string
	// LastModified is the newest Last-Modified the server gave for this
	// download (200 or 304), zero when it gives none or stamps every answer
	// with the time it was asked (an answer built on request says nothing
	// about how old its data is).
	LastModified time.Time
}

// LastAnswer is how the last fetch of kind came (zero before any).
func (c *Client) LastAnswer(kind string) Answer {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.answers[kind]
}

// validated holds the validators a one-page download came with, so the next
// fetch can ask "changed since?".
type validated struct {
	path, etag, lastMod string
}

// Commit makes this cycle's validators the ones the next fetch sends. Call
// it after the files were written from these downloads.
func (c *Client) Commit() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = map[string]*validated{}
	}
	for k, v := range c.pending {
		if v == nil {
			delete(c.seen, k)
		} else {
			c.seen[k] = v
		}
	}
	c.pending = nil
}

// Discard forgets this cycle's validators (the sync wrote nothing).
func (c *Client) Discard() {
	c.mu.Lock()
	c.pending = nil
	c.mu.Unlock()
}

func (c *Client) setPending(kind string, v *validated) {
	c.mu.Lock()
	if c.pending == nil {
		c.pending = map[string]*validated{}
	}
	c.pending[kind] = v
	c.mu.Unlock()
}

// New builds a client. GET only: no path is allowed a POST.
func New(src config.Source, transport http.RoundTripper) (*Client, error) {
	c := &Client{src: src}
	header, prefix := src.Kup.TokenHeader, src.Kup.Prefix()
	if header == "" {
		header = "Authorization"
	}
	c.auto = strings.EqualFold(header, "Authorization") && src.Kup.TokenPrefix == nil
	var err error
	c.http, err = httpx.New(httpx.Options{
		BaseURL:            src.URL,
		CAFile:             src.CAFile,
		TLSServerName:      src.TLSServerName,
		InsecureSkipVerify: src.InsecureSkipVerify,
		LegacyTLS:          src.TLSLegacy,
		// The downloads are large (hundreds of MB at site size): allow the
		// server time to build them, and any time to send them as long as
		// bytes keep coming; a stalled answer fails (and is tried again).
		// The wait for the first byte is the whole cycle deadline: an export
		// built before it is sent (36k VMs) may need far more than 5 minutes,
		// and one that did not answer in time is not asked again in the same
		// cycle (it would only start the same build twice).
		ResponseHeaderTimeout: headerWait(src),
		NoTimeoutRetry:        true,
		BodyIdleTimeout:       BodyIdleTimeout,
		Budget:                sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Source:                src.Type, Instance: src.Name,
		Retries: src.Budget.RetryCount(),
		Auth: func(r *http.Request) {
			tok, _ := src.Token() // read per request: a rotated token is picked up
			if tok != "" {        // none configured: an API open to the network
				if c.auto {
					f := authForms[c.form.Load()]
					r.Header.Set(f.Header, f.Prefix+tok)
					return
				}
				r.Header.Set(header, prefix+tok)
			}
		},
		Transport: transport,
	})
	return c, err
}

// headerWait is how long a download may take to start answering: the cycle
// deadline, and 5 minutes when the source has no interval (tests).
func headerWait(src config.Source) time.Duration {
	if d := src.Deadline(); d > 0 {
		return d
	}
	return 5 * time.Minute
}

// download stream-decodes one answer (httpx.StreamDecoder).
type download struct {
	kind string
	d    *kuparashit.Download

	prev          *validated // sent as If-None-Match / If-Modified-Since
	status        int
	etag, lastMod string
	date          string        // the answer's Date header
	sent          time.Time     // when the request went out
	firstByte     time.Duration // until its headers came
	encoding      string
}

func (x *download) RequestHeaders() http.Header {
	x.sent = time.Now()
	h := http.Header{}
	if x.prev != nil {
		if x.prev.etag != "" {
			h.Set("If-None-Match", x.prev.etag)
		}
		if x.prev.lastMod != "" {
			h.Set("If-Modified-Since", x.prev.lastMod)
		}
	}
	return h
}

func (x *download) ResponseHeaders(status int, h http.Header) {
	x.status, x.etag, x.lastMod = status, h.Get("ETag"), h.Get("Last-Modified")
	x.encoding = h.Get("Content-Encoding")
	x.date = h.Get("Date")
	if !x.sent.IsZero() {
		x.firstByte = time.Since(x.sent)
	}
}

// dataTime is the answer's Last-Modified, or zero when there is none or it
// is the time of the answer itself (within a minute of Date, or of when it
// came): such a server builds its answer on request.
func (x *download) dataTime() time.Time {
	lm, err := http.ParseTime(x.lastMod)
	if err != nil {
		return time.Time{}
	}
	at := time.Now()
	if d, err := http.ParseTime(x.date); err == nil {
		at = d
	}
	if at.Sub(lm).Abs() < time.Minute {
		return time.Time{}
	}
	return lm
}

func (x *download) DecodeStream(r io.Reader) (err error) {
	x.d, err = kuparashit.ParseDownload(x.kind, r)
	return err
}

// MaxPages bounds how many pages of one download are followed.
const MaxPages = 1000

// Fetch GETs and parses one download (esx, vm or ds). A paged answer (a
// next link) is followed to its end; an answer that announces more items or
// pages than it holds fails, so a first page is never taken for the whole
// estate (the hosts and VMs on the other pages would vanish).
func (c *Client) Fetch(ctx context.Context, kind string) (*kuparashit.Download, error) {
	path := c.src.Kup.Path(kind)
	// A token that cannot be read is said as such: before, the request went
	// out with an empty token and the answer was a bare 401.
	if _, err := c.src.Token(); err != nil {
		return nil, fmt.Errorf("%s download: no token to sign in with: %w", kind, err)
	}
	var all *kuparashit.Download
	seen := map[string]bool{}
	for page := 1; ; page++ {
		var prev *validated
		if page == 1 && !kuparashit.IsFullFetch(ctx) {
			c.mu.Lock()
			if v := c.seen[kind]; v != nil && v.path == path && time.Since(c.fullAt[kind]) < FullEvery {
				prev = v
			}
			c.mu.Unlock()
		}
		d, x, err := c.get(ctx, kind, path, prev)
		if err == nil && page == 1 {
			c.mu.Lock()
			if c.answers == nil {
				c.answers = map[string]Answer{}
			}
			a := Answer{FirstByte: x.firstByte, Encoding: x.encoding, LastModified: x.dataTime()}
			if a.LastModified.IsZero() && x.status == http.StatusNotModified {
				a.LastModified = c.answers[kind].LastModified // a 304 without Last-Modified: unchanged
			}
			c.answers[kind] = a
			if x.status != http.StatusNotModified {
				if c.fullAt == nil {
					c.fullAt = map[string]time.Time{}
				}
				c.fullAt[kind] = time.Now()
			}
			c.mu.Unlock()
			if x.etag != "" || x.lastMod != "" {
				c.Validators.Store(true)
			}
			switch {
			case x.status == http.StatusNotModified && prev != nil:
				// Unchanged since the files were written: no download, no parse.
				c.NotModified.Add(1)
				return &kuparashit.Download{Kind: kind, Unchanged: true}, nil
			case x.status == http.StatusNotModified:
				err = fmt.Errorf("%s download: 304 Not Modified to a request without validators", kind)
			case d != nil && d.Next == "" && (x.etag != "" || x.lastMod != ""):
				c.setPending(kind, &validated{path: path, etag: x.etag, lastMod: x.lastMod})
			default:
				c.setPending(kind, nil)
			}
		}
		if err != nil {
			if page > 1 {
				return nil, fmt.Errorf("%s download, page %d: %w", kind, page, err)
			}
			return nil, err
		}
		if all == nil {
			all = d
		} else {
			all.Merge(d)
		}
		if d.Next == "" {
			if why := all.Incomplete(page); why != "" {
				return nil, errors.New(why)
			}
			return all, nil
		}
		seen[path] = true
		next, err := c.pagePath(path, d.Next)
		if err != nil {
			return nil, fmt.Errorf("%s download: next page: %w", kind, err)
		}
		if seen[next] || page >= MaxPages {
			return nil, fmt.Errorf("%s download: paging does not end (page %d, next %s)", kind, page, next)
		}
		path = next
	}
}

// get reads one page. A token refused (401/403) is read again once after a
// short wait: the token file may have been rotated between two pages.
func (c *Client) get(ctx context.Context, kind, path string, prev *validated) (*kuparashit.Download, *download, error) {
	for try := 0; ; try++ {
		x := &download{kind: kind, prev: prev}
		err := c.http.GetJSON(ctx, path, x)
		var se *httpx.StatusError
		if err != nil && try == 0 && errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden) {
			select {
			case <-ctx.Done():
				return nil, nil, err
			case <-time.After(TokenRetryWait):
			}
			continue
		}
		if err != nil && c.auto && errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden) {
			if x2, ok := c.tryOtherForms(ctx, kind, path, prev); ok {
				return x2.d, x2, nil
			}
		}
		if err != nil && errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden) {
			why := "the token is wrong, expired or lacks access"
			if tok, _ := c.src.Token(); tok == "" {
				why = "no token is configured (token_file or token_env)"
			}
			return nil, nil, fmt.Errorf("the kuparashit API refused the sign-in (HTTP %d, also after a retry): %s; check token_file/token_env and token_header %q: %w",
				se.Code, why, c.src.Kup.TokenHeader, err)
		}
		if err != nil {
			return nil, nil, err
		}
		return x.d, x, nil
	}
}

// tryOtherForms asks again with each other token form (at most once an hour
// after all were refused); the form that is not refused stays in use.
func (c *Client) tryOtherForms(ctx context.Context, kind, path string, prev *validated) (*download, bool) {
	c.mu.Lock()
	recent := time.Since(c.autoFail) < time.Hour
	c.mu.Unlock()
	if recent {
		return nil, false
	}
	first := c.form.Load()
	for i := range authForms {
		if int32(i) == first {
			continue
		}
		c.form.Store(int32(i))
		x := &download{kind: kind, prev: prev}
		err := c.http.GetJSON(ctx, path, x)
		var se *httpx.StatusError
		if err == nil {
			slog.Info("kuparashit: token accepted in another form", "source", c.src.Name, "form", c.AuthForm())
			return x, true
		}
		if !errors.As(err, &se) || se.Code != http.StatusUnauthorized && se.Code != http.StatusForbidden {
			// Signed in, but this request failed otherwise: keep the form, report the error.
			return nil, false
		}
	}
	c.form.Store(first)
	c.mu.Lock()
	c.autoFail = time.Now()
	c.mu.Unlock()
	return nil, false
}

// BodyIdleTimeout fails a download that sends nothing for this long.
var BodyIdleTimeout = 2 * time.Minute

// TokenRetryWait is the wait before a refused token is tried again.
var TokenRetryWait = 2 * time.Second

// pagePath turns a next link into a path under the source URL. A link to
// another host or outside the API is refused: the token is never sent
// anywhere else.
// A relative link is read against the page that gave it.
func (c *Client) pagePath(cur, next string) (string, error) {
	base, err := url.Parse(c.src.URL)
	if err != nil {
		return "", err
	}
	from, err := url.Parse(strings.TrimRight(c.src.URL, "/") + cur)
	if err != nil {
		return "", err
	}
	ref, err := url.Parse(next)
	if err != nil {
		return "", err
	}
	u := from.ResolveReference(ref)
	if !strings.EqualFold(hostPort(u), hostPort(base)) || u.Scheme != base.Scheme {
		return "", fmt.Errorf("link %q leaves %s", next, base.Host)
	}
	root := strings.TrimRight(base.Path, "/")
	if !strings.HasPrefix(u.Path, root+"/") && u.Path != root {
		return "", fmt.Errorf("link %q is outside %s", next, c.src.URL)
	}
	p := strings.TrimPrefix(u.EscapedPath(), strings.TrimRight(base.EscapedPath(), "/"))
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p, nil
}

// hostPort is a URL's host and port, with the scheme's default port filled
// in: a next link behind a proxy may spell ":443" where the source URL does
// not, and that is the same server.
func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "80"
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		}
	}
	return strings.ToLower(u.Hostname()) + ":" + port
}

// Collector runs the hourly fetch and keeps the folder up to date.
type Collector struct {
	c    *Client
	sync *kuparashit.Syncer
	last map[string]map[string]int // kind -> vCenter -> items in the files
	// dataAt: when the inventory last changed (dataTime), for Lag.
	dataAt time.Time
	// stale: vCenters whose file stopped changing while others did (last
	// good Sync); re-emitted every cycle as sanset_kuparashit_vcenter_stale.
	stale []string
}

// staleSamples: one 0/1 series per vCenter the export knows, 1 for a vCenter
// whose file stopped changing (kuparashit stopped reading it). The API turns
// it into a "check first" on removal answers (a datastore made since is missing).
func (col *Collector) staleSamples(now time.Time) []metrics.Sample {
	vcs := map[string]bool{}
	for _, m := range col.last {
		for vc := range m {
			vcs[vc] = true
		}
	}
	for _, vc := range col.stale {
		vcs[vc] = true
	}
	var out []metrics.Sample
	for _, vc := range slices.Sorted(maps.Keys(vcs)) {
		v := 0.0
		if slices.Contains(col.stale, vc) {
			v = 1
		}
		out = append(out, metrics.NewSample("sanset_kuparashit_vcenter_stale", v, now, metrics.L("instance", col.c.src.Name), metrics.L("vc", vc)))
	}
	return out
}

// newestFile is the modification time of the newest export file in dir.
func newestFile(dir string) time.Time {
	var t time.Time
	m, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, f := range m {
		if st, err := os.Stat(f); err == nil && st.ModTime().After(t) {
			t = st.ModTime()
		}
	}
	return t
}

// dataTime is when the inventory last changed: the newest Last-Modified of
// the three downloads when each gives one (the source's own time), else
// files, when the newest export file was last written with new content.
func (c *Client) dataTime(files time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	var newest time.Time
	for _, kind := range kuparashit.Kinds {
		lm := c.answers[kind].LastModified
		if lm.IsZero() {
			return files
		}
		if lm.After(newest) {
			newest = lm
		}
	}
	return newest
}

// NewCollector writes into dir.
func NewCollector(c *Client, dir string) *Collector {
	return &Collector{c: c, sync: &kuparashit.Syncer{Dir: dir, Instance: c.src.Name}}
}

// Result of one cycle.
type Result struct {
	State   []metrics.Sample
	Pull    metrics.PullResult
	Changed bool // files written or removed: the topology job rebuilds
	Sync    kuparashit.SyncResult
}

// Cycle fetches the three downloads and writes the files. On any failure
// nothing is written and the last files stay.
func (col *Collector) Cycle(ctx context.Context, now time.Time) (Result, error) {
	name := col.c.src.Name
	c0, t0 := col.c.http.Stats(), time.Now()
	r := Result{Pull: metrics.PullResult{Source: config.TypeKuparashit, Instance: name}}
	prog := fmt.Sprintf(`sanset_pull_progress_ratio{source=%q,instance=%q}`, config.TypeKuparashit, name)
	res, err := col.sync.Sync(ctx, col.c.Fetch, func(done, total int) {
		r.Pull.Progress = float64(done) / float64(total)
		metrics.Gauge(prog, r.Pull.Progress)
	})
	r.Sync = res
	if err == nil {
		col.c.Commit()
		col.last = res.Counts
		col.stale = res.Stale
		r.Changed = res.Changed()
		r.Pull.Progress = 1
	} else {
		col.c.Discard()
	}
	if col.last != nil {
		r.Pull.Objects = kuparashit.SyncResult{Counts: col.last}.Objects()
		for _, kind := range kuparashit.Kinds {
			m := col.last[kind]
			vcs := make([]string, 0, len(m))
			for vc := range m {
				vcs = append(vcs, vc)
			}
			sort.Strings(vcs)
			for _, vc := range vcs {
				r.State = append(r.State, metrics.NewSample("sanset_kuparashit_objects", float64(m[vc]), now,
					metrics.L("instance", name), metrics.L("vc", vc), metrics.L("kind", kind)))
			}
		}
	}
	r.State = append(r.State, col.staleSamples(now)...)
	if err == nil {
		col.dataAt = col.c.dataTime(res.DataTime)
	} else if col.dataAt.IsZero() {
		col.dataAt = newestFile(col.sync.Dir) // failing since a restart: the files' age
	}
	if !col.dataAt.IsZero() {
		// Lag: how old the vCenter inventory is (the Sources page calls it
		// stale after kuparashit.StaleAfter), not when it was last asked.
		r.Pull.Lag = max(now.Sub(col.dataAt), 0)
	}
	c1 := col.c.http.Stats()
	r.Pull.Duration, r.Pull.Calls, r.Pull.Bytes, r.Pull.OK = time.Since(t0), c1.Calls-c0.Calls, c1.Bytes-c0.Bytes, err == nil
	return r, err
}

// Probe does the three GETs once (no file is written) and reports, per
// download, its shape, counts per vCenter and the field check.
func (c *Client) Probe(ctx context.Context, now time.Time) *probe.Report {
	rec := probe.NewRecorder(config.TypeKuparashit, c.src.Name, c.src.Deadline(), func() (int64, int64) {
		s := c.http.Stats()
		return s.Calls, s.Bytes
	})
	ctx, cancel := context.WithTimeout(ctx, c.src.Deadline())
	defer cancel()
	perVC := map[string]map[string]int{} // vc -> kind -> items
	dls := map[string]*kuparashit.Download{}
	var firstErr error
	for _, kind := range kuparashit.Kinds {
		var d *kuparashit.Download
		err := rec.Step("GET "+c.src.Kup.Path(kind)+" ("+kind+")", func() (n int, err error) {
			d, err = c.Fetch(ctx, kind)
			if d != nil {
				n = d.Count()
			}
			return n, err
		})
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		rec.R.Objects += d.Count()
		dls[kind] = d
		if a := c.LastAnswer(kind); a.FirstByte > 0 {
			enc := a.Encoding
			if enc == "" {
				enc = "none"
			}
			rec.R.Note(kind+" answer", fmt.Sprintf("first byte after %s, compression %s", a.FirstByte.Round(time.Millisecond), enc))
			if !a.LastModified.IsZero() {
				age := now.Sub(a.LastModified).Round(time.Minute)
				rec.R.Note(kind+" last modified", fmt.Sprintf("%s (%s ago)", a.LastModified.UTC().Format(time.RFC3339), age))
				if age > kuparashit.StaleAfter {
					rec.R.Check(probe.Warn, kind+" data age", fmt.Sprintf("the %s download last changed %s ago: is the export behind the API running? (Sources will show it stale)", kind, age))
				}
			}
		}
		shape := d.Shape
		if d.Wrapper != "" {
			shape += " in {" + d.Wrapper + ": ...}"
		}
		rec.R.Note(kind+" shape", shape)
		rec.R.Note(kind+" top-level keys", preview(d.TopKeys))
		var keys []string
		for k, n := range d.Keys {
			keys = append(keys, fmt.Sprintf("%s (%d)", k, n))
		}
		sort.Strings(keys)
		rec.R.Note(kind+" item keys", strings.Join(keys, ", "))
		if kind == kuparashit.KindVM {
			rec.R.Note("vm datastore keys", kuparashit.FormsText(kuparashit.DatastoreFormsRaw(d.Items)))
		}
		for _, p := range d.Problems {
			rec.R.Check(probe.Warn, kind+" data", p)
		}
		for vc, items := range d.Items {
			if perVC[vc] == nil {
				perVC[vc] = map[string]int{}
			}
			perVC[vc][kind] = len(items)
		}
		// Field check: every field the parser uses, against the items.
		for _, f := range kuparashit.ItemFields[kind] {
			st, det := probe.Found, fmt.Sprintf("%d of %d items", d.Keys[f], d.Count())
			if d.Keys[f] == 0 {
				st = probe.Missing
			}
			rec.R.Fields = append(rec.R.Fields, probe.FieldResult{Source: config.TypeKuparashit, Field: kind + ": " + f, Doc: "docs/kuparashit.md", Status: st, Detail: det})
		}
	}
	if c.auto {
		rec.R.Note("token form", "sent as "+c.AuthForm()+" (found by trying the usual forms; set kuparashit.token_header to pin it)")
	}
	// Change check: with ETag or Last-Modified, each fetch asks "changed
	// since?" and an unchanged download costs one small 304.
	if c.Validators.Load() {
		rec.R.Check(probe.OK, "change check", "the API sends ETag or Last-Modified: unchanged downloads answer 304 (cheap to poll often)")
	} else {
		rec.R.Check(probe.Info, "change check", "no ETag or Last-Modified: every fetch downloads all three in full; unchanged data is still not rewritten and does not rebuild the topology")
	}
	vcs := make([]string, 0, len(perVC))
	for vc := range perVC {
		vcs = append(vcs, vc)
	}
	sort.Strings(vcs)
	for _, vc := range vcs {
		m := perVC[vc]
		rec.R.Note("vCenter "+vc, fmt.Sprintf("esx %d, vm %d, ds %d", m[kuparashit.KindESX], m[kuparashit.KindVM], m[kuparashit.KindDS]))
		for _, kind := range kuparashit.Kinds {
			if m[kind] == 0 && firstErr == nil {
				rec.R.Check(probe.Warn, "vCenter "+vc, "not in the "+kind+" download")
			}
		}
	}
	rec.R.Note("vcenters", fmt.Sprint(len(vcs)))
	// What the topology job will make of each vCenter: items it cannot
	// read are left out, one line each (no extra calls: the answers above).
	if firstErr == nil && len(dls) == len(kuparashit.Kinds) {
		kuparashit.ParseEach(dls, func(vc string, e *kuparashit.Export, err error) {
			if err != nil {
				rec.R.Check(probe.Warn, "vCenter "+vc, "export does not parse: "+err.Error())
				return
			}
			for _, p := range e.Problems {
				rec.R.Check(probe.Warn, "vCenter "+vc, p)
			}
		})
	}
	r := rec.Finish(firstErr)
	r.Checks = append(r.Checks, probe.KupAnswerChecks(r)...)
	probe.KupFormChecks(r, dls)
	return r
}

func preview(k []string) string {
	if len(k) > 10 {
		return strings.Join(k[:10], " ") + " ..."
	}
	return strings.Join(k, " ")
}
