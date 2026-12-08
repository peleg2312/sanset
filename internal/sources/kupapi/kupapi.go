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
	"net/http"
	"net/url"
	"sort"
	"strings"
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
}

// New builds a client. GET only: no path is allowed a POST.
func New(src config.Source, transport http.RoundTripper) (*Client, error) {
	c := &Client{src: src}
	header, prefix := src.Kup.TokenHeader, src.Kup.Prefix()
	if header == "" {
		header = "Authorization"
	}
	var err error
	c.http, err = httpx.New(httpx.Options{
		BaseURL:            src.URL,
		CAFile:             src.CAFile,
		TLSServerName:      src.TLSServerName,
		InsecureSkipVerify: src.InsecureSkipVerify,
		// The downloads are large: allow the server time to build them.
		ResponseHeaderTimeout: 2 * time.Minute,
		Budget:                sched.NewBudget(src.Budget.MaxSessions, src.Budget.MaxCallsPerSecond),
		Source:                src.Type, Instance: src.Name,
		Retries: src.Budget.RetryCount(),
		Auth: func(r *http.Request) {
			tok, _ := src.Token() // read per request: a rotated token is picked up
			r.Header.Set(header, prefix+tok)
		},
		Transport: transport,
	})
	return c, err
}

// download stream-decodes one answer (httpx.StreamDecoder).
type download struct {
	kind string
	d    *kuparashit.Download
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
	var all *kuparashit.Download
	seen := map[string]bool{}
	for page := 1; ; page++ {
		d, err := c.get(ctx, kind, path)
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
func (c *Client) get(ctx context.Context, kind, path string) (*kuparashit.Download, error) {
	for try := 0; ; try++ {
		x := &download{kind: kind}
		err := c.http.GetJSON(ctx, path, x)
		var se *httpx.StatusError
		if err != nil && try == 0 && errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden) {
			select {
			case <-ctx.Done():
				return nil, err
			case <-time.After(TokenRetryWait):
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		return x.d, nil
	}
}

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
	if !strings.EqualFold(u.Host, base.Host) || u.Scheme != base.Scheme {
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

// Collector runs the hourly fetch and keeps the folder up to date.
type Collector struct {
	c    *Client
	sync *kuparashit.Syncer
	last kuparashit.SyncResult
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
		col.last = res
		r.Changed = res.Changed()
		r.Pull.Progress = 1
	}
	if col.last.Downloads != nil {
		r.Pull.Objects = col.last.Objects()
		for _, kind := range kuparashit.Kinds {
			d := col.last.Downloads[kind]
			for _, vc := range d.VCs() {
				r.State = append(r.State, metrics.NewSample("sanset_kuparashit_objects", float64(len(d.Items[vc])), now,
					metrics.L("instance", name), metrics.L("vc", vc), metrics.L("kind", kind)))
			}
		}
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
	return rec.Finish(firstErr)
}

func preview(k []string) string {
	if len(k) > 10 {
		return strings.Join(k[:10], " ") + " ..."
	}
	return strings.Join(k, " ")
}
